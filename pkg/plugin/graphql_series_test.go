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
			refs := extractModelSeries(rows.([]any), gqlSeriesProjection{tc.Root, tc.Fields}, tc.TSKeys, tc.Label)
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
	if got := modelSeriesLabel(" \t", series, nil); got != "Series 1" {
		t.Fatalf("blank label fallback = %q", got)
	}
}
