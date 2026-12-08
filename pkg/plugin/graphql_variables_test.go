package plugin

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func TestVariableOptions(t *testing.T) {
	for _, tc := range []struct {
		name, data, field, display string
		want                       []variableOption
	}{
		{"edge scalar and fallback", `{"empty":null,"list":{"edges":[{},{"node":{"n":false,"meta":{"label":"Off"}}},{"node":{"id":0}},{"node":{"n":[1],"id":123}}]}}`, "n", "meta.label", []variableOption{{"Off", "false"}, {"0", "0"}}},
		{"first populated root", `{"summary":{},"list":{"items":[{"name":"ignored"}]}}`, "name", "", []variableOption{}},
		{"unique nested ref", `{"list":[{"asset":{"space":" s ","externalId":"a<&"}},{"asset":{"space":"s","externalId":"b"},"unit":{"space":"s","externalId":"u"}}]}`, "__instanceId", "", []variableOption{{`{"space":"s","externalId":"a<&"}`, `{"space":"s","externalId":"a<&"}`}}},
		{"trim instance reference", `{"list":[{"space":"\ufeffs","externalId":"\ufeffpump-1\ufeff"},{"space":"s","externalId":"\ufeff"},{"space":"\ufeff","externalId":"a"}]}`, "__instanceId", "", []variableOption{{`{"space":"s","externalId":"pump-1"}`, `{"space":"s","externalId":"pump-1"}`}}},
		{"nested value and missing path", `{"list":[{"meta":{"v":false,"label":"Off"}},{"id":3}]}`, "meta.v", "meta.label", []variableOption{{"Off", "false"}, {"3", "3"}}},
		{"explicit relation", `{"list":{"items":[{"asset":{"space":"s","externalId":"asset:1"},"name":"Pump"}]}}`, "asset", "name", []variableOption{{"Pump", `{"space":"s","externalId":"asset:1"}`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := decodeOrderedJSON([]byte(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if got := graphQLVariableOptions(data, tc.field, tc.display); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestGraphQLVariableResource(t *testing.T) {
	calls := 0
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.EscapedPath() != "/api/v1/projects/test-project/userapis/spaces/s/datamodels/m%2Fx/versions/1/graphql" || r.Header.Get("Authorization") != "Bearer editor" {
			t.Error("unexpected upstream request")
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		switch body["query"] {
		case "{ok}":
			w.Write([]byte(`{"data":{"ok":{"items":[{"name":"Pump"}]}}}`))
		case "{errors}":
			w.Write([]byte(`{"errors":[{"message":"one"},"two"]}`))
		default:
			t.Errorf("unexpected upstream query %q", body["query"])
		}
	})
	for _, tc := range []struct {
		kind, query, model string
		status             int
		contains           string
	}{
		{"graphql", "{ok}", "m/x", 200, `"items":[{"text":"Pump","value":"Pump"}]`},
		{"graphql", "{errors}", "m/x", 400, "one; two"},
		{"graphql", "mutation {write}", "m/x", 400, "read-only"},
		{"", "{ok}", "m/x", 400, "Only GraphQL"},
		{"assets", "{ok}", "m/x", 400, "Only GraphQL"},
		{"graphql", "{ok}", "", 200, `"items":[]`},
	} {
		body, _ := json.Marshal(map[string]any{"queryType": tc.kind, "graphqlQuery": tc.query, "dataModel": View{Space: "s", ExternalID: tc.model, Version: "1"}})
		req := &backend.CallResourceRequest{Path: "variables/query", Method: "POST", Body: body}
		req.SetHTTPHeader(backend.OAuthIdentityTokenHeaderName, "Bearer editor")
		sender := &captureResourceSender{}
		if err := ds.CallResource(t.Context(), req, sender); err != nil {
			t.Fatal(err)
		}
		if sender.resp.Status != tc.status || !strings.Contains(string(sender.resp.Body), tc.contains) {
			t.Fatalf("unexpected response %+v: %s", sender.resp, sender.resp.Body)
		}
	}
	if calls != 2 {
		t.Errorf("got %d upstream calls, want 2", calls)
	}
}
