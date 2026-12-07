package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func (d *Datasource) queryGraphQLSeries(ctx context.Context, auth string, q backend.DataQuery, target *Query, root gqlSelectedField, envelope string, rows []any, table *data.Frame) backend.DataResponse {
	model := target.Model
	if envelope == "edges" {
		nodes := make([]any, 0, len(rows))
		for _, raw := range rows {
			if edge, ok := raw.(*orderedObj); ok {
				nodes = append(nodes, edge.Values["node"])
			}
		}
		rows = nodes
	}
	var projection gqlSeriesProjection
	for _, key := range model.SchemaKeys {
		if key == "_root" {
			projection.rowIsSeries = true
		} else {
			projection.fieldKeys = append(projection.fieldKeys, key)
		}
	}
	// Saved queries can predate editor introspection. Only a schema can
	// disambiguate a literal _root field from the editor's root marker.
	if len(model.SchemaKeys) == 0 || projection.rowIsSeries {
		if schema, err := d.fetchModelSchema(ctx, auth, model.View); err == nil {
			projection = schema.projectSeries(root)
		} else if projection.rowIsSeries {
			for _, raw := range rows {
				if row, ok := raw.(*orderedObj); ok {
					if _, ambiguous := row.Values["_root"]; ambiguous {
						return errorResponse(err)
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		return errorResponse(ctx.Err())
	}
	refs, err := extractModelSeries(rows, projection, model.TSKeys, model.Label)
	if err != nil {
		return backend.ErrDataResponse(http.StatusRequestEntityTooLarge, err.Error())
	}
	selected := cmp.Or(model.QueryType, "numeric")
	if err := d.resolveModelKinds(ctx, auth, refs, selected); err != nil {
		return errorResponse(err)
	}
	var kept, skipped []modelSeriesRef
	for _, ref := range refs {
		if ref.Kind == selected {
			kept = append(kept, ref)
		} else {
			skipped = append(skipped, ref)
		}
	}
	frames := data.Frames{table}
	var warnings []string
	if len(skipped) > 0 {
		warnings = append(warnings, modelSkippedWarning(skipped, selected))
	}
	if len(kept) == 0 {
		return backend.DataResponse{Frames: attachWarningsToFrames(q.RefID, frames, warnings)}
	}
	plan, err := planDatapoints(q, target.seriesTarget, selected)
	if err != nil {
		response := backend.ErrDataResponse(http.StatusBadRequest, err.Error())
		response.Frames = attachWarningsToFrames(q.RefID, frames, warnings)
		return response
	}
	type child struct {
		frames data.Frames
		err    error
	}
	children, err := cdf.BatchDo(ctx, kept, 1, 5, func(ctx context.Context, batch []modelSeriesRef) ([]child, error) {
		ref := batch[0]
		frames, err := d.fetchModelSeriesFrames(ctx, auth, q, target.seriesTarget, ref, plan.forSeries(ref.Instance, ref.ExternalID))
		return []child{{frames, err}}, ctx.Err()
	})
	if err != nil {
		return errorResponse(err)
	}
	var response backend.DataResponse
	for i, result := range children {
		if result.err != nil {
			failure := errorResponse(result.err)
			if response.Error == nil {
				response = failure
			}
			ref := kept[i]
			identity := ref.ExternalID
			if ref.Instance != nil {
				identity = ref.Instance.Space + ":" + ref.Instance.ExternalID
			}
			warnings = appendUniqueWarning(warnings, fmt.Sprintf("Couldn't load %s: %s", cmp.Or(ref.Label, identity), failure.Error))
			continue
		}
		frames = append(frames, result.frames...)
	}
	response.Frames = attachWarningsToFrames(q.RefID, frames, warnings)
	return response
}

func (d *Datasource) fetchModelSeriesFrames(ctx context.Context, auth string, q backend.DataQuery, target seriesTarget, ref modelSeriesRef, plan *seriesDatapointPlan) (data.Frames, error) {
	var err error
	var warnings []string
	var states []StateSetEntry
	if ref.Kind == "state" && ref.StateSet != nil {
		states, err = d.getStateSet(ctx, auth, *ref.StateSet)
		if err != nil {
			warnings = append(warnings, "Couldn't read the state set: "+errorResponse(err).Error.Error())
		}
	}
	result, err := d.client.Datapoints(ctx, auth, plan.Path, plan.Body)
	if err != nil {
		return nil, err
	}
	warnings = appendUniqueWarning(warnings, plan.Warning)
	if len(result.Items) == 0 {
		return attachWarningsToFrames(q.RefID, nil, warnings), nil
	}
	return seriesResultFrames(q, target, plan, result, ref.Label, ref.Kind, states, warnings)
}

func needsModelMetadata(ref modelSeriesRef, selected string) bool {
	return ref.Instance != nil && selected != "numeric" && (ref.Kind == "" || (selected == "state" && ref.Kind == "state" && !ref.StateSetSelected))
}

func (d *Datasource) resolveModelKinds(ctx context.Context, auth string, refs []modelSeriesRef, selected string) error {
	var ids []InstanceID
	seen := map[InstanceID]bool{}
	for _, ref := range refs {
		if needsModelMetadata(ref, selected) && !seen[*ref.Instance] {
			ids = append(ids, *ref.Instance)
			seen[*ref.Instance] = true
		}
	}
	slices.SortFunc(ids, func(a, b InstanceID) int {
		return cmp.Or(strings.Compare(a.Space, b.Space), strings.Compare(a.ExternalID, b.ExternalID))
	})
	instances, err := cdf.BatchDo(ctx, ids, 1000, 4, func(ctx context.Context, batch []InstanceID) ([]dmsInstance, error) {
		raw, err := json.Marshal(batch)
		if err != nil {
			return nil, err
		}
		key := d.client.CacheKey(auth, "graphql_series_metadata", string(raw))
		return cdf.GetOrLoadJSON(ctx, d.cache, key, metadataTTL, func(ctx context.Context) ([]dmsInstance, error) {
			items := make([]map[string]string, len(batch))
			for i, id := range batch {
				items[i] = map[string]string{"space": id.Space, "externalId": id.ExternalID, "instanceType": "node"}
			}
			return cdf.FetchItems[dmsInstance](ctx, d.client, auth, http.MethodPost, "/models/instances/byids", nil, map[string]any{"items": items, "sources": dmsViewSources(baseSeriesView), "includeTyping": false})
		})
	})
	if err != nil {
		return err
	}
	stored := make(map[InstanceID]instanceProperties, len(instances))
	for _, inst := range instances {
		stored[inst.InstanceID] = seriesProperties(&inst, baseSeriesView)
	}
	for i := range refs {
		ref := &refs[i]
		if needsModelMetadata(*ref, selected) {
			props := stored[*ref.Instance]
			if ref.Kind == "" {
				ref.Kind = stringProp(props["type"])
				if !slices.Contains([]string{"numeric", "string", "state"}, ref.Kind) {
					ref.Kind = "unknown"
				}
			}
			if ref.Kind == "state" && !ref.StateSetSelected {
				if rel, ok := props["stateSet"].(*orderedObj); ok {
					id := InstanceID{stringProp(rel.Values["space"]), stringProp(rel.Values["externalId"])}
					if id.Space != "" && id.ExternalID != "" {
						ref.StateSet = &id
					}
				}
			}
		} else {
			ref.Kind = cmp.Or(ref.Kind, "numeric")
		}
	}
	return nil
}

func modelSkippedWarning(skipped []modelSeriesRef, selected string) string {
	var names []string
	for _, ref := range skipped[:min(5, len(skipped))] {
		kind := ref.Kind
		if kind == "unknown" {
			kind = "unknown type"
		}
		names = append(names, fmt.Sprintf("%s (%s)", cmp.Or(ref.Label, "(unnamed)"), kind))
	}
	more := ""
	if len(skipped) > len(names) {
		more = fmt.Sprintf(" and %d more", len(skipped)-len(names))
	}
	verb := "are"
	if len(skipped) == 1 {
		verb = "is"
	}
	return fmt.Sprintf("Skipped %d time series that %s not %s: %s%s. Pick their type under Query type, in a query of their own, to plot them.", len(skipped), verb, selected, strings.Join(names, ", "), more)
}
