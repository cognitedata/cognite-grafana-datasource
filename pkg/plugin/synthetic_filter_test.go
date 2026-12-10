package plugin

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSyntheticFilterGrammar(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/synthetic-filters.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input string
		Pairs json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Input, func(t *testing.T) {
			pairs, err := parseSyntheticFilter(tc.Input)
			if tc.Pairs == nil {
				if err == nil {
					t.Fatalf("unexpectedly accepted %q", tc.Input)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(pairs)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(tc.Pairs, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %s, want %s", encoded, tc.Pairs)
			}
		})
	}
}

func TestSplitSyntheticFilters(t *testing.T) {
	input := `name^="p", unit.space!="s", unit.space!=null, name!~"a", x>1, x<=5, aggregate="average", aggregate!="sum", alignment="a", granularity="1m", targetUnit="u", targetUnitSystem="si", name=~"p"`
	pairs, err := parseSyntheticFilter(input)
	if err != nil {
		t.Fatal(err)
	}
	groups := splitSyntheticFilters(pairs)
	for _, tc := range []struct {
		group   []syntheticFilterPair
		indices []int
	}{
		{groups.Server, []int{0, 2, 4, 5, 7}},
		{groups.Local, []int{1, 3, 12}},
		{groups.Synthetic, []int{6, 8, 9, 10, 11}},
	} {
		var want []syntheticFilterPair
		for _, i := range tc.indices {
			want = append(want, pairs[i])
		}
		if !reflect.DeepEqual(tc.group, want) {
			t.Errorf("got %+v, want %+v", tc.group, want)
		}
	}
}

func TestSyntheticFilterBounds(t *testing.T) {
	for _, n := range []int{64, 65} {
		input := "x=" + strings.Repeat("{x=", n) + "1" + strings.Repeat("}", n)
		if _, err := parseSyntheticFilter(input); (err == nil) != (n == 64) {
			t.Errorf("depth %d: %v", n, err)
		}
	}
	if _, err := parseSyntheticFilter(strings.Repeat(" ", maxSyntheticExpressionBytes+1)); err == nil {
		t.Error("accepted oversized filter")
	}
}

func FuzzSyntheticFilter(f *testing.F) {
	for _, input := range []string{`a=~'x\',b=1'`, `a=~'x\'`, `a=[{b="x"}]`, `a=1,`} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		pairs, err := parseSyntheticFilter(input)
		if err != nil {
			return
		}
		groups := splitSyntheticFilters(pairs)
		if len(groups.Synthetic)+len(groups.Local)+len(groups.Server) != len(pairs) {
			t.Fatal("lost filter pair")
		}
	})
}
