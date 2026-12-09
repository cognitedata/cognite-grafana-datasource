package plugin

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSyntheticVariableGrammar(t *testing.T) {
	var cases struct {
		Definitions []struct {
			Input, Issue string
			Others       []string
		}
		Reserved, Variables, Templates, Invalid []string
	}
	raw, err := os.ReadFile("../../testdata/backend-parity/synthetic-variables.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases.Definitions {
		if got := validateSyntheticVariableName(tc.Input, tc.Others); got != tc.Issue {
			t.Errorf("%q: got %q, want %q", tc.Input, got, tc.Issue)
		}
	}
	for _, name := range cases.Reserved {
		if got := validateSyntheticVariableName(name, nil); got != `"`+name+`" is a function name` {
			t.Errorf("reserved name %q: %s", name, got)
		}
	}
	for _, s := range append(cases.Reserved, cases.Invalid...) {
		if ref, ok := readSyntheticReference(s); ok && ref.Name == s {
			t.Errorf("accepted %q", s)
		}
	}
	for _, tc := range []struct {
		inputs   []string
		template bool
	}{{cases.Variables, false}, {cases.Templates, true}} {
		for _, s := range tc.inputs {
			ref, ok := readSyntheticReference(s + " + B")
			if !ok || ref.Name != s || ref.Template != tc.template {
				t.Errorf("%q: got %+v, %t", s, ref, ok)
			}
		}
	}
}

func TestSyntheticExpressionBounds(t *testing.T) {
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{strings.Repeat("é", maxSyntheticExpressionBytes/2), true},
		{strings.Repeat("é", maxSyntheticExpressionBytes/2) + "x", false},
		{strings.Repeat("(", 64) + "A" + strings.Repeat(")", 64), true},
		{strings.Repeat("[", 65) + strings.Repeat("]", 65), false},
		{`map(A, ["a\"["], ['}'], 0)`, true},
		{`A + ([)]`, false}, {`")`, false}, {")(", false}, {`("x`, false},
	} {
		if err := validateSyntheticExpressionBounds(tc.input); (err == nil) != tc.valid {
			t.Errorf("size %d, expected valid=%t: %v", len(tc.input), tc.valid, err)
		}
	}
}

func FuzzSyntheticReference(f *testing.F) {
	for _, seed := range []string{"A", "${x:raw}", "[[x]]", "$", "pi()", "2bad"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		ref, ok := readSyntheticReference(input)
		if ok && (ref.Name == "" || !strings.HasPrefix(input, ref.Name)) {
			t.Fatalf("invalid reference span: %+v", ref)
		}
		if ok {
			again, matched := readSyntheticReference(ref.Name)
			if !matched || again != ref {
				t.Fatalf("unstable reference: %+v", ref)
			}
		}
	})
}
