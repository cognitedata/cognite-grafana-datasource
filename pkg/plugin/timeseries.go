package plugin

import (
	"cmp"
	"context"
	"maps"
	"net/http"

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
	var warnings []string
	var states []StateSetEntry
	if kind == "state" {
		relation, _ := orderedToPlainMap(props["stateSet"]).(map[string]any)
		ref := InstanceID{stringProp(relation["space"]), stringProp(relation["externalId"])}
		if ref.Space != "" && ref.ExternalID != "" {
			states, err = d.getStateSet(ctx, auth, ref)
			if err != nil {
				warnings = append(warnings, "Couldn't read the state set: "+err.Error())
			}
		}
	}
	label, err := d.seriesDisplayName(ctx, auth, model, *id)
	if err != nil {
		warnings = append(warnings, "Couldn't build the labels: "+err.Error())
	}
	warnings = appendUniqueWarning(warnings, plan.Warning)
	result, err := d.client.Datapoints(ctx, auth, plan.Path, plan.Body)
	if err != nil {
		return errorResponse(err)
	}
	opts := datapointFrameOptions{
		Warnings: warnings, Label: label, Kind: kind, States: states,
		Aggregate: model.Aggregation, Granularity: plan.Body.Granularity,
		Latest: model.Latest, Limit: plan.Body.Limit,
		StartMS: q.TimeRange.From.UnixMilli(), EndMS: q.TimeRange.To.UnixMilli(),
	}
	var frames data.Frames
	for _, item := range result.Items {
		series, err := buildDatapointFrames(q.RefID, item.Datapoints, opts)
		if err != nil {
			return errorResponse(err)
		}
		frames = append(frames, series...)
	}
	if len(result.Items) > 0 {
		warnings = nil
	}
	overlay, err := d.fetchActivityOverlay(ctx, auth, q, model.Overlay, id)
	if ctx.Err() != nil {
		return errorResponse(ctx.Err())
	}
	if err != nil {
		warnings = append(warnings, "Couldn't load activity overlay: "+err.Error())
	} else if overlay != nil {
		frames = append(frames, overlay)
	}
	return backend.DataResponse{Frames: attachWarningsToFrames(q.RefID, frames, warnings)}
}

func (d *Datasource) seriesDisplayName(ctx context.Context, auth string, model *Query, id InstanceID) (string, error) {
	fallback := id.Space + ":" + id.ExternalID
	if !labelContainsVariableProps(model.Label) {
		return cmp.Or(model.Label, fallback), nil
	}
	view := View{cmp.Or(model.Series.Space, baseSeriesView.Space), cmp.Or(model.Series.ExternalID, baseSeriesView.ExternalID), cmp.Or(model.Series.Version, baseSeriesView.Version)}
	inst, err := d.fetchDMSInstance(ctx, auth, view, id)
	if err != nil {
		return fallback, err
	}
	def, err := d.fetchOrderedDMSView(ctx, auth, view)
	if err != nil {
		return fallback, err
	}
	props := map[string]any{}
	if inst != nil {
		maps.Copy(props, seriesProperties(inst, view))
		props["space"], props["externalId"] = inst.Space, inst.ExternalID
	}
	if labelReferencesProp(model.Label, "unit") {
		unit, err := resolveEffectiveUnit(ctx, d, auth, props["unit"], model.Series.TargetUnit)
		if err != nil {
			return fallback, err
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
