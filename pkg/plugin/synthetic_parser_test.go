package plugin

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSyntheticParserParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/synthetic-expressions.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input    string
		Composed *string
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Input, func(t *testing.T) {
			expr, err := parseSyntheticExpression(tc.Input)
			if tc.Composed == nil {
				if err == nil {
					t.Fatalf("accepted %q", tc.Input)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := expr.compose(nil); got != *tc.Composed {
				t.Errorf("got %q, want %q", got, *tc.Composed)
			}
		})
	}
}

func TestSyntheticParserBounds(t *testing.T) {
	wrap := func(left, body, right string, n int) string {
		return strings.Repeat(left, n) + body + strings.Repeat(right, n)
	}
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{wrap("(", "[[pump]]", ")", 64), true}, {wrap("(", "$pump", ")", 65), false},
		{"map(A," + wrap("[", `"x"`, "]", 63) + ",[2],0)", true}, {"map(A," + wrap("[", `"x"`, "]", 64) + ",[2],0)", false},
		{strings.Repeat(" ", maxSyntheticExpressionBytes) + "A", false},
	} {
		if _, err := parseSyntheticExpression(tc.input); (err == nil) != tc.valid {
			t.Errorf("size %d, want valid=%v: %v", len(tc.input), tc.valid, err)
		}
	}
}

func TestSyntheticParserSubstitution(t *testing.T) {
	expr, err := parseSyntheticExpression("pow(map(A, ['A'], [1], 0), avg(B)) + $A")
	if err != nil {
		t.Fatal(err)
	}
	got := expr.compose(func(term syntheticTerm) (string, bool) {
		if term.call == "avg" {
			return "group", true
		}
		if term.reference.Name == "A" && !term.reference.Template {
			return "series", true
		}
		return "", false
	})
	if got != `pow(map(series, ["A"], [1], 0), group) + $A` {
		t.Error(got)
	}
}

func FuzzSyntheticExpression(f *testing.F) {
	for _, s := range []string{"A+-1", "map(A,[{x=true}],[1],0)", "[[x]]", "pow(("} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if expr, err := parseSyntheticExpression(input); err == nil && expr.compose(nil) == "" {
			t.Error("empty expression")
		}
	})
}
