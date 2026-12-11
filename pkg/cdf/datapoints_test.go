package cdf

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	pb "github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestDatapointsProtobufVariants(t *testing.T) {
	for _, tc := range []struct {
		name, variant, point string
		expected             map[string]any
	}{
		{"numeric zero", "numericDatapoints", `{"timestamp":0,"value":0}`, map[string]any{"timestamp": json.Number("0"), "value": float64(0)}},
		{"numeric nonfinite", "numericDatapoints", `{"timestamp":1,"value":"NaN"}`, map[string]any{"value": nil}},
		{"numeric null", "numericDatapoints", `{"timestamp":1,"nullValue":true}`, map[string]any{"value": nil}},
		{"string empty", "stringDatapoints", `{"timestamp":1,"value":""}`, map[string]any{"value": ""}},
		{"string null", "stringDatapoints", `{"timestamp":1,"nullValue":true}`, map[string]any{"value": nil}},
		{"aggregate zero", "aggregateDatapoints", `{"timestamp":0,"average":0,"maxDatapoint":{"timestamp":0,"value":0}}`, map[string]any{"average": float64(0), "maxDatapoint": map[string]any{"timestamp": json.Number("0"), "value": float64(0)}}},
		{"string aggregate optional empty", "stringAggregateDatapoints", `{"timestamp":1,"count":0,"stepInterpolation":""}`, map[string]any{"count": float64(0), "stepInterpolation": ""}},
		{"state raw", "stateDatapoints", `{"timestamp":1,"numericValue":0,"stringValue":""}`, map[string]any{"numericValue": json.Number("0"), "stringValue": ""}},
		{"state aggregate", "stateAggregateDatapoints", `{"timestamp":1,"interpolation":{"numericValue":0},"stateAggregates":[{"numericValue":0,"stateCount":0}]}`, map[string]any{"interpolation": map[string]any{"numericValue": json.Number("0")}, "stateAggregates": []any{map[string]any{"numericValue": json.Number("0"), "stateCount": json.Number("0")}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var message pb.DataPointListResponse
			raw := []byte(`{"items":[{"id":"9007199254740991","instanceId":{"space":"s","externalId":"ts"},"unitExternalId":"pressure:bar","nextCursor":"next","` + tc.variant + `":{"datapoints":[` + tc.point + `]}}]}`)
			if err := protojson.Unmarshal(raw, &message); err != nil {
				t.Fatal(err)
			}
			wire, err := proto.Marshal(&message)
			if err != nil {
				t.Fatal(err)
			}
			// An unknown future field must not break decoding.
			wire = append(wire, 0xa0, 0x06, 0x01)
			var result DatapointsResponse
			if err := result.decode(wire, "application/protobuf; charset=binary", aggregateSelection{Aggregates: []string{"average", "maxDatapoint", "count", "stepInterpolation", "stateCount", "interpolation"}}); err != nil {
				t.Fatal(err)
			}
			item := result.Items[0]
			if item.ID != 9007199254740991 || item.InstanceID.ExternalID != "ts" || item.UnitExternalID != "pressure:bar" || item.NextCursor != "next" {
				t.Fatal("metadata lost")
			}
			for key, want := range tc.expected {
				if !reflect.DeepEqual(item.Datapoints[0][key], want) {
					t.Errorf("%s got %#v want %#v", key, item.Datapoints[0][key], want)
				}
			}
			if tc.variant == "stringAggregateDatapoints" {
				if _, ok := item.Datapoints[0]["interpolation"]; ok {
					t.Fatal("absent optional field became present")
				}
			}
		})
	}
}

