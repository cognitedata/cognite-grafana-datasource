package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func TestGraphQLSeriesKeepsSuccessfulSiblings(t *testing.T) {
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			w.Write([]byte(`{"data":{"list":{"items":[{"space":"s","externalId":"first","type":"numeric"},{"space":"s","externalId":"skip","type":"string"},{"space":"s","externalId":"broken","type":"numeric"},{"space":"s","externalId":"last","type":"numeric"}]}}}`))
		case strings.HasSuffix(r.URL.Path, "/timeseries/data/latest"):
			var req struct{ Items []seriesDatapointItem }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Items) != 1 || req.Items[0].InstanceID == nil {
				t.Errorf("invalid datapoint request: %+v, %v", req, err)
				w.WriteHeader(400)
				return
			}
			id := req.Items[0].InstanceID.ExternalID
			if id == "broken" {
				w.WriteHeader(403)
				return
			}
			if id != "first" && id != "last" {
				t.Errorf("unexpected series %q", id)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"items":[{"id":1,"datapoints":[{"timestamp":1,"value":42}]}]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{Headers: map[string]string{"Authorization": "Bearer alice"}, Queries: []backend.DataQuery{{RefID: "A", JSON: []byte(`{"tab":"Data Models","latestValue":true,"flexibleDataModellingQuery":{"space":"s","externalId":"m","version":"1","graphQlQuery":"{list{items{space externalId type}}}","schemaTsKeys":["other"],"label":"{{externalId}}"}}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	result := resp.Responses["A"]
	if result.Error == nil || result.Status != http.StatusForbidden || len(result.Frames) != 3 {
		t.Fatalf("frames=%v error=%v", result.Frames, result.Error)
	}
	for i, want := range []string{"first", "last"} {
		f := result.Frames[i+1]
		if f.Fields[1].Name != want && f.Name != want {
			t.Errorf("frame %d: %s / %s, want %s", i, f.Name, f.Fields[1].Name, want)
		}
	}
	meta := result.Frames[0].Meta
	if meta == nil || len(meta.Notices) != 2 || !strings.Contains(meta.Notices[0].Text, "skip") || !strings.Contains(meta.Notices[1].Text, "broken") {
		t.Fatalf("unexpected notices: %+v", meta)
	}
}
func TestGraphQLSeriesFailures(t *testing.T) {
	for _, tc := range []struct {
		name, keys, selection, rows string
		frames                      int
	}{
		{"all datapoints forbidden", "other", "space externalId type", `{"space":"s","externalId":"a","type":"numeric"}`, 1},
		{"ambiguous root with forbidden schema", "_root", "space externalId _root:series{space externalId}", `{"space":"s","externalId":"asset","_root":{"space":"s","externalId":"series"}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/graphql") {
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					if strings.Contains(body["query"], "__schema") {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.Write([]byte(`{"data":{"list":{"items":[` + tc.rows + `]}}}`))
					return
				}
				if tc.keys == "_root" || !strings.HasSuffix(r.URL.Path, "/timeseries/data/list") {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusForbidden)
			})
			target := &Query{Model: &modelQuery{View: View{Space: "s", ExternalID: "m", Version: "1"}, Query: "{list{items{" + tc.selection + "}}}", SchemaKeys: []string{tc.keys}}}
			result := ds.queryDataModel(context.Background(), "Bearer alice", backend.DataQuery{RefID: "A"}, target)
			if result.Error == nil || result.Status != http.StatusForbidden || len(result.Frames) != tc.frames {
				t.Fatalf("status=%v frames=%d error=%v", result.Status, len(result.Frames), result.Error)
			}
		})
	}
}

func TestGraphQLSeriesMetadataCacheIgnoresRowOrder(t *testing.T) {
	var requests atomic.Int32
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write([]byte(`{"items":[]}`))
	})
	a, b := InstanceID{"space", "a"}, InstanceID{"space", "b"}
	for _, ids := range [][]*InstanceID{{&b, &a}, {&a, &b}} {
		refs := []modelSeriesRef{{Instance: ids[0]}, {Instance: ids[1]}}
		if err := ds.resolveModelKinds(context.Background(), "Bearer alice", refs, "string"); err != nil {
			t.Fatal(err)
		}
		if refs[0].Instance != ids[0] || refs[1].Instance != ids[1] {
			t.Fatal("series order changed")
		}
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("got %d metadata requests, want one", n)
	}
}

func TestGraphQLSeriesPlanningAndTransportErrors(t *testing.T) {
	for _, tc := range []struct {
		name, agg, zone string
		status          int
		message         string
		notices         int
	}{
		{"invalid aggregate", "average", "UTC", 400, "Average is not available for string time series", 1},
		{"unresolved zone", "count", "browser", 400, "Resolve the browser time zone", 1},
		{"transport failure", "count", "UTC", 502, "CDF request failed; check cluster connectivity and TLS configuration", 3},
		{"invalid timestamp", "none", "UTC", 500, "Internal data source error", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/graphql") {
					w.Write([]byte(`{"data":{"list":{"items":[{"space":"s","externalId":"one","type":"string"},{"space":"s","externalId":"two","type":"string"},{"space":"s","externalId":"other","type":"numeric"}]}}}`))
					return
				}
				if tc.status == 400 || !strings.HasSuffix(r.URL.Path, "/timeseries/data/list") {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				if tc.status == 502 {
					panic(http.ErrAbortHandler)
				}
				w.Write([]byte(`{"items":[{"datapoints":[{"timestamp":"private-detail","value":"hello"}]}]}`))
			})
			target := &Query{seriesTarget: seriesTarget{Aggregation: tc.agg, TimeZone: tc.zone}, Model: &modelQuery{View: View{Space: "s", ExternalID: "m", Version: "1"}, Query: "{list{items{space externalId type}}}", SchemaKeys: []string{"other"}, QueryType: "string", Label: "{{externalId}}"}}
			result := ds.queryDataModel(context.Background(), "Bearer alice", backend.DataQuery{RefID: "A"}, target)
			if int(result.Status) != tc.status || result.Error == nil || !strings.Contains(result.Error.Error(), tc.message) || len(result.Frames) != 1 {
				t.Fatalf("unexpected result: %+v", result)
			}
			meta := result.Frames[0].Meta
			if meta == nil || len(meta.Notices) != tc.notices || !strings.Contains(meta.Notices[0].Text, "Skipped 1") {
				t.Fatalf("unexpected notices: %+v", meta)
			}
			if tc.status >= 500 {
				if result.Error.Error() != tc.message {
					t.Fatalf("unexpected transport error %q", result.Error)
				}
				for i, name := range []string{"one", "two"} {
					if got := meta.Notices[i+1].Text; got != "Couldn't load "+name+": "+tc.message {
						t.Errorf("unexpected transport notice %q", got)
					}
				}
			}
		})
	}
}
