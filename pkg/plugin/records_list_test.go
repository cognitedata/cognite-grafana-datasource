package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestRecordsStreamWindow(t *testing.T) {
	var stream recordsStream
	stream.ExternalID = "stream"
	stream.Type = "Immutable"
	stream.Settings.Limits.MaxFilteringInterval = "P1D"
	dashboard := recordTimeWindow{0, 3 * dayMS}
	window, warnings := recordsWindow(&recordsQueryPayload{TimeFilterMode: "none"}, dashboard, stream, 0)
	if window == nil || *window != dashboard || len(warnings) != 2 || !strings.Contains(warnings[1], "spans 3 days") {
		t.Fatalf("immutable window=%v warnings=%v", window, warnings)
	}
	rq := recordsQueryPayload{TimeFilterMode: "custom"}
	window, warnings = recordsWindow(&rq, dashboard, stream, 0)
	if window == nil || *window != (recordTimeWindow{2 * dayMS, 3 * dayMS}) || len(warnings) != 0 {
		t.Fatalf("default custom window=%v warnings=%v", window, warnings)
	}
	from, to := "{{now}} - 1h", "{{now}}"
	rq.TimeFilterFrom = &from
	rq.TimeFilterTo = &to
	window, warnings = recordsWindow(&rq, dashboard, stream, dayMS)
	if window == nil || *window != (recordTimeWindow{dayMS - hourMS, dayMS}) || len(warnings) != 0 {
		t.Fatalf("now window=%v warnings=%v", window, warnings)
	}
	from = to
	window, warnings = recordsWindow(&rq, dashboard, stream, dayMS)
	if window == nil || *window != dashboard || len(warnings) != 3 || !strings.Contains(warnings[1], "dashboard time range") {
		t.Fatalf("fallback window=%v warnings=%v", window, warnings)
	}
}

