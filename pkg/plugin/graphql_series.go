package plugin

import (
	"encoding/json"
	"errors"
	"iter"
	"math"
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

const maxModelLabelBytes = 8 << 20

var errModelLabelBudget = errors.New("GraphQL series labels exceed the byte limit; shorten the label template or select fewer series")

func extractModelSeries(rows []any, projection gqlSeriesProjection, tsKeys []string, label string) ([]modelSeriesRef, error) {
	return extractModelSeriesWithBudget(rows, projection, tsKeys, label, maxModelLabelBytes)
}

func extractModelSeriesWithBudget(rows []any, projection gqlSeriesProjection, tsKeys []string, label string, remaining int) ([]modelSeriesRef, error) {
	schemaFields := make(map[string]bool, len(projection.fieldKeys))
	for _, key := range projection.fieldKeys {
		schemaFields[key] = true
	}
	externalIDFields := make(map[string]bool, len(tsKeys))
	for _, key := range tsKeys {
		externalIDFields[key] = true
	}

	var refs []modelSeriesRef
	appendLabeled := func(ref modelSeriesRef, series, row *orderedObj) error {
		text, err := modelSeriesLabel(label, series, row, remaining)
		if err != nil {
			return err
		}
		remaining -= len(text)
		ref.Label = text
		refs = append(refs, ref)
		return nil
	}
	appendSeries := func(series, row *orderedObj, vouched, allowExternalID bool) error {
		if series == nil {
			return nil
		}
		props := series.Values
		externalID := stringProp(props["externalId"])
		if externalID == "" {
			return nil
		}
		if allowExternalID && props["__typename"] == "TimeSeries" {
			return appendLabeled(modelSeriesRef{ExternalID: externalID}, series, row)
		}
		space := stringProp(props["space"])
		kind := stringProp(props["type"])
		if space == "" {
			return nil
		}
		switch kind {
		case "numeric", "string", "state":
		default:
			if props["type"] != nil || !vouched {
				return nil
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
		return appendLabeled(modelSeriesRef{Instance: &InstanceID{space, externalID}, Kind: kind,
			StateSet: stateSet, StateSetSelected: selected}, series, row)
	}
	for _, value := range rows {
		row, ok := value.(*orderedObj)
		if !ok {
			continue
		}
		if err := appendSeries(row, nil, projection.rowIsSeries, false); err != nil {
			return nil, err
		}
		for _, key := range row.Keys {
			for obj := range relatedObjects(row.Values[key]) {
				if err := appendSeries(obj, row, schemaFields[key], externalIDFields[key]); err != nil {
					return nil, err
				}
			}
		}
	}
	return refs, nil
}

// Relations may arrive as a single object, a plain list, or a GraphQL connection.
func relatedObjects(value any) iter.Seq[*orderedObj] {
	return func(visit func(*orderedObj) bool) {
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
			if obj != nil && !visit(obj) {
				return
			}
		}
	}

}

// GraphQL label paths traverse objects only. A null series property may fall
// back to its parent row, while an unresolved state token survives for framing.
func modelLabelPath(obj *orderedObj, parts []string) (any, bool) {
	var value any = obj
	for _, part := range parts {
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

func modelSeriesLabel(template string, series, row *orderedObj, limit int) (string, error) {
	b := jsTextBuffer{remaining: limit}
	for template != "" && !b.exceeded {
		loc := labelTokenRe.FindStringSubmatchIndex(template)
		if loc == nil {
			b.append(template)
			break
		}
		b.append(template[:loc[0]])
		if b.exceeded {
			return "", errModelLabelBudget
		}
		token, path := template[loc[0]:loc[1]], template[loc[2]:loc[3]]
		template = template[loc[1]:]
		parts := strings.Split(path, ".")
		value, found := modelLabelPath(series, parts)
		if value == nil {
			other, ok := modelLabelPath(row, parts)
			if other != nil || !found {
				value, found = other, ok
			}
		}
		if value == nil && path == stateLabelToken {
			b.append(token)
		} else {
			switch v := value.(type) {
			case *orderedObj, []any:
				writeActivityJSON(&b, v)
			case json.Number:
				b.append(modelNumberText(v))
			default:
				b.append(renderLabelToken(path, value, found))
			}
		}
	}
	if b.exceeded {
		return "", errModelLabelBudget
	}
	resolved := b.String()
	if strings.TrimFunc(resolved, func(r rune) bool { return r == '\uFEFF' || unicode.IsSpace(r) }) != "" {
		return resolved, nil
	}
	var fallback string
	switch name := series.Values["name"].(type) {
	case string:
		fallback = name
	case json.Number:
		fallback = modelNumberText(name)
	case bool:
		fallback = renderLabelToken("name", name, true)
	}
	if len(fallback) > limit {
		return "", errModelLabelBudget
	}
	return fallback, nil
}

// JavaScript parses GraphQL numbers as IEEE 754 doubles before String(value).
func modelNumberText(value json.Number) string {
	n, _ := value.Float64()
	if math.IsInf(n, 1) {
		return "Infinity"
	}
	if math.IsInf(n, -1) {
		return "-Infinity"
	}
	return renderLabelToken("", n, true)
}
