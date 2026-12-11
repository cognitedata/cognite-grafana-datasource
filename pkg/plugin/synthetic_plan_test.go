package plugin

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSyntheticPlanFromQuery(t *testing.T) {
	d := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models/views/byids"):
			fmt.Fprint(w, `{"items":[{}]}`)
		case strings.HasSuffix(r.URL.Path, "/models/instances/list"):
			fmt.Fprint(w, `{"items":[{"space":"p","externalId":"a1"},{"space":"p","externalId":"a2"}]}`)
		default:
			t.Error(r.URL)
		}
	})
	q := normalizeCdmSyntheticQuery([]byte(`{"version":2,"expression":"A - avg(A) + sum(B)","variables":[
 {"name":"A","mode":"filter","filter":"name^='Pump'"},
 {"name":"B","instance":{"space":"p","externalId":"b"},"targetUnitSystem":"SI"}]}`))
	p, err := d.planSyntheticQuery(t.Context(), "Bearer test", q, "raw", "")
	if err != nil {
		t.Fatal(err)
	}
	a1 := "ts{space='p', externalId='a1'}"
	a2 := "ts{space='p', externalId='a2'}"
	tail := " - avg(" + a1 + ", " + a2 + ") + (ts{space='p', externalId='b', targetUnitSystem='SI'})"
	if !reflect.DeepEqual(p.Expressions, []string{a1 + tail, a2 + tail}) || p.ReferencesPerItem != 4 || p.Counts["A"] != 2 || p.Counts["B"] != 1 {
		t.Fatal(p)
	}
	for i, scope := range p.Scopes {
		if scope["A"].(map[string]any)["externalId"] != fmt.Sprintf("a%d", i+1) || len(scope["B"].([]map[string]any)) != 1 {
			t.Fatal(scope)
		}
	}
}

func syntheticTestVariable(n int) resolvedSyntheticVariable {
	v := resolvedSyntheticVariable{}
	for i := range n {
		v.Instances = append(v.Instances, map[string]any{"space": "s", "externalId": fmt.Sprintf("e%d", i)})
	}
	return v
}

func expandTestExpression(t *testing.T, input string, a, b int) (*syntheticPlan, error) {
	t.Helper()
	expr, err := parseSyntheticExpression(input)
	if err != nil {
		t.Fatal(err)
	}
	return syntheticUsageOf(expr).expand(t.Context(), expr, map[string]resolvedSyntheticVariable{"A": syntheticTestVariable(a), "B": syntheticTestVariable(b)}, "raw", "")
}

func TestSyntheticPlanExpansion(t *testing.T) {
	const x = "ts{space='s', externalId='e0'}"
	const y = "ts{space='s', externalId='e1'}"
	for _, tc := range []struct{ expr, want string }{
		{"sum(A)", "(" + x + " + " + y + ")"},
		{"sum(B, A * 2)", "(" + x + " + " + x + " * 2)"},
		{"sum(B * 2)", "(" + x + " * 2)"},
		{"avg(B)", x},
		{"min(A)", "min(" + x + ", " + y + ")"},
		{"max(A, 2)", "max(" + x + ", 2)"},
		{"sum(avg(A), sum(B, 2))", "(avg(" + x + ", " + y + ") + (" + x + " + 2))"},
	} {
		p, err := expandTestExpression(t, tc.expr, 2, 1)
		if err != nil || p.Expressions[0] != tc.want {
			t.Errorf("%s: %v, %v", tc.expr, p, err)
		}
	}
}

func TestSyntheticPlanLimits(t *testing.T) {
	for _, tc := range []struct{ expr, message string }{
		{"A+B", "Variables A and B each match several time series (100 and 2)"},
		{"avg(A*2)", "needs a variable on its own"},
		{"sum(A*2)", "needs a variable on its own"},
		{"avg(A)+A", "101 time series"},
	} {
		_, err := expandTestExpression(t, tc.expr, 100, 2)
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: %v", tc.expr, err)
		}
	}
	for _, tc := range []struct {
		expr                     string
		a, b, items, first, last int
	}{
		{"A", 21, 1, 3, 10, 1},
		{"A+avg(B)", 11, 19, 3, 5, 1},
		{"avg(A)", 100, 1, 1, 1, 1},
		{"A-avg(A)", 99, 1, 99, 1, 1},
	} {
		p, err := expandTestExpression(t, tc.expr, tc.a, tc.b)
		if err != nil {
			t.Fatal(err)
		}
		chunks := p.chunks()
		if len(chunks) != tc.items || len(chunks[0]) != tc.first || len(chunks[len(chunks)-1]) != tc.last {
			t.Errorf("%s: %d chunks", tc.expr, len(chunks))
		}
	}
}

