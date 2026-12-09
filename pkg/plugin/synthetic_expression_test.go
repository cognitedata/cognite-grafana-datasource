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

func TestSyntheticExpressionSize(t *testing.T) {
	limit := strings.Repeat("é", maxSyntheticExpressionBytes/2)
	if err := validateSyntheticExpressionSize(limit); err != nil {
		t.Fatal(err)
	}
	if err := validateSyntheticExpressionSize(limit + "x"); err == nil {
		t.Fatal("accepted oversized expression")
	}
}

func TestSyntheticExpressionDepth(t *testing.T) {
	var depth syntheticExpressionDepth
	for i := 0; i < maxSyntheticExpressionDepth; i++ {
		child, err := depth.descend()
		if err != nil || int(child) != i+1 {
			t.Fatalf("level %d: %d, %v", i+1, child, err)
		}
		depth = child
	}
	if _, err := depth.descend(); err == nil {
		t.Fatal("accepted a 65th nested production")
	}
	for _, leaf := range []string{"[[pump]]", "$pump", "${pump:raw}"} {
		ref, ok := readSyntheticReference(leaf)
		if !ok || ref.Name != leaf || !ref.Template {
			t.Errorf("expected a single template token for %q", leaf)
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
