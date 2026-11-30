package plugin

import (
	"compress/gzip"
	"net/http"
	"reflect"
	"testing"

	pb "github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestDatapointWireFrameParity(t *testing.T) {
	for _, tc := range []struct{ kind, aggregate, variant, wirePoints, jsonPoints string }{
		{"numeric", "", "numericDatapoints", `[{},{"timestamp":1,"nullValue":true}]`, `[{"timestamp":0,"value":0},{"timestamp":1,"value":null}]`},
		{"string", "", "stringDatapoints", `[{},{"timestamp":1,"value":"\u03bb"}]`, `[{"timestamp":0,"value":""},{"timestamp":1,"value":"\u03bb"}]`},
		{"state", "", "stateDatapoints", `[{"numericValue":0},{"timestamp":1,"stringValue":"on"}]`, `[{"timestamp":0,"numericValue":0},{"timestamp":1,"stringValue":"on"}]`},
		{"numeric", "average", "aggregateDatapoints", `[{"average":1.5}]`, `[{"timestamp":0,"average":1.5}]`},
		{"string", "interpolation", "stringAggregateDatapoints", `[{"interpolation":""},{"timestamp":1}]`, `[{"timestamp":0,"interpolation":""},{"timestamp":1}]`},
		{"state", "stateCount", "stateAggregateDatapoints", `[{"stateAggregates":[{"numericValue":0,"stateCount":3}]}]`, `[{"timestamp":0,"stateAggregates":[{"numericValue":0,"stateCount":3}]}]`},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			var message pb.DataPointListResponse
			if err := protojson.Unmarshal([]byte(`{"items":[{"`+tc.variant+`":{"datapoints":`+tc.wirePoints+`}}]}`), &message); err != nil {
				t.Fatal(err)
			}
			wire, err := proto.Marshal(&message)
			if err != nil {
				t.Fatal(err)
			}
			var expected data.Frames
			for _, media := range []string{"application/json", "application/protobuf"} {
				ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", media)
					w.Header().Set("Content-Encoding", "gzip")
					payload := wire
					if media == "application/json" {
						payload = []byte(`{"items":[{"datapoints":` + tc.jsonPoints + `}]}`)
					}
					gz := gzip.NewWriter(w)
					if _, err := gz.Write(payload); err != nil {
						t.Error(err)
					}
					if err := gz.Close(); err != nil {
						t.Error(err)
					}
				})
				resp, err := ds.client.Datapoints(t.Context(), "Bearer test", "/timeseries/data/list", map[string]any{"aggregates": []string{tc.aggregate}, "items": []any{map[string]any{"id": 1}}})
				if err != nil || len(resp.Items) != 1 {
					t.Fatalf("response: %+v %v", resp, err)
				}
				frames, err := buildDatapointFrames("A", resp.Items[0].Datapoints, datapointFrameOptions{Kind: tc.kind, Aggregate: tc.aggregate, Label: "series", EndMS: 2, States: []StateSetEntry{{NumericValue: 0, StringValue: "off"}, {NumericValue: 1, StringValue: "on"}}})
				if err != nil || len(frames) != 1 {
					t.Fatalf("frames: %+v %v", frames, err)
				}
				if media == "application/json" {
					expected = frames
				} else if !reflect.DeepEqual(expected, frames) {
					t.Fatal("JSON and protobuf frames differ")
				}
			}
		})
	}
}
