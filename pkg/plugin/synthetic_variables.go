package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
)

const maxSyntheticFanout = 100

// Bound lookup work before expansion, even when each filter matches just one series.
const maxSyntheticFilterLookups = 100

type syntheticVariableInstance struct {
	Space      string `json:"space"`
	ExternalID string `json:"externalId"`
	Name       string `json:"name,omitempty"`
}

type syntheticVariable struct {
	Name             string                     `json:"name"`
	Mode             string                     `json:"mode"`
	Instance         *syntheticVariableInstance `json:"instance,omitempty"`
	Filter           string                     `json:"filter,omitempty"`
	Aggregate        *string                    `json:"aggregate,omitempty"`
	TargetUnit       string                     `json:"targetUnit,omitempty"`
	TargetUnitSystem string                     `json:"targetUnitSystem,omitempty"`
}

type cdmSyntheticQuery struct {
	Version    int                 `json:"version"`
	View       View                `json:"view"`
	Variables  []syntheticVariable `json:"variables"`
	Expression string              `json:"expression"`
}

func defaultSyntheticView() View {
	return View{
		Space:      "cdf_cdm",
		ExternalID: "CogniteTimeSeries",
		Version:    "v1",
	}
}

func defaultSyntheticQuery() cdmSyntheticQuery {
	return cdmSyntheticQuery{
		Version: 2,
		View:    defaultSyntheticView(),
		Variables: []syntheticVariable{
			{
				Name:      "A",
				Mode:      "instance",
				Aggregate: new("average"),
			},
		},
		Expression: "",
	}
}

