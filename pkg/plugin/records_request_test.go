package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRecordsListRequestParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/records-list-requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Query    recordsQueryPayload
		Range    *[2]int64
		Body     map[string]any
		Unmapped []string
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var window *recordTimeWindow
			if tc.Range != nil {
				window = &recordTimeWindow{tc.Range[0], tc.Range[1]}
			}
			body, warnings, err := buildRecordsFilterRequest(tc.Query, window)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err = json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.Body) {
				t.Errorf("unexpected request %s", encoded)
			}
			if len(tc.Unmapped) > 0 {
				if len(warnings) != 1 || warnings[0] != `Sorting by lost was skipped: the property is no longer mapped by this view. Re-select it under "Sort by".` {
					t.Fatalf("warnings: %v", warnings)
				}
			} else if len(warnings) != 0 {
				t.Fatalf("unexpected warnings: %v", warnings)
			}
		})
	}
}

func TestRecordsRequestLimits(t *testing.T) {
	q := recordsQueryPayload{}
	if _, _, err := buildRecordsFilterRequest(q, nil); err == nil {
		t.Fatal("expected missing view error")
	}
	q.View = &recordsView{}
	q.Filters = []recordFilterRow{{Property: "asset", Operator: "equals", PropertyType: "direct", Value: `{"space":"s","externalId":" "}`}}
	if _, _, err := buildRecordsFilterRequest(q, nil); err == nil {
		t.Fatal("expected invalid reference error")
	}
	for _, limit := range []int{0, 1001} {
		if got := clampRecordsLimit(float64(limit)); got != 1000 {
			t.Fatalf("limit %d became %d", limit, got)
		}
	}
	rows := make([]recordSortRow, 6)
	for i := range rows {
		rows[i].Property = "space"
	}
	sort, unmapped := buildRecordsSort(append(rows, recordSortRow{Property: "stale"}))
	if len(sort) != 5 || !reflect.DeepEqual(unmapped, []string{"stale"}) {
		t.Fatalf("sort=%v unmapped=%v", sort, unmapped)
	}
}

func TestExpandedRecordsRequestLimit(t *testing.T) {
	q := recordsQueryPayload{View: &recordsView{View: View{ExternalID: strings.Repeat("v", 4096)}}}
	for i := 0; i < 150; i++ {
		q.Filters = append(q.Filters, recordFilterRow{Property: "p", Operator: "exists"})
		q.TargetUnits = append(q.TargetUnits, recordTargetUnit{Property: "p", UnitExternalID: "u"})
	}
	if _, _, err := buildRecordsFilterRequest(q, nil); !errors.Is(err, errRecordsRequestSize) {
		t.Fatalf("expected expanded request size error, got %v", err)
	}
	q.TargetUnits = nil
	if _, _, err := buildRecordsFilterRequest(q, nil); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	q.View.ExternalID = strings.Repeat("<", 4096)
	if _, _, err := buildRecordsFilterRequest(q, nil); !errors.Is(err, errRecordsRequestSize) {
		t.Fatalf("expected escaped size error, got %v", err)
	}
}
