package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestActivityOverlay(t *testing.T) {
	from := time.Date(2026, 1, 1, 1, 0, 0, 0, time.FixedZone("UTC+1", 3600))
	q := backend.DataQuery{RefID: "B", TimeRange: backend.TimeRange{From: from, To: from.Add(time.Hour)}}
	series := &InstanceID{"plant", "pump"}
	for _, scheduled := range []bool{false, true} {
		start, end := "startTime", "endTime"
		if scheduled {
			start, end = "scheduledStartTime", "scheduledEndTime"
		}
		t.Run(start, func(t *testing.T) {
			ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/api/v1/projects/test-project/models/instances/list" || r.Header.Get("Authorization") != "Bearer user" {
					t.Error("incorrect DMS request")
				}
				var got, want any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
					return
				}
				request := fmt.Sprintf(`{"instanceType":"node","sources":[{"source":{"type":"view","space":"schema","externalId":"Maintenance","version":"v2"}}],"limit":1000,"filter":{"and":[{"range":{"property":["schema","Maintenance/v2","%s"],"lte":"2026-01-01T01:00:00.000Z"}},{"range":{"property":["schema","Maintenance/v2","%s"],"gte":"2026-01-01T00:00:00.000Z"}},{"in":{"property":["schema","Maintenance/v2","timeSeries"],"values":[{"space":"plant","externalId":"pump"}]}}]}} `, start, end)
				if err := json.Unmarshal([]byte(request), &want); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("request: %+v want %s", got, request)
				}
				fmt.Fprintf(w, `{"items":[{"externalId":"a","properties":{"schema":{"Maintenance/v2":{"%s":"2026-01-01T01:00:00+01:00","%s":"2026-01-01T00:30:00Z","name":"Inspect","description":"Inspect pump","type":"work"}}}},{"externalId":"b","properties":{"schema":{"Maintenance/v2":{"%s":"2026-01-01T01:00:00Z"}}}},{"externalId":"bad-end","properties":{"schema":{"Maintenance/v2":{"%s":"2026-01-01T01:00:00Z","%s":"invalid"}}}},{"externalId":"missing-start"}],"nextCursor":"unused"}`, start, end, start, start, end)
			})
			frame, err := ds.fetchActivityOverlay(t.Context(), "Bearer user", q, activityOverlayQuery{View{"schema", "Maintenance", "v2"}, true, scheduled}, series)
			if err != nil {
				t.Fatal(err)
			}
			mid, stop := from.Add(30*time.Minute).UTC(), q.TimeRange.To.UTC()
			want := data.NewFrame("Activities", data.NewField("time", nil, []time.Time{from.UTC(), stop, stop}), data.NewField("timeEnd", nil, []*time.Time{&mid, &stop, nil}), data.NewField("isRegion", nil, []bool{true, true, true}), data.NewField("text", nil, []string{"Inspect pump", "b", "bad-end"}), data.NewField("title", nil, []string{"Inspect", "Activity", "Activity"}), data.NewField("tags", nil, []json.RawMessage{json.RawMessage(`["work"]`), json.RawMessage("[]"), json.RawMessage("[]")}))
			want.RefID = "B"
			want.Meta = &data.FrameMeta{DataTopic: data.DataTopicAnnotations}
			if !reflect.DeepEqual(frame, want) {
				t.Errorf("frame differs: %+v", frame)
			}
		})
	}
}

func TestActivityOverlaySkipsIncompleteSelection(t *testing.T) {
	ds := newTestDatasource(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected CDF request") })
	view := View{"s", "v", "1"}
	empty := data.NewFrame("Activities", data.NewField("time", nil, []time.Time(nil)), data.NewField("timeEnd", nil, []*time.Time(nil)), data.NewField("isRegion", nil, []bool(nil)), data.NewField("text", nil, []string(nil)), data.NewField("title", nil, []string(nil)), data.NewField("tags", nil, []json.RawMessage(nil)))
	empty.RefID = "A"
	empty.Meta = &data.FrameMeta{DataTopic: data.DataTopicAnnotations}
	for _, tc := range []struct {
		cfg    activityOverlayQuery
		series *InstanceID
	}{
		{activityOverlayQuery{View: view}, &InstanceID{"s", "ts"}},
		{activityOverlayQuery{Enabled: true, View: View{Space: "s", ExternalID: "v"}}, &InstanceID{"s", "ts"}},
		{activityOverlayQuery{Enabled: true, View: view}, nil},
	} {
		frame, err := ds.fetchActivityOverlay(t.Context(), "", backend.DataQuery{RefID: "A"}, tc.cfg, tc.series)
		var want *data.Frame
		if tc.cfg.Enabled {
			want = empty
		}
		if err != nil || !reflect.DeepEqual(frame, want) {
			t.Fatalf("incomplete selection: %+v %v", frame, err)
		}
	}
}
