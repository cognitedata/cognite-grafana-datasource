package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

type recordsStream struct {
	ExternalID string `json:"externalId"`
	Type       string `json:"type"`
	Settings   struct {
		Limits struct {
			MaxFilteringInterval string `json:"maxFilteringInterval"`
		} `json:"limits"`
	} `json:"settings"`
}

func recordsWindow(rq *recordsQueryPayload, dashboard recordTimeWindow, stream recordsStream, now int64) (*recordTimeWindow, []string) {
	mode := rq.TimeFilterMode
	var warnings []string
	if mode == "none" {
		if stream.Type != "Immutable" {
			return nil, nil
		}
		warnings = append(warnings, "This stream is immutable, so the CDF requires a time range. The dashboard time range was applied to lastUpdatedTime.")
	}
	limit, _ := parseDurationMs(stream.Settings.Limits.MaxFilteringInterval)
	window := dashboard
	if mode == "custom" {
		ctx := TimeExpressionContext{StartTime: &dashboard.Gte, EndTime: &dashboard.Lte, Now: &now}
		from, to := "{{startTime}}", "{{endTime}}"
		if limit > 0 {
			ctx.MaxFilteringIntervalMs = &limit
			from = "{{endTime}} - {{maxFilteringInterval}}"
		}
		if rq.TimeFilterFrom != nil {
			from = *rq.TimeFilterFrom
		}
		if rq.TimeFilterTo != nil {
			to = *rq.TimeFilterTo
		}
		a, b := evaluateTimeExpression(from, ctx), evaluateTimeExpression(to, ctx)
		if !a.OK {
			warnings = append(warnings, "Time filter \"from\" is invalid: "+a.Error+".")
		}
		if !b.OK {
			warnings = append(warnings, "Time filter \"to\" is invalid: "+b.Error+".")
		}
		if a.OK && b.OK && a.MS >= b.MS {
			warnings = append(warnings, "Time filter \"from\" must be earlier than \"to\".")
		}
		if len(warnings) > 0 {
			warnings = append(warnings, "The custom time window could not be resolved, so the dashboard time range was used instead.")
			mode = "dashboard"
		} else {
			window = recordTimeWindow{a.MS, b.MS}
		}
	}
	span := float64(window.Lte) - float64(window.Gte)
	if limit > 0 && span > limit {
		label, action := "dashboard time range", "Shorten the time range."
		if mode == "custom" {
			label, action = "custom time window", "Narrow the window bounds."
		}
		warnings = append(warnings, fmt.Sprintf("The %s spans %.0f days, but stream \"%s\" accepts at most %.0f days per request. %s", label, math.Round(span/float64(dayMS)), stream.ExternalID, math.Round(limit/float64(dayMS)), action))
	}
	return &window, warnings
}

func (d *Datasource) queryRecords(ctx context.Context, auth string, q backend.DataQuery, rq *recordsAggregateQuery) backend.DataResponse {
	if rq == nil || rq.View == nil || rq.View.StreamID == "" {
		return backend.DataResponse{}
	}
	path := "/streams/" + url.PathEscape(rq.View.StreamID)
	stream, err := cdf.GetOrLoadJSON(ctx, d.cache, d.client.CacheKey(auth, "records_stream", rq.View.StreamID), metadataTTL, func(ctx context.Context) (recordsStream, error) {
		var s recordsStream
		err := d.client.Do(ctx, auth, http.MethodGet, path, nil, nil, &s)
		return s, err
	})
	var warnings []string
	if err != nil {
		warnings = append(warnings, "Couldn't read the stream's limits, so the time window isn't checked against them: "+errorResponse(err).Error.Error())
	}
	dashboard := recordTimeWindow{q.TimeRange.From.UnixMilli(), q.TimeRange.To.UnixMilli()}
	window, notes := recordsWindow(&rq.recordsQueryPayload, dashboard, stream, time.Now().UnixMilli())
	warnings = append(warnings, notes...)
	units, err := d.getCogniteUnitIndex(ctx, auth)
	if err != nil {
		warnings = append(warnings, "Couldn't load the unit catalog, so units show their IDs: "+errorResponse(err).Error.Error())
	}
	finish := func(resp backend.DataResponse) backend.DataResponse {
		resp.Frames = attachWarningsToFrames(q.RefID, resp.Frames, warnings)
		return resp
	}
	requestError := func(err error) backend.DataResponse {
		status := http.StatusBadRequest
		if errors.Is(err, errRecordsRequestSize) {
			status = http.StatusRequestEntityTooLarge
		}
		return finish(backend.ErrDataResponse(backend.Status(status), err.Error()))
	}
	if rq.Mode == "aggregate" {
		plan, err := planRecordsAggregate(*rq, window, dashboard, q.MaxDataPoints)
		if err != nil {
			return requestError(err)
		}
		warnings = append(warnings, plan.Warnings...)
		var raw json.RawMessage
		if err := d.client.Do(ctx, auth, http.MethodPost, path+"/records/aggregate", nil, plan.Body, &raw); err != nil {
			return finish(errorResponse(err))
		}
		value, err := decodeOrderedJSON(raw)
		if err != nil {
			return finish(errorResponse(err))
		}
		frames, err := recordsAggregateFrames(recordObject(value), *rq, plan, units, q.RefID)
		if errors.Is(err, errRecordFrameSize) {
			return finish(backend.ErrDataResponse(http.StatusRequestEntityTooLarge, err.Error()))
		}
		if err != nil {
			return finish(errorResponse(err))
		}
		return finish(backend.DataResponse{Frames: frames})
	}
	body, notes, err := buildRecordsFilterRequest(rq.recordsQueryPayload, window)
	if err != nil {
		return requestError(err)
	}
	warnings = append(warnings, notes...)
	var res struct {
		Items  []json.RawMessage
		Typing json.RawMessage
	}
	if err := d.client.Do(ctx, auth, http.MethodPost, path+"/records/filter", nil, body, &res); err != nil {
		return finish(errorResponse(err))
	}
	frame, err := recordsListFrame(res.Items, res.Typing, &rq.recordsQueryPayload, units)
	if err != nil {
		if errors.Is(err, errRecordFrameSize) {
			return finish(backend.ErrDataResponse(http.StatusRequestEntityTooLarge, err.Error()))
		}
		return finish(errorResponse(err))
	}
	if len(res.Items) >= clampRecordsLimit(rq.Limit) {
		warnings = append(warnings, "This request returned the maximum number of items, so this panel shows only part of the matching records.\nNarrow the time range, add filters, or switch to Aggregate if you only need counts.")
	}
	return finish(backend.DataResponse{Frames: data.Frames{frame}})
}
