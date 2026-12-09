package plugin

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func TestRecordsAggregateQueryData(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/records-aggregate-frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name       string
		Buckets    []recordBucket
		Aggregates json.RawMessage
		Fields     [][]string
		Columns    [][][]any
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			called := false
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/records/aggregate"):
					called = true
					var body map[string]any
					if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer editor" || json.NewDecoder(r.Body).Decode(&body) != nil || body["aggregates"] == nil {
						t.Errorf("invalid aggregate request")
					}
					json.NewEncoder(w).Encode(map[string]any{"aggregates": tc.Aggregates})
				case strings.HasSuffix(r.URL.Path, "/streams/test"):
					w.Write([]byte(`{"type":"Mutable"}`))
				case strings.HasSuffix(r.URL.Path, "/models/instances/list"):
					w.Write([]byte(`{"items":[]}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			payload := recordsAggregateQuery{recordsQueryPayload: recordsQueryPayload{Mode: "aggregate", View: &recordsView{View: View{Space: "s", ExternalID: "v", Version: "1"}, StreamID: "test"}}, Buckets: tc.Buckets, Metrics: []recordMetric{{Name: "latest", Function: "max", Property: "createdTime"}, {Name: "count", Function: "count"}}}
			raw, err := json.Marshal(map[string]any{"tab": "Records", "recordsQuery": payload})
			if err != nil {
				t.Fatal(err)
			}
			result := ds.query(t.Context(), backend.DataQuery{RefID: "A", JSON: raw}, "Bearer editor")
			if !called || result.Error != nil || len(result.Frames) != len(tc.Fields) {
				t.Fatalf("response %+v", result)
			}
			for i, frame := range result.Frames {
				if frame.RefID != "A" || len(frame.Fields) != len(tc.Fields[i]) {
					t.Fatalf("unexpected frame %+v", frame)
				}
				for j, f := range frame.Fields {
					want := tc.Columns[i][j]
					if f.Name != tc.Fields[i][j] || f.Len() != len(want) {
						t.Fatalf("unexpected field %s (%d rows)", f.Name, f.Len())
					}
					for k, w := range want {
						v, ok := f.ConcreteAt(k)
						if !ok {
							v = nil
						}
						if instant, ok := v.(time.Time); ok {
							v = float64(instant.UnixMilli())
						}
						if v != w {
							t.Errorf("%s row %d: got %v, want %v", f.Name, k, v, w)
						}
					}
					if len(result.Frames) == 2 && j == 1 && (f.Labels["asset"] != "s:a" || f.Config == nil || f.Config.DisplayNameFromDS != "s:a · count") {
						t.Errorf("missing histogram labels: %+v", f)
					}
				}
			}
		})
	}
}

func TestRecordsAggregateRepeatedLabelBudget(t *testing.T) {
	// The group names and values are short. Repeating the property name on each
	// metric field is what puts the output over the frame budget.
	property := strings.Repeat("p", 128<<10)
	plan := &recordsAggregatePlan{Buckets: []recordBucket{{Kind: "uniqueValues", Property: property}, {Kind: "timeHistogram", Property: "createdTime"}}}
	var entries []any
	for i := 0; i < 257; i++ {
		entries = append(entries, map[string]any{"value": i, "aggregates": map[string]any{"bucket_1": map[string]any{"timeHistogramBuckets": []any{map[string]any{"intervalStart": "2025-01-01T00:00:00Z", "aggregates": map[string]any{"count": map[string]int{"count": 1}}}}}}})
	}
	raw, err := json.Marshal(map[string]any{"aggregates": map[string]any{"bucket_0": map[string]any{"uniqueValueBuckets": entries}}})
	if err != nil {
		t.Fatal(err)
	}
	value, err := decodeOrderedJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := recordsAggregateQuery{recordsQueryPayload: recordsQueryPayload{View: &recordsView{}}}
	if _, err := recordsAggregateFrames(recordObject(value), q, plan, nil, "A"); err != errRecordFrameSize {
		t.Fatalf("expected frame budget error, got %v", err)
	}
}
