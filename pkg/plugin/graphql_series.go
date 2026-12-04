package plugin

import (
	"encoding/json"
	"strings"
	"unicode"
)

// A missing kind needs resolution before a typed panel can decide whether to plot
// the series. An explicitly null stateSet is known to be absent.
type modelSeriesRef struct {
	Instance         *InstanceID
	ExternalID       string
	Kind             string
	StateSet         *InstanceID
	StateSetSelected bool
	Label            string
}

func extractModelSeries(rows []any, projection gqlSeriesProjection, tsKeys []string, label string) []modelSeriesRef {
	schemaFields := make(map[string]bool, len(projection.fieldKeys))
	for _, key := range projection.fieldKeys {
		schemaFields[key] = true
	}
	externalIDFields := make(map[string]bool, len(tsKeys))
	for _, key := range tsKeys {
		externalIDFields[key] = true
	}

	var refs []modelSeriesRef
	appendSeries := func(series, row *orderedObj, vouched, allowExternalID bool) {
		if series == nil {
			return
		}
		props := series.Values
		externalID := stringProp(props["externalId"])
		if externalID == "" {
			return
		}
		if allowExternalID && props["__typename"] == "TimeSeries" {
			refs = append(refs, modelSeriesRef{ExternalID: externalID, Label: modelSeriesLabel(label, series, row)})
			return
		}
		space := stringProp(props["space"])
		kind := stringProp(props["type"])
		if space == "" {
			return
		}
		switch kind {
		case "numeric", "string", "state":
		default:
			if props["type"] != nil || !vouched {
				return
			}
		}
		rawState, selected := props["stateSet"]
		var stateSet *InstanceID
		if obj, ok := rawState.(*orderedObj); ok {
			s, id := stringProp(obj.Values["space"]), stringProp(obj.Values["externalId"])
			if s != "" && id != "" {
				stateSet = &InstanceID{s, id}
			}
		}
		refs = append(refs, modelSeriesRef{Instance: &InstanceID{space, externalID}, Kind: kind,
			StateSet: stateSet, StateSetSelected: selected, Label: modelSeriesLabel(label, series, row)})
	}
	for _, value := range rows {
		row, ok := value.(*orderedObj)
		if !ok {
			continue
		}
		appendSeries(row, nil, projection.rowIsSeries, false)
		for _, key := range row.Keys {
			forEachRelatedObject(row.Values[key], func(obj *orderedObj) {
				appendSeries(obj, row, schemaFields[key], externalIDFields[key])
			})
		}
	}
	return refs
}

// Relations may arrive as a single object, a plain list, or a GraphQL connection.
func forEachRelatedObject(value any, visit func(*orderedObj)) {
	var entries []any
	var edges bool
	switch v := value.(type) {
	case []any:
		entries = v
	case *orderedObj:
		if items, ok := v.Values["items"].([]any); ok {
			entries = items
		} else if list, ok := v.Values["edges"].([]any); ok {
			entries = list
			edges = true
		} else {
			visit(v)
			return
		}
	default:
		return
	}
	for _, entry := range entries {
		obj, ok := entry.(*orderedObj)
		if !ok {
			continue
		}
		if edges {
			obj, _ = obj.Values["node"].(*orderedObj)
		}
		if obj != nil {
			visit(obj)
		}
	}
}

// GraphQL label paths traverse objects only. A null series property may fall
// back to its parent row, while an unresolved state token survives for framing.
func modelLabelPath(obj *orderedObj, path string) (any, bool) {
	var value any = obj
	for _, part := range strings.Split(path, ".") {
		node, ok := value.(*orderedObj)
		if !ok || node == nil {
			return nil, false
		}
		value, ok = node.Values[part]
		if !ok {
			return nil, false
		}
	}
	return value, true
}

func modelSeriesLabel(template string, series, row *orderedObj) string {
	resolved := labelTokenRe.ReplaceAllStringFunc(template, func(token string) string {
		path := labelTokenRe.FindStringSubmatch(token)[1]
		value, found := modelLabelPath(series, path)
		if value == nil {
			other, ok := modelLabelPath(row, path)
			if other != nil || !found {
				value, found = other, ok
			}
		}
		if value == nil && path == stateLabelToken {
			return token
		}
		if value != nil {
			return activityCellText(value)
		}
		return renderLabelToken(path, value, found)
	})
	if strings.TrimFunc(resolved, func(r rune) bool { return r == '\uFEFF' || unicode.IsSpace(r) }) != "" {
		return resolved
	}
	switch name := series.Values["name"].(type) {
	case string:
		return name
	case bool, json.Number:
		return renderLabelToken("name", name, true)
	}
	return ""
}
