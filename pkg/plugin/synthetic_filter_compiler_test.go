package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSyntheticFilterCompilerParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/synthetic-filter-compiler.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Properties map[string]any
		Instances  []json.RawMessage
		Cases      []struct {
			Input, Metadata, Error string
			Server                 map[string]any
			Matches                []bool
		}
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	view := View{Space: "s", ExternalID: "v", Version: "1"}
	typed := &orderedViewDef{View: view, Properties: map[string]any{}}
	for key, typ := range fixture.Properties {
		typed.Properties[key] = map[string]any{"type": typ}
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Metadata+"/"+tc.Input, func(t *testing.T) {
			def := typed
			switch tc.Metadata {
			case "unknown":
				def = nil
			case "empty":
				def = &orderedViewDef{View: view}
			}
			plan, err := planSyntheticFilter("A", tc.Input, view, def)
			if tc.Error != "" {
				if err == nil || err.Error() != tc.Error {
					t.Fatalf("expected %s, got %v", tc.Error, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(plan.Server)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.Server) {
				t.Errorf("got %s, want %v", encoded, tc.Server)
			}
			if (len(plan.Local) > 0) != (tc.Matches != nil) {
				t.Fatal("local predicates differ")
			}
			for i, want := range tc.Matches {
				var instance instanceProperties
				if err := json.Unmarshal(fixture.Instances[i], &instance); err != nil {
					t.Fatal(err)
				}
				matched, err := plan.matches(t.Context(), instance)
				if err != nil || matched != want {
					t.Errorf("instance %d: got %t, %v, want %t", i, matched, err, want)
				}
			}
		})
	}
}

func TestUndefinedSyntheticVariable(t *testing.T) {
	for input, want := range map[string]string{
		`name="$literal",space=$missing`: "$missing",
		`name='it\'s $literal'`:          "",
		`name=$__user,space=[[missing]]`: "[[missing]]",
		`space=${missing:raw}`:           "${missing",
	} {
		if got := undefinedSyntheticVariable(input); got != want {
			t.Errorf("%q: got %q, want %q", input, got, want)
		}
	}
}

func TestSyntheticFilterValidation(t *testing.T) {
	for _, tc := range []struct{ input, message string }{
		{`targetUnit="x",aggregate="average"`, "a filter can't set targetUnit, aggregate"},
		{`a.b!={space="s"}`, "nested value"},
		{`a.b!=[["x","y"]]`, "nested value"},
		{`x=`, "Unexpected end"},
		{`name=$missing`, "dashboard variable $missing is not defined"},
	} {
		if _, err := planSyntheticFilter("A", tc.input, View{}, nil); err == nil || !strings.Contains(err.Error(), "Variable A:") || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: %v", tc.input, err)
		}
	}
	view := View{ExternalID: strings.Repeat("v", 4096)}
	if _, err := planSyntheticFilter("A", strings.Repeat("a=1,", 256)+"b=2", view, nil); !errors.Is(err, errSyntheticFilterSize) {
		t.Errorf("size: %v", err)
	}
}

func TestSyntheticLocalLimits(t *testing.T) {
	plan, err := planSyntheticFilter("A", `name=~"(a+)+$"`, View{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := plan.matches(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("expected cancellation, got %v", err)
	}
	for _, s := range []string{strings.Repeat("a", maxQueryPayloadBytes+1), strings.Repeat("a", 128) + "!"} {
		if _, err := plan.matches(t.Context(), map[string]any{"name": s}); err == nil {
			t.Error("expected match limit error")
		}
	}
}

func TestSyntheticRegexShortCircuit(t *testing.T) {
	plan, err := planSyntheticFilter("A", `kind=~"pump",name=~"["`, View{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, instance := range []map[string]any{{"kind": "other", "name": "x"}, {"kind": "pump", "name": nil}} {
		if matched, err := plan.matches(t.Context(), instance); matched || err != nil {
			t.Fatalf("unexpected result %v, %v", matched, err)
		}
	}
	if _, err := plan.matches(t.Context(), map[string]any{"kind": "pump", "name": "x"}); err == nil || !strings.Contains(err.Error(), "invalid regular expression") {
		t.Fatalf("expected regex error, got %v", err)
	}
}

func TestSyntheticArrayBudget(t *testing.T) {
	out := jsTextBuffer{remaining: 5}
	writeSyntheticLocalText(&out, []any{"a", []any{nil, "bc"}, "d"})
	if !out.exceeded || out.String() != "a,,bc" {
		t.Fatalf("unexpected buffer %q, exceeded=%v", out.String(), out.exceeded)
	}
}