func TestDatapointTransportContentTypes(t *testing.T) {
	for _, path := range []string{"/timeseries/data/list", "/timeseries/data/latest"} {
		for _, media := range []string{"application/protobuf", "application/json"} {
			t.Run(path+media, func(t *testing.T) {
				client, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
					if got := r.Header.Get("x-cdp-app"); got != "Cognite Grafana Datasource (Go)" {
						t.Errorf("unexpected CDF application header %q", got)
					}
					if r.Header.Get("Accept") != "application/protobuf" || r.Header.Get("Accept-Encoding") != "gzip" {
						t.Error("missing negotiation")
					}
					w.Header().Set("Content-Type", media)
					w.Header().Set("Content-Encoding", "gzip")
					raw := []byte(`{"items":[]}`)
					if media == "application/protobuf" {
						raw = nil
					}
					_, _ = w.Write(gzipBytes(t, raw))
				}, false)
				got, err := client.Datapoints(context.Background(), "Bearer test", path, map[string]any{"items": []any{}})
				if err != nil || len(got.Items) != 0 {
					t.Fatalf("empty response failed: %v", err)
				}
			})
		}
	}
	for _, tc := range []struct {
		status          int
		media, encoding string
		raw             []byte
	}{
		{200, "application/protobuf", "", []byte{0xff}},
		{200, "application/protobuf", "gzip", []byte("broken")},
		{200, "text/html", "", []byte("wrong proxy")},
		{403, "application/json", "gzip", gzipBytes(t, []byte(`{"error":{"message":"denied Bearer secret-token"}}`))},
	} {
		t.Run(tc.media+tc.encoding+strconv.Itoa(tc.status), func(t *testing.T) {
			client, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.media)
				w.Header().Set("Content-Encoding", tc.encoding)
				w.WriteHeader(tc.status)
				_, _ = w.Write(tc.raw)
			}, false)
			_, err := client.Datapoints(context.Background(), "Bearer secret-token", "/timeseries/data/list", nil)
			var downstream *Error
			if !errors.As(err, &downstream) || strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("unsafe/missing error: %v", err)
			}
			want := 502
			if tc.status == 403 {
				want = 403
			}
			if downstream.Status != want {
				t.Fatalf("status %d", downstream.Status)
			}
		})
	}
}

func TestDatapointJSONEnvelope(t *testing.T) {
	for _, body := range []string{`{"items":[]} garbage`, `{"items":[]} {}`, `null`, `{}`, `{"items":null}`, `{"items":{}}`} {
		var result DatapointsResponse
		if err := result.decode([]byte(body), "application/json", aggregateSelection{}); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	var result DatapointsResponse
	if err := result.decode([]byte("{\"items\":[]} \n"), "application/json", aggregateSelection{}); err != nil || result.Items == nil {
		t.Fatalf("valid empty envelope: %v", err)
	}
}

func numericAggregateWire(t testing.TB, n int) []byte {
	t.Helper()
	points := make([]*pb.AggregateDatapoint, n)
	for i := range points {
		points[i] = &pb.AggregateDatapoint{Timestamp: int64(i)}
	}
	item := &pb.DataPointListItem{Id: 2, DatapointType: &pb.DataPointListItem_AggregateDatapoints{AggregateDatapoints: &pb.AggregateDatapoints{Datapoints: points}}}
	wire, err := proto.Marshal(&pb.DataPointListResponse{Items: []*pb.DataPointListItem{item}})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestProjectedAggregateAndPointBudget(t *testing.T) {
	selection := aggregateSelection{Aggregates: []string{"sum"}, Items: []aggregateItem{{ID: 1}, {ID: 2, Aggregates: []string{"average"}}}}
	var result DatapointsResponse
	if err := result.decode(numericAggregateWire(t, 1), "application/protobuf", selection); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"timestamp": json.Number("0"), "average": float64(0)}
	if got := result.Items[0].Datapoints[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %+v, want %+v", got, want)
	}
	if err := result.decode(numericAggregateWire(t, maxDecodedPoints+1), "application/protobuf", selection); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("oversized page: %v", err)
	}
}

func BenchmarkAggregatePageDecode(b *testing.B) {
	wire := numericAggregateWire(b, 10000)
	selection := aggregateSelection{Aggregates: []string{"average"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var response DatapointsResponse
		if err := response.decode(wire, "application/protobuf", selection); err != nil {
			b.Fatal(err)
		}
	}
}

func TestOmittedSeriesBeforeRepeatedAggregateRequests(t *testing.T) {
	selection := aggregateSelection{Aggregates: []string{"average"}, Items: []aggregateItem{
		{ID: 404}, {ID: 2}, {ID: 2, Aggregates: []string{"max"}},
	}}
	var message pb.DataPointListResponse
	err := protojson.Unmarshal([]byte(`{"items":[{"id":2,"aggregateDatapoints":{"datapoints":[{"average":3}]}},{"id":2,"aggregateDatapoints":{"datapoints":[{"max":8}]}}]}`), &message)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(&message)
	if err != nil {
		t.Fatal(err)
	}
	var result DatapointsResponse
	if err := result.decode(wire, "application/protobuf", selection); err != nil {
		t.Fatal(err)
	}
	want := []DatapointSeries{
		{ID: 2, Datapoints: []map[string]any{{"timestamp": json.Number("0"), "average": float64(3)}}},
		{ID: 2, Datapoints: []map[string]any{{"timestamp": json.Number("0"), "max": float64(8)}}},
	}
	if !reflect.DeepEqual(result.Items, want) {
		t.Errorf("decoded %+v, want %+v", result.Items, want)
	}
}
