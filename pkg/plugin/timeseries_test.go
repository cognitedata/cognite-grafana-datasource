package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestTimeSeriesNumericTargetUnitGapFillAndLabels(t *testing.T) {
	var capturedDataReq map[string]any
	from := time.Date(2026, 1, 1, 10, 43, 0, 0, time.UTC)
	to := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/projects/test-project/models/instances/byids":
			var body struct {
				Sources []struct {
					Source View `json:"source"`
				} `json:"sources"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			src := body.Sources[0].Source
			if src.ExternalID == "CogniteTimeSeries" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space":      "sp",
							"externalId": "temp1",
							"properties": map[string]any{
								"cdf_cdm": map[string]any{
									"CogniteTimeSeries/v1": map[string]any{
										"type": "numeric",
										"name": "Boiler Temp",
										"unit": map[string]any{"space": "cdf_cdm_units", "externalId": "temperature:deg_c"},
									},
								},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      src.Space,
						"externalId": "temp1",
						"properties": map[string]any{
							src.Space: map[string]any{
								src.ExternalID + "/" + src.Version: map[string]any{
									"name": "Boiler Temp",
									"unit": map[string]any{"space": "cdf_cdm_units", "externalId": "temperature:deg_c"},
								},
							},
						},
					},
				},
			})
		case "/api/v1/projects/test-project/models/views/byids":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      "cdf_cdm",
						"externalId": "CogniteTimeSeries",
						"version":    "v1",
						"properties": map[string]any{
							"name": map[string]any{},
							"unit": map[string]any{},
						},
					},
				},
			})
		case "/api/v1/projects/test-project/models/instances/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      "cdf_cdm_units",
						"externalId": "temperature:deg_f",
						"properties": map[string]any{
							"cdf_cdm": map[string]any{
								"CogniteUnit/v1": map[string]any{
									"name":     "degree Fahrenheit",
									"symbol":   "°F",
									"quantity": "Temperature",
								},
							},
						},
					},
				},
			})
		case "/api/v1/projects/test-project/timeseries/data/list":
			_ = json.NewDecoder(r.Body).Decode(&capturedDataReq)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"externalId": "temp1",
						"datapoints": []any{
							// 09:00 bucket ends before 10:43 -> filtered out; 10:00 bucket overlaps 10:43 with 1h width -> kept!
							map[string]any{"timestamp": time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC).UnixMilli(), "average": 10.0},
							map[string]any{"timestamp": time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC).UnixMilli(), "average": 68.0},
							map[string]any{"timestamp": time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC).UnixMilli(), "average": 70.0, "error": "partial gap warning"},
						},
					},
				},
			})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	})

	resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
		Headers: map[string]string{"Authorization": "Bearer alice"},
		Queries: []backend.DataQuery{
			{
				RefID:     "A",
				Interval:  time.Hour,
				TimeRange: backend.TimeRange{From: from, To: to},
				JSON: []byte(`{
					"tab": "CogniteTimeSeries",
					"aggregation": "average",
					"granularity": "1h",
					"label": "{{name}} ({{unit.symbol}}) {{missingField}}",
					"gapFill": {"mode": "duration", "limit": "5m"},
					"cogniteTimeSeries": {
						"space": "cdf_cdm",
						"externalId": "CogniteTimeSeries",
						"version": "v1",
						"instanceId": {"space": "sp", "externalId": "temp1"},
						"targetUnit": "temperature:deg_f"
					}
				}`),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	qResp := resp.Responses["A"]
	if qResp.Error != nil {
		t.Fatalf("unexpected query error: %v", qResp.Error)
	}
	if len(qResp.Frames) != 1 {
		t.Fatalf("expected 1 frame, got %d", len(qResp.Frames))
	}

	f := qResp.Frames[0]
	expectedName := "Boiler Temp (°F) :missingField"
	if f.Name != expectedName || f.Fields[1].Config.DisplayNameFromDS != expectedName {
		t.Fatalf("unexpected frame name %q", f.Name)
	}
	if f.Fields[0].Len() != 2 {
		t.Fatalf("expected 2 overlapping datapoints, got %d", f.Fields[0].Len())
	}

	// Verify gap fill raised 5m -> 1h with warning notice AND calculation warning preserved.
	itemSent := capturedDataReq["items"].([]any)[0].(map[string]any)
	if itemSent["targetUnit"] != "temperature:deg_f" {
		t.Fatalf("expected targetUnit, got %v", itemSent)
	}
	if fill := itemSent["fill"].(map[string]any); fill["limit"] != "1h" {
		t.Fatalf("expected raised fill limit 1h, got %v", fill)
	}
	if f.Meta == nil || len(f.Meta.Notices) != 2 {
		t.Fatalf("expected 2 notices, got %+v", f.Meta)
	}
	if !strings.Contains(f.Meta.Notices[0].Text, "Fill limit 5m is shorter than the granularity (1h), so 1h was used.") {
		t.Fatalf("unexpected fill notice: %+v", f.Meta.Notices[0])
	}
	if f.Meta.Notices[1].Text != "partial gap warning" {
		t.Fatalf("unexpected calc notice: %+v", f.Meta.Notices[1])
	}
}

func TestTimeSeriesStateDominantPerStateAndValidation(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

	makeHandler := func(requestedAgg *string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/projects/test-project/models/views/byids":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space":      "cdf_cdm",
							"externalId": "CogniteTimeSeries",
							"version":    "v1",
							"properties": map[string]any{"name": map[string]any{}},
						},
					},
				})
			case "/api/v1/projects/test-project/models/instances/byids":
				var body struct {
					Sources []struct {
						Source View `json:"source"`
					} `json:"sources"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body.Sources[0].Source.ExternalID == "CogniteTimeSeries" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []any{
							map[string]any{
								"space":      "sp",
								"externalId": "state1",
								"properties": map[string]any{
									"cdf_cdm": map[string]any{
										"CogniteTimeSeries/v1": map[string]any{
											"type":     "state",
											"stateSet": map[string]any{"space": "sp", "externalId": "ss1"},
										},
									},
								},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space":      "sp",
							"externalId": "ss1",
							"properties": map[string]any{
								"cdf_cdm": map[string]any{
									"CogniteStateSet/v1": map[string]any{
										"states": []any{
											map[string]any{"numericValue": 2, "stringValue": "RUN"},
											map[string]any{"numericValue": 1, "stringValue": "IDLE"},
										},
									},
								},
							},
						},
					},
				})
			case "/api/v1/projects/test-project/timeseries/data/list":
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				aggs := req["aggregates"].([]any)
				*requestedAgg = aggs[0].(string)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"externalId": "state1",
							"datapoints": []any{
								map[string]any{
									"timestamp": from.UnixMilli(),
									"stateAggregates": []any{
										map[string]any{"numericValue": 2, "stateDuration": 5000.0},
										map[string]any{"numericValue": 1, "stateDuration": 5000.0},
									},
								},
							},
						},
					},
				})
			}
		}
	}

	t.Run("dominantState requests stateDuration and resolves ties to lower numericValue", func(t *testing.T) {
		var requested string
		ds := newTestDatasource(t, makeHandler(&requested))
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer alice"},
			Queries: []backend.DataQuery{
				{
					RefID:     "A",
					Interval:  time.Minute,
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteTimeSeries",
						"aggregation": "dominantState",
						"granularity": "1m",
						"cogniteTimeSeries": {"instanceId": {"space": "sp", "externalId": "state1"}}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if requested != "stateDuration" {
			t.Fatalf("expected requested aggregate stateDuration, got %q", requested)
		}
		f := resp.Responses["A"].Frames[0]
		vPtr := f.Fields[1].At(0).(*float64)
		if vPtr == nil || *vPtr != 1 {
			t.Fatalf("expected tie-breaker numericValue 1, got %v", vPtr)
		}
		if len(f.Fields[1].Config.Mappings) != 1 {
			t.Fatalf("expected state ValueToText mappings, got %+v", f.Fields[1].Config.Mappings)
		}
		mapper := f.Fields[1].Config.Mappings[0].(data.ValueMapper)
		if mapper["1"].Text != "IDLE" || mapper["2"].Text != "RUN" {
			t.Fatalf("unexpected mappings: %+v", mapper)
		}
	})

	t.Run("per-state frames format label with middle dot and ms unit for stateDuration", func(t *testing.T) {
		var requested string
		ds := newTestDatasource(t, makeHandler(&requested))
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer bob"},
			Queries: []backend.DataQuery{
				{
					RefID:     "A",
					Interval:  time.Minute,
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteTimeSeries",
						"aggregation": "stateDuration",
						"granularity": "1m",
						"label": "Turbine",
						"cogniteTimeSeries": {"instanceId": {"space": "sp", "externalId": "state1"}}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		frames := resp.Responses["A"].Frames
		if len(frames) != 2 {
			t.Fatalf("expected 2 per-state frames, got %d", len(frames))
		}
		if frames[0].Name != "Turbine · IDLE" || frames[1].Name != "Turbine · RUN" {
			t.Fatalf("unexpected frame names: %q, %q", frames[0].Name, frames[1].Name)
		}
		if frames[0].Fields[1].Config.Unit != "ms" || frames[0].Fields[1].Labels["state"] != "IDLE" {
			t.Fatalf("unexpected field metadata: %+v", frames[0].Fields[1])
		}
	})

	t.Run("unavailable aggregate returns exact guidance message", func(t *testing.T) {
		var requested string
		ds := newTestDatasource(t, makeHandler(&requested))
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer carol"},
			Queries: []backend.DataQuery{
				{
					RefID:     "A",
					Interval:  time.Minute,
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteTimeSeries",
						"aggregation": "average",
						"granularity": "1m",
						"cogniteTimeSeries": {"instanceId": {"space": "sp", "externalId": "state1"}}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		qErr := resp.Responses["A"].Error
		if qErr == nil || !strings.Contains(qErr.Error(), "Average is not available for state time series") {
			t.Fatalf("expected unavailable aggregate error, got %v", qErr)
		}
	})
}

func TestStringRawSeriesFrameAndStateLabel(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/projects/test-project/models/views/byids":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      "cdf_cdm",
						"externalId": "CogniteTimeSeries",
						"version":    "v1",
						"properties": map[string]any{"name": map[string]any{}},
					},
				},
			})
		case "/api/v1/projects/test-project/models/instances/byids":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      "sp",
						"externalId": "str1",
						"properties": map[string]any{
							"cdf_cdm": map[string]any{
								"CogniteTimeSeries/v1": map[string]any{"type": "string"},
							},
						},
					},
				},
			})
		case "/api/v1/projects/test-project/timeseries/data/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"externalId": "str1",
						"datapoints": []any{
							map[string]any{"timestamp": from.UnixMilli(), "value": "OK"},
							map[string]any{"timestamp": to.UnixMilli(), "value": "WARN"},
						},
					},
				},
			})
		}
	})

	resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
		Headers: map[string]string{"Authorization": "Bearer alice"},
		Queries: []backend.DataQuery{
			{
				RefID:     "A",
				Interval:  time.Minute,
				TimeRange: backend.TimeRange{From: from, To: to},
				JSON: []byte(`{
					"tab": "CogniteTimeSeries",
					"aggregation": "none",
					"label": "Status {{state}}",
					"cogniteTimeSeries": {"instanceId": {"space": "sp", "externalId": "str1"}}
				}`),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := resp.Responses["A"].Frames[0]
	if f.Name != "Status :state" || f.Fields[1].Name != "Status :state" {
		t.Fatalf("unexpected string frame/field names: %q / %q", f.Name, f.Fields[1].Name)
	}
	v0 := f.Fields[1].At(0).(*string)
	if v0 == nil || *v0 != "OK" {
		t.Fatalf("expected OK, got %v", v0)
	}
}

func TestGapFillTotalVariationUnfillableAndEmptyFrameNotice(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/projects/test-project/models/instances/byids":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []any{
					map[string]any{
						"space":      "sp",
						"externalId": "num1",
						"properties": map[string]any{
							"cdf_cdm": map[string]any{
								"CogniteTimeSeries/v1": map[string]any{"type": "numeric"},
							},
						},
					},
				},
			})
		case "/api/v1/projects/test-project/timeseries/data/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	})

	resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
		Headers: map[string]string{"Authorization": "Bearer alice"},
		Queries: []backend.DataQuery{
			{
				RefID:     "A",
				Interval:  time.Minute,
				TimeRange: backend.TimeRange{From: from, To: to},
				JSON: []byte(`{
					"tab": "CogniteTimeSeries",
					"aggregation": "totalVariation",
					"granularity": "auto",
					"gapFill": {"mode": "granularity", "multiple": 4},
					"cogniteTimeSeries": {"instanceId": {"space": "sp", "externalId": "num1"}}
				}`),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames := resp.Responses["A"].Frames
	if len(frames) != 1 || frames[0].Meta == nil || len(frames[0].Meta.Notices) != 1 {
		t.Fatalf("expected 1 empty notice frame, got %+v", frames)
	}
	if !strings.Contains(frames[0].Meta.Notices[0].Text, "Gap filling is not available for totalVariation, so it was not applied.") {
		t.Fatalf("unexpected notice: %+v", frames[0].Meta.Notices[0])
	}
}

func TestSeriesLatestOverlayFailureKeepsDatapoint(t *testing.T) {
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/projects/test-project/models/instances/byids":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v1/projects/test-project/timeseries/data/latest":
			if r.Header.Get("Accept") != "application/protobuf" {
				t.Errorf("unexpected Accept header: %s", r.Header.Get("Accept"))
			}
			_, _ = w.Write([]byte(`{"items":[{"datapoints":[{"timestamp":5,"value":12}]}]}`))
		case "/api/v1/projects/test-project/models/instances/list":
			http.Error(w, `{"error":{"message":"overlay denied"}}`, http.StatusForbidden)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	res, err := ds.QueryData(t.Context(), &backend.QueryDataRequest{
		Headers: map[string]string{"Authorization": "Bearer alice"},
		Queries: []backend.DataQuery{{RefID: "A", JSON: []byte(`{"tab":"CogniteTimeSeries","latestValue":true,"cogniteTimeSeries":{"instanceId":{"space":"s","externalId":"x"}},"cogniteActivityQuery":{"enabled":true,"space":"s","externalId":"Activity","version":"v1"}}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Responses["A"]
	if got.Error != nil || len(got.Frames) != 1 {
		t.Fatalf("unexpected response: %+v", got)
	}
	frame := got.Frames[0]
	if frame.Rows() != 1 || *frame.Fields[1].At(0).(*float64) != 12 || frame.RefID != "A" {
		t.Fatalf("lost latest datapoint: %+v", frame)
	}
	if frame.Meta == nil || len(frame.Meta.Notices) != 1 || !strings.Contains(frame.Meta.Notices[0].Text, "Couldn't load activity overlay") {
		t.Fatalf("missing overlay notice: %+v", frame.Meta)
	}
}

func TestSeriesLabelFallbackFromDatapointResponse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		viewFails bool
	}{
		{"view lookup failed", true}, {"empty interpolated label", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/instances/byids"):
					_, _ = w.Write([]byte(`{"items":[{"space":"s","externalId":"x","properties":{"cdf_cdm":{"CogniteTimeSeries/v1":{"name":""}}}}]}`))
				case strings.HasSuffix(r.URL.Path, "/views/byids"):
					if tc.viewFails {
						http.Error(w, "forbidden", 403)
						return
					}
					_, _ = w.Write([]byte(`{"items":[{"properties":{"name":{}}}]}`))
				case strings.HasSuffix(r.URL.Path, "/data/list"):
					_, _ = w.Write([]byte(`{"items":[{"externalId":"pump","datapoints":[]},{"id":42,"datapoints":[]}]}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			resp := ds.query(t.Context(), backend.DataQuery{RefID: "A", JSON: []byte(`{"tab":"CogniteTimeSeries","aggregation":"average","label":"{{name}}","cogniteTimeSeries":{"instanceId":{"space":"s","externalId":"x"}}}`)}, "Bearer alice")
			if resp.Error != nil || len(resp.Frames) != 2 {
				t.Fatalf("unexpected response: %+v", resp)
			}
			for i, want := range []string{"average pump", "average 42"} {
				frame := resp.Frames[i]
				if frame.Name != want || frame.Fields[1].Config.DisplayNameFromDS != want {
					t.Errorf("frame %d: got %q, want %q", i, frame.Name, want)
				}
			}
			meta := resp.Frames[0].Meta
			hasWarning := meta != nil && len(meta.Notices) > 0 && strings.Contains(meta.Notices[0].Text, "Couldn't build the labels")
			if hasWarning != tc.viewFails {
				t.Errorf("unexpected label warning: %+v", meta)
			}
		})
	}
}

func TestSeriesPrimaryFailureCancelsConcurrentOverlay(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances/byids"):
			_, _ = w.Write([]byte(`{"items":[]}`))
		case strings.HasSuffix(r.URL.Path, "/instances/list"):
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			close(stopped)
		case strings.HasSuffix(r.URL.Path, "/data/latest"):
			select {
			case <-started:
				http.Error(w, "forbidden", 403)
			case <-ctx.Done():
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	resp := ds.query(ctx, backend.DataQuery{JSON: []byte(`{"tab":"CogniteTimeSeries","latestValue":true,"cogniteTimeSeries":{"instanceId":{"space":"s","externalId":"x"}},"cogniteActivityQuery":{"enabled":true,"space":"s","externalId":"Activity","version":"v1"}}`)}, "Bearer alice")
	if resp.Status != 403 || len(resp.Frames) != 0 {
		t.Fatalf("expected primary error: %+v", resp)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("overlay did not stop after primary failure")
	}
}
