package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRecordsAggregateRequestParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/records-aggregate-requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name                  string
		Query                 recordsAggregateQuery
		Range                 [2]int64
		Points                int64
		Body                  map[string]any
		Warnings, MetricNames []string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			dashboard := recordTimeWindow{tc.Range[0], tc.Range[1]}
			window, _ := recordsWindow(&tc.Query.recordsQueryPayload, dashboard, recordsStream{}, 0)
			plan, err := planRecordsAggregate(tc.Query, window, dashboard, tc.Points)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(plan.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.Body) {
				t.Fatalf("unexpected request: %s", encoded)
			}
			var names []string
			for _, metric := range plan.Metrics {
				names = append(names, metric.Name)
			}
			if !slices.Equal(names, tc.MetricNames) || !slices.Equal(plan.Warnings, tc.Warnings) {
				t.Fatalf("metrics %v, warnings %v", names, plan.Warnings)
			}
		})
	}
}

func TestRecordsAggregateRequestBounds(t *testing.T) {
	q := recordsAggregateQuery{recordsQueryPayload: recordsQueryPayload{View: &recordsView{View: View{ExternalID: strings.Repeat("v", 4096)}}}}
	win := recordTimeWindow{0, 1000}
	for range 150 {
		q.Buckets = append(q.Buckets, recordBucket{Kind: "timeHistogram", Property: "ts"})
	}
	if _, err := planRecordsAggregate(q, &win, win, 100); !errors.Is(err, errRecordsRequestSize) {
		t.Fatalf("expected expanded size error, got %v", err)
	}
	q.View.ExternalID = "v"
	for len(q.Buckets) < 4000 {
		q.Buckets = append(q.Buckets, recordBucket{Property: "site"})
	}
	if _, err := planRecordsAggregate(q, nil, win, 100); err == nil {
		t.Fatal("accepted excessive nesting")
	}
}
