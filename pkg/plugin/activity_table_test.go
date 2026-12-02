package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestCogniteActivityTab(t *testing.T) {
	from := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC)

	t.Run("empty assetInstances returns no frames", func(t *testing.T) {
		called := false
		ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
			called = true
		})
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer alice"},
			Queries: []backend.DataQuery{
				{
					RefID:     "A",
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteActivity",
						"cogniteActivityTabQuery": {"space": "cdf_cdm", "externalId": "CogniteActivity", "version": "v1", "resourceType": "CogniteAsset", "assetInstances": []}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if called || len(resp.Responses["A"].Frames) != 0 || resp.Responses["A"].Error != nil {
			t.Fatalf("expected empty response without CDF call, called=%v resp=%+v", called, resp.Responses["A"])
		}
	})

	t.Run("activeOnly sort view wildcard columns and nullable resource join", func(t *testing.T) {
		ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/projects/test-project/models/views/byids":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space": "cdf_cdm", "externalId": "CogniteActivity", "version": "v1",
							"properties": json.RawMessage(`{
								"name": {"type": {"type": "text"}},
								"tags": {"type": {"type": "text", "list": true}},
								"customTs": {"type": {"type": "timestamp"}},
								"assets": {"type": {"type": "direct", "list": true}},
								"steps": {"connectionType": "edge"}
							}`),
						},
					},
				})
			case "/api/v1/projects/test-project/models/instances/list":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space": "s", "externalId": "act-out", "createdTime": 1706000000000, "lastUpdatedTime": 1706001000000,
							"properties": map[string]any{"cdf_cdm": map[string]any{"CogniteActivity/v1": map[string]any{
								"name": "Expired", "startTime": "2025-12-01T00:00:00Z", "endTime": "2025-12-02T00:00:00Z",
								"assets": []any{map[string]any{"space": "s", "externalId": "a1"}},
							}}},
						},
						map[string]any{
							"space": "s", "externalId": "act-b", "createdTime": 1706000000000, "lastUpdatedTime": 1706001000000,
							"properties": map[string]any{"cdf_cdm": map[string]any{"CogniteActivity/v1": map[string]any{
								"name": "Second", "tags": []any{"b"}, "customTs": "2026-01-12T00:00:00Z",
								"startTime": "2026-01-12T00:00:00Z", "endTime": "2026-01-13T00:00:00Z",
								"assets": []any{map[string]any{"space": "s", "externalId": "a1"}, map[string]any{"space": "s", "externalId": "a2"}},
							}}},
						},
						map[string]any{
							"space": "s", "externalId": "act-a", "createdTime": 1706000000000, "lastUpdatedTime": 1706001000000,
							"properties": map[string]any{"cdf_cdm": map[string]any{"CogniteActivity/v1": map[string]any{
								"name": "First", "tags": []any{"a"}, "customTs": "2026-01-11T00:00:00Z",
								"startTime": "2026-01-11T00:00:00Z",
								"assets":    []any{map[string]any{"space": "s", "externalId": "other-unselected"}},
							}}},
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
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteActivity",
						"cogniteActivityTabQuery": {
							"space": "cdf_cdm",
							"externalId": "CogniteActivity",
							"version": "v1",
							"resourceType": "CogniteAsset",
							"assetInstances": [
								{"space": "s", "externalId": "a1", "name": "Pump A"},
								{"space": "s", "externalId": "a2"}
							],
							"columns": ["*"],
							"sort": [{"property": "tags", "order": "asc"}]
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
			t.Fatalf("unexpected error: %v", qResp.Error)
		}
		f := qResp.Frames[0]
		if f.Name != "CogniteActivities" || f.Rows() != 2 {
			t.Fatalf("expected CogniteActivities with 2 active rows, got name=%q rows=%d", f.Name, f.Rows())
		}
		wantCols := []string{"name", "tags", "customTs", "space", "externalId", "createdTime", "lastUpdatedTime", "asset"}
		if len(f.Fields) != len(wantCols) {
			t.Fatalf("expected cols %v, got %d", wantCols, len(f.Fields))
		}
		for i, c := range wantCols {
			if f.Fields[i].Name != c {
				t.Fatalf("col %d = %q, want %q", i, f.Fields[i].Name, c)
			}
		}
		if f.Fields[2].Type() != data.FieldTypeNullableTime {
			t.Fatalf("expected timestamp view prop as FieldTypeNullableTime, got %s", f.Fields[2].Type())
		}
		// Sorted by tags asc: act-a (["a"]) first, act-b (["b"]) second.
		if *f.Fields[4].At(0).(*string) != "act-a" || *f.Fields[4].At(1).(*string) != "act-b" {
			t.Fatalf("unexpected sorted order")
		}
		if *f.Fields[1].At(0).(*string) != `["a"]` {
			t.Fatalf("expected JSON string tags, got %q", *f.Fields[1].At(0).(*string))
		}
		if f.Fields[7].At(0).(*string) != nil {
			t.Fatalf("expected nil asset for unselected instance, got %v", f.Fields[7].At(0))
		}
		if *f.Fields[7].At(1).(*string) != "Pump A, a2" {
			t.Fatalf("expected joined resource names 'Pump A, a2', got %q", *f.Fields[7].At(1).(*string))
		}
	})

	t.Run("view read failure warns and falls back to observed properties", func(t *testing.T) {
		ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/projects/test-project/models/views/byids":
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":{"code":403,"message":"Forbidden"}}`))
			case "/api/v1/projects/test-project/models/instances/list":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{
						map[string]any{
							"space": "s", "externalId": "act-1", "version": 3,
							"properties": map[string]any{"cdf_cdm": map[string]any{"CogniteActivity/v1": json.RawMessage(`{
								"name": "Inspect",
								"origin": {"space": "s", "externalId": "x", "note": "keep"},
								"equipment": [{"space": "s", "externalId": "eq1"}],
								"emptyList": [],
								"startTime": "2026-01-12T00:00:00Z"
							}`)}},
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
					TimeRange: backend.TimeRange{From: from, To: to},
					JSON: []byte(`{
						"tab": "CogniteActivity",
						"cogniteActivityTabQuery": {
							"space": "cdf_cdm",
							"externalId": "CogniteActivity",
							"version": "v1",
							"resourceType": "CogniteEquipment",
							"assetInstances": [{"space": "s", "externalId": "eq1", "name": "Sensor 1"}],
							"columns": ["*"]
						}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		f := resp.Responses["A"].Frames[0]
		if f.Meta == nil || len(f.Meta.Notices) != 1 || !strings.Contains(f.Meta.Notices[0].Text, "Couldn't read the activity view, so its column order and time formats aren't used:") {
			t.Fatalf("expected view warning notice, got %+v", f.Meta)
		}
		wantCols := []string{"name", "startTime", "origin", "space", "externalId", "createdTime", "lastUpdatedTime", "equipment"}
		if len(f.Fields) != len(wantCols) {
			t.Fatalf("expected cols %v, got %d", wantCols, len(f.Fields))
		}
		for i, c := range wantCols {
			if f.Fields[i].Name != c {
				t.Fatalf("col %d = %q, want %q", i, f.Fields[i].Name, c)
			}
		}
	})
}

func TestActivityJSONCellsAndSort(t *testing.T) {
	value, err := decodeOrderedJSON([]byte(`{"b":[1.0,9007199254740993,-0,1e400],"10":true,"2":"<&\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"2":"<&\n","10":true,"b":[1,9007199254740992,0,null]}`
	records := []orderedActivityRecord{{Props: map[string]any{"payload": value}}}
	frame := buildActivityDataFrame(records, []string{"payload"}, nil, "assets", "asset", nil, "A")
	if got := *frame.Fields[0].At(0).(*string); got != want {
		t.Fatalf("cell = %q, want %q", got, want)
	}
	equivalent, err := decodeOrderedJSON([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	if compareActivityValues(value, equivalent) != 0 {
		t.Fatal("equivalent JSON cells must tie during sorting")
	}
	if compareActivityValues("😀", "Ａ") >= 0 {
		t.Fatal("activity strings must sort by UTF-16 code unit")
	}
}

func TestActivityEmptyResourceName(t *testing.T) {
	rows := []orderedActivityRecord{{Props: map[string]any{"assets": []any{map[string]any{"space": "s", "externalId": "a"}}}}}
	frame := buildActivityDataFrame(rows, nil, nil, "assets", "asset", map[InstanceID]string{{"s", "a"}: ""}, "A")
	if got := frame.Fields[0].At(0).(*string); got != nil {
		t.Fatalf("empty joined resource name = %q, want null", *got)
	}
}
