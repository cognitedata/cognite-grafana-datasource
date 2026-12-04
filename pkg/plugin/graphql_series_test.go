package plugin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestExtractModelSeries(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/graphql-series-extraction.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Label    string
		Root           bool
		Fields, TSKeys []string
		Rows           json.RawMessage
		Expected       []modelSeriesRef
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			rows, err := decodeOrderedJSON(tc.Rows)
			if err != nil {
				t.Fatal(err)
			}
			refs, err := extractModelSeries(rows.([]any), gqlSeriesProjection{tc.Root, tc.Fields}, tc.TSKeys, tc.Label)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(refs, tc.Expected) {
				got, _ := json.Marshal(refs)
				want, _ := json.Marshal(tc.Expected)
				t.Fatalf("got %s\nwant %s", got, want)
			}
		})
	}
}

func TestModelSeriesLabelFallback(t *testing.T) {
	series := &orderedObj{Values: map[string]any{"name": "Series 1"}}
	if got, err := modelSeriesLabel(" \t", series, nil, 8); got != "Series 1" || err != nil {
		t.Fatalf("blank label fallback = %q", got)
	}
}

func TestGraphQLLabelBudget(t *testing.T) {
	decoded, err := decodeOrderedJSON([]byte(`[{"meta":{"tag":"pump"},"related":[{"space":"s","externalId":"x"},{"space":"s","externalId":"y"}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	// Each label includes the same parent object twice.
	label := "{{meta}}/{{meta}}"
	want := `{"tag":"pump"}/{"tag":"pump"}`
	rows := decoded.([]any)
	projection := gqlSeriesProjection{fieldKeys: []string{"related"}}
	refs, err := extractModelSeriesWithBudget(rows, projection, nil, label, 2*len(want))
	if err != nil || len(refs) != 2 || refs[0].Label != want || refs[1].Label != want {
		t.Fatalf("exact budget: %+v, %v", refs, err)
	}
	for _, budget := range []int{0, len(want) - 1, 2*len(want) - 1} {
		refs, err := extractModelSeriesWithBudget(rows, projection, nil, label, budget)
		if err != errModelLabelBudget || refs != nil {
			t.Fatalf("budget %d: got %+v, %v", budget, refs, err)
		}
	}
}
