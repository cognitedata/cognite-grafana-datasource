package plugin

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"strconv"
	"sync"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

var baseSeriesView = View{"cdf_cdm", "CogniteTimeSeries", "v1"}

func seriesProperties(inst *dmsInstance, view View) instanceProperties {
	if inst == nil {
		return nil
	}
	return inst.Properties[view.Space][view.ExternalID+"/"+view.Version]
}

func (d *Datasource) querySeries(ctx context.Context, auth string, q backend.DataQuery, model *Query) backend.DataResponse {
	id := model.Series.InstanceID
	if id == nil {
		return backend.DataResponse{}
	}
	if id.Space == "" || id.ExternalID == "" {
		return backend.ErrDataResponse(http.StatusBadRequest, "Time series instance space and external ID are required")
	}
	inst, err := d.fetchDMSInstance(ctx, auth, baseSeriesView, *id)
	if err != nil {
		return errorResponse(err)
	}
	props := seriesProperties(inst, baseSeriesView)
	kind := stringProp(props["type"])
	if kind != "string" && kind != "state" {
		kind = "numeric"
	}
	plan, err := planSeriesDatapoints(q, model.seriesTarget, kind)
	if err != nil {
		return backend.ErrDataResponse(http.StatusBadRequest, err.Error())
	}
	// Optional lookups may fail independently. Cancel them on primary failure and
	// join them before reading their results so warning order stays deterministic.
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	var states []StateSetEntry
	var stateErr, labelErr, overlayErr error
	var overlay *data.Frame
	label := cmp.Or(model.Label, id.Space+":"+id.ExternalID)
	if kind == "state" {
		relation, _ := orderedToPlainMap(props["stateSet"]).(map[string]any)
		ref := InstanceID{stringProp(relation["space"]), stringProp(relation["externalId"])}
		if ref.Space != "" && ref.ExternalID != "" {
			workers.Go(func() { states, stateErr = d.getStateSet(workCtx, auth, ref) })
		}
	}
	if labelContainsVariableProps(model.Label) {
		workers.Go(func() { label, labelErr = d.seriesDisplayName(workCtx, auth, model, *id) })
	}
	if model.Overlay.Enabled {
		workers.Go(func() { overlay, overlayErr = d.fetchActivityOverlay(workCtx, auth, q, model.Overlay, id) })
	}
	result, err := d.client.Datapoints(workCtx, auth, plan.Path, plan.Body)
	if err != nil {
		cancel()
	}
	workers.Wait()
	if ctx.Err() != nil {
		return errorResponse(ctx.Err())
	}
	if err != nil {
		return errorResponse(err)
	}
	var warnings []string
	if stateErr != nil {
		warnings = append(warnings, "Couldn't read the state set: "+stateErr.Error())
	}
	if labelErr != nil {
		warnings = append(warnings, "Couldn't build the labels: "+labelErr.Error())
	}
	warnings = appendUniqueWarning(warnings, plan.Warning)
	frames, err := seriesResultFrames(q, model.seriesTarget, plan, result, label, kind, states, warnings)
	if err != nil {
		return errorResponse(err)
	}
	if len(result.Items) > 0 {
		warnings = nil
	}
	if overlayErr != nil {
		warnings = append(warnings, "Couldn't load activity overlay: "+overlayErr.Error())
	} else if overlay != nil {
		frames = append(frames, overlay)
	}
	return backend.DataResponse{Frames: attachWarningsToFrames(q.RefID, frames, warnings)}
}

func (d *Datasource) seriesDisplayName(ctx context.Context, auth string, model *Query, id InstanceID) (string, error) {
	view := View{cmp.Or(model.Series.Space, baseSeriesView.Space), cmp.Or(model.Series.ExternalID, baseSeriesView.ExternalID), cmp.Or(model.Series.Version, baseSeriesView.Version)}
	var metadata sync.WaitGroup
	var inst *dmsInstance
	var instErr error
	metadata.Go(func() { inst, instErr = d.fetchDMSInstance(ctx, auth, view, id) })
	def, err := d.fetchOrderedDMSView(ctx, auth, view)
	metadata.Wait()
	if instErr != nil {
		return "", instErr
	}
	if err != nil {
		return "", err
	}
	props := map[string]any{}
	if inst != nil {
		maps.Copy(props, seriesProperties(inst, view))
		props["space"], props["externalId"] = inst.Space, inst.ExternalID
	}
	if labelReferencesProp(model.Label, "unit") {
		unit, err := resolveEffectiveUnit(ctx, d, auth, props["unit"], model.Series.TargetUnit)
		if err != nil {
			return "", err
		}
		if unit != nil {
			props["unit"] = unit
		}
	}
	var names []string
	if def != nil {
		names = def.PropertyNames
	}
	return interpolateCogniteTimeSeriesInstanceLabel(model.Label, props, names), nil
}

func seriesResultFrames(q backend.DataQuery, target seriesTarget, plan *seriesDatapointPlan, result cdf.DatapointsResponse, label, kind string, states []StateSetEntry, warnings []string) (data.Frames, error) {
	opts := datapointFrameOptions{
		Warnings: warnings, Label: label, Kind: kind, States: states,
		Aggregate: target.Aggregation, Granularity: plan.Body.Granularity,
		Latest: target.Latest, Limit: plan.Body.Limit,
		StartMS: q.TimeRange.From.UnixMilli(), EndMS: q.TimeRange.To.UnixMilli(),
	}
	var frames data.Frames
	for _, item := range result.Items {
		if label == "" {
			opts.Label = item.ExternalID
			if opts.Label == "" {
				opts.Label = strconv.FormatInt(item.ID, 10)
			}
			if len(plan.Body.Aggregates) > 0 {
				opts.Label = plan.Body.Aggregates[0] + " " + opts.Label
			}
		}
		series, err := buildDatapointFrames(q.RefID, item.Datapoints, opts)
		if err != nil {
			return nil, err
		}
		frames = append(frames, series...)
	}
	return frames, nil
}
