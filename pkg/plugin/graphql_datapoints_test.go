package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
	if result.Error != nil || len(result.Frames) != 3 {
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