func TestRecordsListFrameTypes(t *testing.T) {
	rq := recordsQueryPayload{View: &recordsView{View: View{Space: "s", ExternalID: "v", Version: "1"}}}
	typing := json.RawMessage(`{"s":{"v/1":{"date":{"type":{"type":"date"}},"sample":{"type":{"type":"float64"}},"flag":{"type":{"type":"boolean"}},"relation":{"type":{"type":"direct"}},"parts":{"type":{"type":"text","list":true}}}}}`)
	item := json.RawMessage(`{"externalId":"one","space":"s","properties":{"s":{"v/1":{"date":"2026-12-08","sample":1.5,"flag":false,"relation":{"space":"s","externalId":"target"},"parts":["z","a"]}}}}`)
	for _, items := range [][]json.RawMessage{{item}, nil} {
		frame, err := recordsListFrame(items, typing, &rq, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range frame.Fields {
			names = append(names, f.Name)
		}
		if !reflect.DeepEqual(names, []string{"externalId", "space", "date", "sample", "flag", "relation", "parts", "lastUpdatedTime", "createdTime"}) {
			t.Fatalf("columns=%v", names)
		}
		if frame.Rows() != len(items) || frame.Fields[2].Type() != data.FieldTypeNullableString || frame.Fields[3].Type() != data.FieldTypeNullableFloat64 || frame.Fields[4].Type() != data.FieldTypeNullableBool || frame.Fields[6].Type() != data.FieldTypeJSON || frame.Fields[7].Type() != data.FieldTypeNullableTime {
			t.Fatalf("unexpected fields: %v", frame.Fields)
		}
		if len(items) > 0 && *frame.Fields[5].At(0).(*string) != "s:target" {
			t.Fatal("wrong direct relation")
		}
	}
}

func TestRecordsListQueryData(t *testing.T) {
	var streamCalls int
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer editor" {
			t.Error("missing caller authorization")
		}
		switch {
		case strings.HasSuffix(r.URL.EscapedPath(), "/streams/one%2Ftwo"):
			streamCalls++
			w.Write([]byte(`{"externalId":"one/two","type":"Mutable"}`))
		case strings.HasSuffix(r.URL.Path, "/models/instances/list"):
			w.Write([]byte(`{"items":[]}`))
		case strings.HasSuffix(r.URL.EscapedPath(), "/streams/one%2Ftwo/records/filter"):
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["lastUpdatedTime"] != nil || body["limit"] != float64(1) {
				t.Errorf("unexpected request: %v, %v", body, err)
			}
			w.Write([]byte(`{"items":[{"externalId":"one"}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	query := backend.DataQuery{RefID: "A", JSON: []byte(`{"tab":"Records","recordsQuery":{"view":{"space":"s","externalId":"v","version":"1","streamId":"one/two"},"columns":["externalId"],"limit":1,"timeFilterMode":"none"}}`)}
	for i := range 2 {
		if i == 1 {
			query.JSON = []byte(strings.Replace(string(query.JSON), `"columns":`, `"metrics":{},"buckets":false,"columns":`, 1))
		}
		resp, err := ds.QueryData(t.Context(), &backend.QueryDataRequest{Headers: map[string]string{"Authorization": "Bearer editor"}, Queries: []backend.DataQuery{query}})
		if err != nil {
			t.Fatal(err)
		}
		result := resp.Responses["A"]
		if result.Error != nil || len(result.Frames) != 1 {
			t.Fatalf("response: %+v", result)
		}
		frame := result.Frames[0]
		if frame.RefID != "A" || frame.Rows() != 1 || frame.Meta == nil || len(frame.Meta.Notices) != 1 || !strings.Contains(frame.Meta.Notices[0].Text, "maximum number") {
			t.Fatalf("unexpected frame %+v", frame)
		}
	}
	if streamCalls != 1 {
		t.Errorf("expected one cached stream lookup, got %d", streamCalls)
	}
	query.JSON = []byte(`{"tab":"Records","recordsQuery":{"mode":"unknown"}}`)
	if got := ds.query(t.Context(), query, ""); got.Status != backend.StatusNotImplemented {
		t.Errorf("unexpected mode response: %+v", got)
	}
}

func TestRecordsWindowNoticeParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/backend-parity/records-window-notices.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		From     string
		Warnings []string
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		_, warnings := recordsWindow(&recordsQueryPayload{TimeFilterMode: "custom", TimeFilterFrom: &tc.From}, recordTimeWindow{0, 10000}, recordsStream{}, 0)
		if !reflect.DeepEqual(warnings, tc.Warnings) {
			t.Errorf("%s: got %v, want %v", tc.From, warnings, tc.Warnings)
		}
	}
	var stream recordsStream
	stream.Settings.Limits.MaxFilteringInterval = "PT1.0009S"
	window, _ := recordsWindow(&recordsQueryPayload{TimeFilterMode: "custom"}, recordTimeWindow{0, 10000}, stream, 0)
	if window == nil || window.Gte != 8999 {
		t.Fatalf("fractional stream interval produced window %v", window)
	}
}

func TestRecordsFrameRepeatedVariableWidthColumn(t *testing.T) {
	rq := recordsQueryPayload{View: &recordsView{View: View{Space: "s", ExternalID: "v", Version: "1"}}, Columns: make([]string, 33)}
	for i := range rq.Columns {
		rq.Columns[i] = "p"
	}
	item := json.RawMessage(`{"properties":{"s":{"v/1":{"p":"` + strings.Repeat("x", 1<<20) + `"}}}}`)
	for _, kind := range []string{"text", "json"} {
		typing := json.RawMessage(`{"s":{"v/1":{"p":{"type":{"type":"` + kind + `"}}}}}`)
		if _, err := recordsListFrame([]json.RawMessage{item}, typing, &rq, nil); !errors.Is(err, errRecordFrameSize) {
			t.Errorf("%s: expected frame size error, got %v", kind, err)
		}
	}
}
