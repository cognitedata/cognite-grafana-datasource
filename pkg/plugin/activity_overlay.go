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
	if !cfg.Enabled || cfg.Space == "" || cfg.ExternalID == "" || cfg.Version == "" || series == nil || series.Space == "" || series.ExternalID == "" {
		return nil, nil
	}
	start, end := "startTime", "endTime"
	if cfg.UseScheduledTime {
		start, end = "scheduledStartTime", "scheduledEndTime"
	}
	viewKey := cfg.ExternalID + "/" + cfg.Version
	property := func(name string) []string { return []string{cfg.Space, viewKey, name} }
	const isoMillis = "2006-01-02T15:04:05.000Z"
	body := map[string]any{
		"instanceType": "node", "sources": dmsViewSources(cfg.View), "limit": 1000,
		"filter": map[string]any{"and": []any{
			map[string]any{"range": map[string]any{"property": property(start), "lte": q.TimeRange.To.UTC().Format(isoMillis)}},
			map[string]any{"range": map[string]any{"property": property(end), "gte": q.TimeRange.From.UTC().Format(isoMillis)}},
			map[string]any{"in": map[string]any{"property": property("timeSeries"), "values": []InstanceID{*series}}},
		}},
	}
	items, err := cdf.FetchItems[dmsInstance](ctx, d.client, auth, http.MethodPost, "/models/instances/list", nil, body)
	if err != nil {
		return nil, err
	}

	var times, timeEnds []time.Time
	var regions []bool
	var texts, titles []string
	var tags []json.RawMessage
	for _, item := range items {
		props := item.Properties[cfg.Space][viewKey]
		startMS, ok := parseUTCInstantMs(stringProp(props[start]))
		if !ok {
			continue
		}
		endMS, ok := parseUTCInstantMs(stringProp(props[end]))
		if !ok {
			endMS = q.TimeRange.To.UnixMilli()
		}
		times = append(times, time.UnixMilli(startMS).UTC())
		timeEnds = append(timeEnds, time.UnixMilli(endMS).UTC())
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