// Normalize persisted v2 rows before resolving references. Only explicit filter
// mode performs a lookup, even when a picked row retains a previous filter.
func normalizeCdmSyntheticQuery(raw json.RawMessage) cdmSyntheticQuery {
	var q struct {
		Version    float64         `json:"version"`
		View       json.RawMessage `json:"view"`
		Variables  json.RawMessage `json:"variables"`
		Expression any             `json:"expression"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Version != 2 {
		return defaultSyntheticQuery()
	}
	// As in the editor, retain valid fields when individual saved fields
	// have the wrong type. Missing view fields inherit the default view.
	view := defaultSyntheticView()
	_ = json.Unmarshal(q.View, &view)
	expr, _ := q.Expression.(string)
	var rows []json.RawMessage
	_ = json.Unmarshal(q.Variables, &rows)
	out := cdmSyntheticQuery{Version: 2, View: view, Expression: expr, Variables: make([]syntheticVariable, len(rows))}
	for i, rawRow := range rows {
		var saved struct {
			syntheticVariable
			Aggregate any `json:"aggregate"`
		}
		_ = json.Unmarshal(rawRow, &saved)
		row := saved.syntheticVariable
		row.Name = trimJSSpace(row.Name)
		if row.Mode != "filter" {
			row.Mode = "instance"
		}
		if row.Instance != nil && (row.Instance.Space == "" || row.Instance.ExternalID == "") {
			row.Instance = nil
		}
		// An explicit empty string must reach aggregate validation.
		if agg, ok := saved.Aggregate.(string); ok && agg != "none" {
			row.Aggregate = &agg
		}
		if row.TargetUnit != "" {
			row.TargetUnitSystem = ""
		}
		out.Variables[i] = row
	}
	return out
}

type resolvedSyntheticVariable struct {
	Variable  syntheticVariable
	Instances []map[string]any
	Filter    map[string]any
}

func flattenDMSInstance(inst dmsInstance, view View) map[string]any {
	props := seriesProperties(&inst, view)
	out := make(map[string]any, len(props)+2)
	maps.Copy(out, props)
	out["space"] = inst.Space
	out["externalId"] = inst.ExternalID
	return out
}

func incompleteLocalFilterMessage(name string) string {
	return fmt.Sprintf(
		"Variable %s: CDF returned more than %d time series, so =~, !~ and filters on nested values would only see the first %d and could miss some. Narrow the filter with = or ^=, which CDF applies.",
		name, maxSyntheticFanout, maxSyntheticFanout,
	)
}

type filterVariableLookup struct {
	Instances         []map[string]any
	Filter            map[string]any
	Truncated         bool
	CheckedAfterwards bool
}

func (d *Datasource) lookupFilterVariable(
	ctx context.Context,
	auth string,
	name string,
	filterText string,
	view View,
	def *orderedViewDef,
) (filterVariableLookup, error) {
	plan, err := planSyntheticFilter(name, filterText, view, def)
	if err != nil {
		return filterVariableLookup{}, err
	}
	reqBody := map[string]any{
		"sources":      dmsViewSources(view),
		"instanceType": "node",
		"limit":        maxSyntheticFanout + 1,
	}
	if plan.Server != nil {
		reqBody["filter"] = plan.Server
	}
	items, err := cdf.FetchAndPaginate[dmsInstance](ctx, d.client, auth, http.MethodPost, "/models/instances/list", nil, reqBody, maxSyntheticFanout+1)
	if err != nil {
		return filterVariableLookup{}, err
	}
	truncated := len(items) > maxSyntheticFanout
	if truncated {
		items = items[:maxSyntheticFanout]
	}
	matched := make([]map[string]any, 0, len(items))

	for _, inst := range items {
		flat := flattenDMSInstance(inst, view)
		keep, err := plan.matches(ctx, flat)
		if err != nil {
			return filterVariableLookup{}, fmt.Errorf("Variable %s: %w", name, err)
		}
		if keep {
			matched = append(matched, flat)
		}
	}
	return filterVariableLookup{
		Instances:         matched,
		Filter:            plan.Server,
		Truncated:         truncated,
		CheckedAfterwards: len(plan.Local) > 0,
	}, nil
}

func (d *Datasource) resolveSyntheticVariables(
	ctx context.Context,
	auth string,
	variables []syntheticVariable,
	names []string,
	view View,
) (map[string]resolvedSyntheticVariable, []string, error) {
	// Index once so resolving many references does not repeatedly scan every row.
	rows := make(map[string]syntheticVariable, len(variables))
	duplicates := make(map[string]bool)
	for _, row := range variables {
		name := trimJSSpace(row.Name)
		if _, ok := rows[name]; ok {
			duplicates[name] = true
		}
		rows[name] = row
	}
	lookups := 0
	for _, name := range names {
		row := rows[name]
		if !duplicates[name] && row.Mode == "filter" && trimJSSpace(row.Filter) != "" {
			lookups++
			if lookups > maxSyntheticFilterLookups {
				return nil, nil, fmt.Errorf("Synthetic queries support at most %d filter lookups. Split the expression into smaller queries.", maxSyntheticFilterLookups)
			}
		}
	}
	var viewProps *orderedViewDef
	if lookups > 0 {
		var err error
		viewProps, err = d.fetchOrderedDMSView(ctx, auth, view)
		if err != nil {
			return nil, nil, err
		}
	}

	// Keep failures in the batch results so the first error follows expression order.
	type varOutcome struct {
		resolved resolvedSyntheticVariable
		warning  string
		err      error
	}
	outcomes, err := cdf.BatchDo(ctx, names, 1, 5, func(batchCtx context.Context, chunk []string) ([]varOutcome, error) {
		varName := chunk[0]
		row, ok := rows[varName]
		if !ok {
			return []varOutcome{{
				err: fmt.Errorf("Unknown variable %q. Add it to the variables or fix the expression.", varName),
			}}, nil
		}
		var others []string
		if duplicates[varName] {
			others = []string{varName}
		}
		if nameErr := validateSyntheticVariableName(row.Name, others); nameErr != "" {
			return []varOutcome{{err: fmt.Errorf("Variable %q: %s", varName, nameErr)}}, nil
		}
		if row.Mode == "instance" {
			if row.Instance == nil {
				return []varOutcome{{
					err: fmt.Errorf("Variable %s has no time series. Pick one, or remove the variable.", varName),
				}}, nil
			}
			inst := map[string]any{
				"space":      row.Instance.Space,
				"externalId": row.Instance.ExternalID,
			}
			if row.Instance.Name != "" {
				inst["name"] = row.Instance.Name
			}
			return []varOutcome{{
				resolved: resolvedSyntheticVariable{
					Variable:  row,
					Instances: []map[string]any{inst},
				},
			}}, nil
		}
		if trimJSSpace(row.Filter) == "" {
			return []varOutcome{{
				err: fmt.Errorf("Variable %s is not defined: its filter is empty.", varName),
			}}, nil
		}
		lookup, err := d.lookupFilterVariable(batchCtx, auth, varName, row.Filter, view, viewProps)
		if err != nil {
			return []varOutcome{{err: err}}, nil
		}
		if lookup.Truncated && lookup.CheckedAfterwards {
			return []varOutcome{{err: errors.New(incompleteLocalFilterMessage(varName))}}, nil
		}
		if len(lookup.Instances) == 0 {
			return []varOutcome{{
				err: fmt.Errorf("Variable %s matches no time series. Check its filter with the row's {} preview.", varName),
			}}, nil
		}
		var warn string
		if lookup.Truncated {
			warn = fmt.Sprintf(
				"Variable %s matches more than %d time series; only the first %d are used. Narrow its filter.",
				varName, maxSyntheticFanout, maxSyntheticFanout,
			)
		}
		return []varOutcome{{
			resolved: resolvedSyntheticVariable{
				Variable:  row,
				Instances: lookup.Instances,
				Filter:    lookup.Filter,
			},
			warning: warn,
		}}, nil
	})
	if err != nil {
		return nil, nil, err
	}

	resolved := make(map[string]resolvedSyntheticVariable, len(names))
	var warnings []string
	for idx, out := range outcomes {
		if out.err != nil {
			return nil, nil, out.err
		}
		resolved[names[idx]] = out.resolved
		if out.warning != "" {
			warnings = append(warnings, out.warning)
		}
	}
	return resolved, warnings, nil
}
