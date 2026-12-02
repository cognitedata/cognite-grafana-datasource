package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

type activityOverlayQuery struct {
	View
	Enabled          bool `json:"enabled"`
	UseScheduledTime bool `json:"useScheduledTime"`
}

// fetchActivityOverlay returns an annotation frame for a configured CDM time-series target.
func (d *Datasource) fetchActivityOverlay(ctx context.Context, auth string, q backend.DataQuery, cfg activityOverlayQuery, series *InstanceID) (*data.Frame, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	start, end := "startTime", "endTime"
	if cfg.UseScheduledTime {
		start, end = "scheduledStartTime", "scheduledEndTime"
	}
	viewKey := cfg.ExternalID + "/" + cfg.Version
	items, err := d.fetchActivityOverlayItems(ctx, auth, q.TimeRange, cfg.View, series, start, end)
	if err != nil {
		return nil, err
	}

	var times []time.Time
	var timeEnds []*time.Time
	var regions []bool
	var texts, titles []string
	var tags []json.RawMessage
	for _, item := range items {
		props := item.Properties[cfg.Space][viewKey]
		startMS, ok := parseUTCInstantMs(stringProp(props[start]))
		if !ok {
			continue
		}
		var endTime *time.Time
		switch raw := props[end]; {
		case raw == nil || raw == "":
			t := time.UnixMilli(q.TimeRange.To.UnixMilli()).UTC()
			endTime = &t
		default:
			if ms, valid := parseUTCInstantMs(stringProp(raw)); valid {
				t := time.UnixMilli(ms).UTC()
				endTime = &t
			}
		}
		times = append(times, time.UnixMilli(startMS).UTC())
		timeEnds = append(timeEnds, endTime)
		regions = append(regions, true)
		name, kind := stringProp(props["name"]), stringProp(props["type"])
		texts = append(texts, cmp.Or(stringProp(props["description"]), name, item.ExternalID))
		titles = append(titles, cmp.Or(name, kind, "Activity"))
		tag := json.RawMessage("[]")
		if kind != "" {
			tag, _ = json.Marshal([]string{kind})
		}
		tags = append(tags, tag)
	}
	frame := data.NewFrame("Activities", data.NewField("time", nil, times), data.NewField("timeEnd", nil, timeEnds), data.NewField("isRegion", nil, regions), data.NewField("text", nil, texts), data.NewField("title", nil, titles), data.NewField("tags", nil, tags))
	frame.RefID = q.RefID
	frame.Meta = &data.FrameMeta{DataTopic: data.DataTopicAnnotations}
	return frame, nil
}

func (d *Datasource) fetchActivityOverlayItems(ctx context.Context, auth string, bounds backend.TimeRange, view View, series *InstanceID, start, end string) ([]dmsInstance, error) {
	if view.Space == "" || view.ExternalID == "" || view.Version == "" || series == nil || series.Space == "" || series.ExternalID == "" {
		return nil, nil
	}
	viewKey := view.ExternalID + "/" + view.Version
	property := func(name string) []string { return []string{view.Space, viewKey, name} }
	const isoMillis = "2006-01-02T15:04:05.000Z"
	body := map[string]any{
		"instanceType": "node", "sources": dmsViewSources(view), "limit": 1000,
		"filter": map[string]any{"and": []any{
			map[string]any{"range": map[string]any{"property": property(start), "lte": bounds.To.UTC().Format(isoMillis)}},
			map[string]any{"range": map[string]any{"property": property(end), "gte": bounds.From.UTC().Format(isoMillis)}},
			map[string]any{"in": map[string]any{"property": property("timeSeries"), "values": []InstanceID{*series}}},
		}},
	}
	return cdf.FetchItems[dmsInstance](ctx, d.client, auth, http.MethodPost, "/models/instances/list", nil, body)
}
