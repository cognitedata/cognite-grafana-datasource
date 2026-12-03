package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestModelSchemaProjection(t *testing.T) {
	var schema gqlSchema
	err := json.Unmarshal([]byte(`{
        "queryType":{"name":"ModelQuery"},
        "types":[
            {"name":"ModelQuery","fields":[{"name":"assets","type":{"name":"Assets"}},{"name":"series","type":{"name":"SeriesConnection"}}]},
            {"name":"Assets","fields":[{"name":"items","type":{"ofType":{"ofType":{"name":"Asset"}}}}]},
            {"name":"Asset","fields":[{"name":"primary","type":{"name":"Sensor"}},{"name":"history","type":{"name":"SeriesConnection"}}]},
            {"name":"Valve","fields":[{"name":"relatedAsset","type":{"name":"Asset"}}]},
            {"name":"Pump","fields":[{"name":"pressure","type":{"name":"Sensor"}}]},
            {"name":"SeriesConnection","fields":[{"name":"edges","type":{"ofType":{"name":"SeriesEdge"}}}]},
            {"name":"SeriesEdge","fields":[{"name":"node","type":{"name":"Sensor"}}]},
            {"name":"Sensor","interfaces":[{"name":"CogniteTimeSeries"}]}
        ]}`), &schema)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query, root string
		rowIsSeries bool
		keys        []string
	}{
		{"{ s:series { edges { node { externalId } } } }", "s", true, nil},
		{"{ assets { items { name p:primary { space } history { edges { node { externalId } } } p:primary { externalId } } } series { edges { node { space } } } }", "assets", false, []string{"p", "history"}},
		{"fragment Picks on Pump { gauge:pressure { name } } query Read { assets { items { ...Picks ... on Asset { primary { space } } } } }", "assets", false, []string{"gauge", "primary"}},
		{"{ assets { items { name } } }", "assets", false, nil},
		{"{ assets @skip(if:true) {items{name}} series { edges {node { externalId }} } }", "series", true, nil},
		{"query Q($show:Boolean=false) { ...A @include(if:$show) ... on ModelQuery @skip(if:true){assets {items{name}}} series {edges{node{space}}} } fragment A on ModelQuery {assets {items{name}}}", "series", true, nil},
		{"{ assets { items { ... on Pump { reading:pressure { name } } ... on Valve { reading:relatedAsset { name } } primary {space} } } }", "assets", false, []string{"primary"}},
		{"{ assets { items { ... on Valve { reading:relatedAsset {name} } ... on Pump { reading:pressure {name} } } } }", "assets", false, nil},
		{"{ assets @skip(if:true) {items{name}} }", "", false, nil},
		{"{ assets { items { name } } assets { items { primary { externalId } } } }", "assets", false, []string{"primary"}},
		{"{ series { edges { node { _root: externalId } } } }", "series", true, nil},
		{"{ assets { items { _root: primary { externalId } } } }", "assets", false, []string{"_root"}},
	} {
		root, err := firstModelField(tc.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := schema.projectSeries(root); root.key != tc.root || got.rowIsSeries != tc.rowIsSeries || !slices.Equal(got.fieldKeys, tc.keys) {
			t.Errorf("%s: root=%q, projection=%+v; want root=%q rowIsSeries=%t fieldKeys=%v", tc.query, root.key, got, tc.root, tc.rowIsSeries, tc.keys)
		}
	}
}

func TestModelSelectionDirectiveVariables(t *testing.T) {
	const query = "query Q($skip:Boolean=false){ assets @skip(if:$skip){items{name}} series{edges{node{name}}} }"
	root, err := firstModelField(query, map[string]any{"skip": true})
	if err != nil || root.key != "series" {
		t.Fatalf("root=%s err=%v", root.key, err)
	}
	if _, err := firstModelField(query, map[string]any{"skip": nil}); err == nil {
		t.Fatal("explicit null fell back to variable default")
	}
}

func TestModelSelectionRejectsInvalidExpansion(t *testing.T) {
	repeated := "query { ...F0 } "
	for i := 0; i < 15; i++ {
		repeated += fmt.Sprintf("fragment F%d on Query { ...F%d ...F%d } ", i, i+1, i+1)
	}
	repeated += "fragment F15 on Query { value }"
	for _, query := range []string{
		"mutation { edit }", "query A { a } query B { b }", "{ ...Missing }",
		"{ ...A } fragment A on Query { ...B } fragment B on Query { ...A }",
		"{" + strings.Repeat(" child {", 66) + " value " + strings.Repeat("}", 67), repeated,
	} {
		if _, err := firstModelField(query, nil); err == nil {
			t.Errorf("accepted %.80s", query)
		}
	}
}

func TestFetchModelSchemaCache(t *testing.T) {
	calls := 0
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.Contains(r.URL.EscapedPath(), "/userapis/spaces/test%20space/datamodels/a%2Fb/versions/") {
			t.Errorf("unexpected path %s", r.URL.EscapedPath())
		}
		var body struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Query != modelSchemaQuery {
			t.Errorf("unexpected schema request: %v", err)
		}
		if calls == 1 {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"unavailable"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"__schema":{"queryType":{"name":"Query"},"types":[]}}}`))
	})
	if err := validateReadOnlyGraphQL(modelSchemaQuery); err != nil {
		t.Fatal(err)
	}
	model := View{"test space", "a/b", "v1"}
	if _, err := ds.fetchModelSchema(context.Background(), "Bearer alice", model); err == nil {
		t.Fatal("accepted GraphQL error")
	}
	for _, tc := range []struct {
		auth, version string
		wantCalls     int
	}{
		{"Bearer alice", "v1", 2}, {"Bearer alice", "v1", 2}, {"Bearer bob", "v1", 3}, {"Bearer alice", "v2", 4},
	} {
		model.Version = tc.version
		s, err := ds.fetchModelSchema(t.Context(), tc.auth, model)
		if err != nil || s.QueryType.Name != "Query" || calls != tc.wantCalls {
			t.Fatalf("schema=%+v err=%v calls=%d, want %d", s, err, calls, tc.wantCalls)
		}
	}
}
