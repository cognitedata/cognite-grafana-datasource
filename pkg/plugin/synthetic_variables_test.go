package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeSyntheticVariables(t *testing.T) {
	for _, raw := range []string{"null", `{"version":1}`, `{"version":"2"}`} {
		if got := normalizeCdmSyntheticQuery([]byte(raw)); !reflect.DeepEqual(got, defaultSyntheticQuery()) {
			t.Fatalf("default for %s: %+v", raw, got)
		}
	}
	q := normalizeCdmSyntheticQuery([]byte(`{"version":2,"view":{"space":"custom"},"expression":"A","variables":[
{"name":"\ufeff A ","mode":"unknown","aggregate":"none","instance":{"space":"s","externalId":"id","name":"Pump"},"targetUnit":"bar","targetUnitSystem":"SI"},
{"name":"B","mode":"filter","filter":"x=1","instance":{"space":"s"},"targetUnitSystem":"SI"}]}`))
	if q.View != (View{"custom", "CogniteTimeSeries", "v1"}) || q.Expression != "A" || len(q.Variables) != 2 {
		t.Fatal(q)
	}
	want := []syntheticVariable{
		{Name: "A", Mode: "instance", Instance: &syntheticVariableInstance{"s", "id", "Pump"}, TargetUnit: "bar"},
		{Name: "B", Mode: "filter", Filter: "x=1", TargetUnitSystem: "SI"},
	}
	if !reflect.DeepEqual(q.Variables, want) {
		t.Fatalf("%+v", q.Variables)
	}
	// An unreferenced filter must not trigger a view lookup.
	got, warnings, err := (&Datasource{}).resolveSyntheticVariables(t.Context(), "", q.Variables, []string{"A"}, q.View)
	if err != nil || len(warnings) != 0 || !reflect.DeepEqual(got["A"].Instances, []map[string]any{{"space": "s", "externalId": "id", "name": "Pump"}}) {
		t.Fatal(got, warnings, err)
	}
}

func TestSyntheticVariableValidation(t *testing.T) {
	for _, tc := range []struct {
		rows    []syntheticVariable
		message string
	}{
		{nil, `Unknown variable "A"`},
		{[]syntheticVariable{{Name: "A"}, {Name: " A "}}, "Names must be unique"},
		{[]syntheticVariable{{Name: "A", Mode: "instance"}}, "has no time series"},
		{[]syntheticVariable{{Name: "A", Mode: "filter", Filter: " "}}, "filter is empty"},
	} {
		_, _, err := (&Datasource{}).resolveSyntheticVariables(t.Context(), "", tc.rows, []string{"A", "B"}, defaultSyntheticView())
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Fatalf("want %s, got %v", tc.message, err)
		}
	}
}

func TestSyntheticFilterLookupBudget(t *testing.T) {
	var requests atomic.Int32
	d := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "/models/views/byids") {
			fmt.Fprint(w, `{"items":[{}]}`)
			return
		}
		fmt.Fprint(w, `{"items":[{"space":"s","externalId":"pump"}]}`)
	})
	rows := []syntheticVariable{{Name: "Picked", Mode: "instance", Instance: &syntheticVariableInstance{Space: "s", ExternalID: "id"}}}
	names := []string{"Picked"}
	for i := 0; i <= maxSyntheticFilterLookups; i++ {
		name := fmt.Sprintf("V%d", i)
		rows = append(rows, syntheticVariable{Name: name, Mode: "filter", Filter: fmt.Sprintf(`name="Pump%d"`, i)})
		names = append(names, name)
	}
	_, _, err := d.resolveSyntheticVariables(t.Context(), "Bearer test", rows, names, defaultSyntheticView())
	if err == nil || !strings.Contains(err.Error(), "at most 100 filter lookups") || requests.Load() != 0 {
		t.Fatalf("expected rejection before CDF access, got %v and %d requests", err, requests.Load())
	}

	// Neither the picked instance nor the unused filter consumes a lookup.
	names = names[:len(names)-1]
	got, _, err := d.resolveSyntheticVariables(t.Context(), "Bearer test", rows, names, defaultSyntheticView())
	if err != nil || len(got) != len(names) || requests.Load() != maxSyntheticFilterLookups+1 {
		t.Fatalf("at limit: %v, %d resolved, %d requests including view", err, len(got), requests.Load())
	}
}

func TestSyntheticVariablePagination(t *testing.T) {
	view := View{"custom", "Sensor", "v2"}
	d := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models/views/byids"):
			fmt.Fprint(w, `{"items":[{"properties":{"pressure":{"type":{"type":"float64"}}}}]}`)
		case strings.HasSuffix(r.URL.Path, "/models/instances/list"):
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			limit := 101.0
			if body["cursor"] != nil {
				limit--
			} // One candidate was returned on the first page.
			if body["instanceType"] != "node" || body["limit"] != limit {
				t.Errorf("unexpected body: %v", body)
			}
			if body["cursor"] == nil {
				fmt.Fprint(w, `{"items":[{"space":"s","externalId":"skip"}],"nextCursor":"page2"}`)
				return
			}
			if body["cursor"] != "page2" {
				t.Error(body)
			}
			fmt.Fprint(w, `{"items":[{"space":"s","externalId":"keep","properties":{"custom":{"Sensor/v2":{"externalId":"shadow","unit":{"externalId":"pressure:bar"},"name":"PT"}}}}]}`)
		default:
			t.Error(r.URL)
		}
	})
	rows := []syntheticVariable{{Name: "A", Mode: "filter", Filter: `pressure="42", unit.externalId=~".*bar"`}}
	got, warnings, err := d.resolveSyntheticVariables(t.Context(), "Bearer test", rows, []string{"A"}, view)
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}
	a := got["A"]
	if len(a.Instances) != 1 || a.Instances[0]["externalId"] != "keep" || a.Instances[0]["name"] != "PT" {
		t.Fatal(a)
	}
	b, _ := json.Marshal(a.Filter)
	if !strings.Contains(string(b), `"value":42`) || strings.Contains(string(b), "unit") {
		t.Fatal(string(b))
	}
}

func TestSyntheticVariableLimits(t *testing.T) {
	for _, tc := range []struct {
		count           int
		filter, message string
		warn            bool
	}{
		{0, `name="Pump"`, "matches no time series", false},
		{100, `externalId=~"e.*"`, "", false},
		{101, `name="Pump"`, "", true},
		{101, `externalId=~"never"`, "could miss some", false},
	} {
		t.Run(fmt.Sprint(tc.count, tc.filter), func(t *testing.T) {
			d := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/models/views/byids") {
					fmt.Fprint(w, `{"items":[{}]}`)
					return
				}
				items := make([]InstanceID, tc.count)
				for i := range items {
					items[i] = InstanceID{"s", fmt.Sprintf("e%d", i)}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"items": items}); err != nil {
					t.Error(err)
				}
			})
			rows := []syntheticVariable{{Name: "A", Mode: "filter", Filter: tc.filter}}
			got, warnings, err := d.resolveSyntheticVariables(t.Context(), "Bearer test", rows, []string{"A"}, defaultSyntheticView())
			if tc.message != "" {
				if err == nil || !strings.Contains(err.Error(), tc.message) {
					t.Fatalf("expected %s, got %v", tc.message, err)
				}
				return
			}
			if err != nil || len(got["A"].Instances) != 100 || (len(warnings) > 0) != tc.warn {
				t.Fatal(err, warnings, len(got["A"].Instances))
			}
		})
	}
}