func TestSyntheticPlanRejectsExcessReferencesBeforeLookup(t *testing.T) {
	d := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected CDF request: %s", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	q := defaultSyntheticQuery()
	q.Variables[0] = syntheticVariable{Name: "A", Mode: "filter", Filter: `name="Pump"`}
	for _, last := range []string{"A", "avg(A)"} {
		q.Expression = strings.Repeat("A+", 100) + last
		_, err := d.planSyntheticQuery(t.Context(), "", q, "raw", "")
		if err == nil || !strings.Contains(err.Error(), "at least 101") {
			t.Fatalf("expected reference limit, got %v", err)
		}
	}
}

func TestSyntheticPlanSavedAggregate(t *testing.T) {
	d := &Datasource{}
	for _, field := range []string{"", `"aggregate":null,`, `"aggregate":"none",`, `"aggregate":42,`, `"aggregate":"",`} {
		q := normalizeCdmSyntheticQuery([]byte(`{"version":2,"expression":"A","variables":[{` + field + `"name":"A","instance":{"space":"s","externalId":"a"}}]}`))
		p, err := d.planSyntheticQuery(t.Context(), "", q, "aggregate", "1h")
		if field == `"aggregate":"",` {
			if err == nil || !strings.Contains(err.Error(), `"" aggregate`) {
				t.Fatalf("expected empty aggregate error, got %v", err)
			}
			if _, err := d.planSyntheticQuery(t.Context(), "", q, "raw", ""); err != nil {
				t.Fatal(err)
			}
		} else if err != nil || !strings.Contains(p.Expressions[0], "aggregate='average'") {
			t.Fatalf("%s: %v, %v", field, p, err)
		}
	}
}

func TestSyntheticPlanAggregate(t *testing.T) {
	d := &Datasource{}
	q := defaultSyntheticQuery()
	q.Expression = "A"
	q.Variables[0].Instance = &syntheticVariableInstance{Space: "s", ExternalID: "it's \"ts{\" & <x>"}
	q.Variables[0].TargetUnit = "bar"
	p, err := d.planSyntheticQuery(t.Context(), "", q, "aggregate", "180m")
	if err != nil || p.ReferencesPerItem != 1 || p.Expressions[0] != `ts{space='s', externalId="it's \"ts{\" & <x>", aggregate='average', granularity='3h', targetUnit='bar'}` {
		t.Fatal(p, err)
	}
	q.Variables[0].Aggregate = new("count")
	if _, err := d.planSyntheticQuery(t.Context(), "", q, "aggregate", "1h"); err == nil || !strings.Contains(err.Error(), "count") {
		t.Fatal(err)
	}
	for input, message := range map[string]string{" ": "empty", "1+2": "no variables", "A+$missing": "not defined"} {
		q.Expression = input
		if _, err := d.planSyntheticQuery(t.Context(), "", q, "raw", ""); err == nil || !strings.Contains(err.Error(), message) {
			t.Error(input, err)
		}
	}
	q.Expression = strings.Repeat("A+", 99) + "A"
	q.Variables[0].TargetUnit = strings.Repeat("x", maxSyntheticPlanBytes/100)
	if _, err := d.planSyntheticQuery(t.Context(), "", q, "raw", ""); !errors.Is(err, errSyntheticPlanSize) {
		t.Fatal(err)
	}
}

func TestSyntheticGranularity(t *testing.T) {
	for input, want := range map[string]string{"120s": "120s", "180s": "3m", " 180 m ": "3h", "100000d": "100000d", "2400000h": "100000d"} {
		if got, err := toSyntheticGranularity(input); err != nil || got != want {
			t.Error(input, got, err)
		}
	}
	for _, input := range []string{"", "121s", "1w", "0s", "1.5h", "100001d", "18446744073709551616h"} {
		if _, err := toSyntheticGranularity(input); err == nil {
			t.Error(input)
		}
	}
}
