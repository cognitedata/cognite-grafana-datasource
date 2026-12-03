package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestGraphQLItemsAndEdgesTableFlattening(t *testing.T) {
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v1/projects/test-project/userapis/spaces/cdf%20sp/datamodels/m%2Fx/versions/1/graphql" {
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		q := body["query"]
		if strings.Contains(q, "edges") {
			w.Write([]byte(`{"data":{"aliasRows":{"edges":[{"node":{"name":"AssetA","meta":{"tag":"T1"},"createdTime":"2026-01-01T00:00:00Z"}},{}]}}}`))
			return
		}
		w.Write([]byte(`{"data":{"listCogniteAsset":{"items":[{"name":"Pump","parent":{"externalId":"PLANT"},"lastUpdatedTime":1767225600000}]}}}`))
	})

	t.Run("items flattening with DateFields and ordered columns", func(t *testing.T) {
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer alice"},
			Queries: []backend.DataQuery{
				{
					RefID: "A",
					JSON: []byte(`{
						"tab": "Data Models",
						"flexibleDataModellingQuery": {
							"space": "cdf sp",
							"externalId": "m/x",
							"version": "1",
							"queryType": "instances",
							"graphQlQuery": "query MyQ { listCogniteAsset { items { name parent { externalId } lastUpdatedTime } } }"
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
		if len(qResp.Frames) != 1 || qResp.Frames[0].Name != "items" {
			t.Fatalf("expected items frame, got %+v", qResp.Frames)
		}
		f := qResp.Frames[0]
		if f.Rows() != 2 {
			t.Fatalf("expected 2 flattened rows (object + scalar), got %d", f.Rows())
		}
		wantCols := []string{"item", "name", "externalId", "itemKey", "lastUpdatedTime"}
		if len(f.Fields) != len(wantCols) {
			t.Fatalf("expected cols %v, got %d fields", wantCols, len(f.Fields))
		}
		for i, c := range wantCols {
			if f.Fields[i].Name != c {
				t.Fatalf("col %d = %q, want %q", i, f.Fields[i].Name, c)
			}
		}
		if f.Fields[4].Type() != data.FieldTypeNullableTime {
			t.Fatalf("expected nullable time field for lastUpdatedTime, got %s", f.Fields[4].Type())
		}
	})

	t.Run("edges flattening with alias and missing node", func(t *testing.T) {
		resp, err := ds.QueryData(context.Background(), &backend.QueryDataRequest{
			Headers: map[string]string{"Authorization": "Bearer alice"},
			Queries: []backend.DataQuery{
				{
					RefID: "B",
					JSON: []byte(`{
						"tab": "Data Models",
						"flexibleDataModellingQuery": {
							"space": "cdf sp",
							"externalId": "m/x",
							"version": "1",
							"queryType":"instances", "graphQlQuery": "{ aliasRows: listCogniteAsset { edges { node { name meta { tag } createdTime } } } }"
						}
					}`),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		qResp := resp.Responses["B"]
		if qResp.Error != nil {
			t.Fatalf("unexpected error: %v", qResp.Error)
		}
		f := qResp.Frames[0]
		if f.Name != "edges" || f.Rows() != 3 {
			t.Fatalf("expected edges frame with 3 rows, got name=%q rows=%d", f.Name, f.Rows())
		}
		if f.Fields[0].Name != "node" {
			t.Fatalf("expected first col 'node', got %q", f.Fields[0].Name)
		}
	})
}

func TestGraphQLInstancesQueryBoundary(t *testing.T) {
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected upstream request")
		w.WriteHeader(500)
	})
	for _, tc := range []struct {
		mode, query string
		status      backend.Status
	}{
		{"numeric", "{ a }", 501}, {"", "{ a }", 501}, {"string", "{ a }", 501}, {"state", "{ a }", 501},
		{"instances", "mutation { edit }", 400}, {"instances", "query A { a } query B { b }", 400},
	} {
		raw, err := json.Marshal(map[string]any{"tab": "Data Models", "flexibleDataModellingQuery": map[string]string{"space": "s", "externalId": "dm", "version": "1", "graphQlQuery": tc.query, "queryType": tc.mode}})
		if err != nil {
			t.Fatal(err)
		}
		got := ds.query(t.Context(), backend.DataQuery{JSON: raw}, "Bearer test")
		if got.Status != tc.status {
			t.Errorf("%s %q: got %v want %d", tc.mode, tc.query, got, tc.status)
		}
	}
}

func TestGraphQLInstancesErrorAndEmptyResults(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantError  string
		frames     int
	}{
		{"empty", `{"data":{"rows":{"items":[]}}}`, "", 1},
		{"direct list", `{"data":{"rows":[]}}`, "", 0},
		{"missing root", `{"data":{}}`, "no rows", 0},
		{"partial data with error", `{"data":{"rows":{"items":[]}},"errors":[{"message":"invalid selection"}]}`, "invalid selection", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(tc.body)) })
			got := ds.query(t.Context(), backend.DataQuery{RefID: "Z", JSON: []byte(`{"tab":"Data Models","flexibleDataModellingQuery":{"space":"s","externalId":"dm","version":"1","queryType":"instances","graphQlQuery":"fragment F on Query { rows:list { items { name } } } query { ...F }"}}`)}, "Bearer test")
			if len(got.Frames) != tc.frames || (tc.wantError == "") != (got.Error == nil) || (got.Error != nil && !strings.Contains(got.Error.Error(), tc.wantError)) {
				t.Fatalf("unexpected result: %+v", got)
			}
			if tc.frames == 1 && (got.Frames[0].RefID != "Z" || got.Frames[0].Rows() != 0) {
				t.Fatal("invalid empty table")
			}
		})
	}
}

func TestModelTableFieldValues(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []any
		kind   data.FieldType
		want   any
	}{
		{"numeric text", []any{" 12.5e1 ", nil}, data.FieldTypeNullableFloat64, 125.0},
		{"boolean text", []any{"FALSE", "True"}, data.FieldTypeNullableBool, false},
		{"ordinary text", []any{"pump"}, data.FieldTypeNullableString, "pump"},
		{"mixed number first", []any{json.Number("12"), "open"}, data.FieldTypeJSON, nil},
		{"mixed string first", []any{"open", json.Number("12")}, data.FieldTypeJSON, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := modelTableField("value", len(tc.values), func(i int) any { return tc.values[i] })
			if f.Type() != tc.kind {
				t.Fatalf("got %s, want %s", f.Type(), tc.kind)
			}
			if tc.kind == data.FieldTypeJSON {
				for i, v := range tc.values {
					want, _ := json.Marshal(v)
					if string(f.At(i).(json.RawMessage)) != string(want) {
						t.Errorf("cell %d lost original value", i)
					}
				}
			} else if got, _ := f.ConcreteAt(0); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModelTableExpansionBudget(t *testing.T) {
	wide := &orderedObj{Keys: []string{"values"}, Values: map[string]any{"values": make([]any, 1_000_001)}}
	if _, err := modelTableFrame("items", "A", []any{wide}); err == nil {
		t.Fatal("accepted an oversized list")
	}
	var sparse []any
	for i := 0; i < 1500; i++ {
		key := strconv.Itoa(i)
		sparse = append(sparse, &orderedObj{Keys: []string{key}, Values: map[string]any{key: i}})
	}
	if _, err := modelTableFrame("items", "A", sparse); err == nil {
		t.Fatal("accepted an oversized sparse frame")
	}
}
