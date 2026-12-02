package plugin

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func TestSeriesDatapointRequests(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/time-series-requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Kind, Path, Warning string
		Range                     *[2]int64
		Target                    seriesTarget
		Body                      map[string]any
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	defaultQuery := backend.DataQuery{Interval: time.Minute, TimeRange: backend.TimeRange{From: time.UnixMilli(0), To: time.UnixMilli(600000)}}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			q := defaultQuery
			if tc.Range != nil {
				q.TimeRange = backend.TimeRange{From: time.UnixMilli(tc.Range[0]), To: time.UnixMilli(tc.Range[1])}
			}
			plan, err := planSeriesDatapoints(q, tc.Target, tc.Kind)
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
			if plan.Path != tc.Path || plan.Warning != tc.Warning || !reflect.DeepEqual(got, tc.Body) {
				t.Fatalf("got %s %s warning %q; want %s %v warning %q", plan.Path, encoded, plan.Warning, tc.Path, tc.Body, tc.Warning)
			}
		})
	}
}

func TestSeriesDatapointValidation(t *testing.T) {
	var target seriesTarget
	q := backend.DataQuery{}
	if plan, err := planSeriesDatapoints(q, target, "numeric"); plan != nil || err != nil {
		t.Fatal("empty selection should skip the request")
	}
	target.Series.InstanceID = &InstanceID{ExternalID: "series"}
	if _, err := planSeriesDatapoints(q, target, "numeric"); err == nil {
		t.Fatal("accepted partial instance ID")
	}
	target.Series.InstanceID.Space = "s"
	target.Aggregation = "average"
	if _, err := planSeriesDatapoints(q, target, "state"); err == nil || !strings.Contains(err.Error(), "Average is not available for state time series") {
		t.Fatalf("unexpected aggregate validation: %v", err)
	}
	target.TimeZone = "browser"
	if plan, err := planSeriesDatapoints(q, target, "numeric"); err == nil || plan != nil {
		t.Fatal("accepted an unresolved browser zone on an aggregate")
	}
}
