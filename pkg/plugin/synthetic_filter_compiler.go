package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var errSyntheticFilterSize = errors.New("Synthetic filter exceeds the request size limit")

// A declared view property shadows a node field. Without metadata, the
// frontend treats type as a view property until it can confirm its absence.
func syntheticProperty(view View, viewKey string, def *orderedViewDef, name string) (path []string, kind string, list bool) {
	if def != nil {
		prop, _ := def.Properties[name].(map[string]any)
		typ, _ := prop["type"].(map[string]any)
		if kind = stringProp(typ["type"]); kind != "" {
			list, _ = typ["list"].(bool)
			return []string{view.Space, viewKey, name}, kind, list
		}
	}
	switch name {
	case "space", "externalId":
		return []string{"node", name}, "text", false
	case "createdTime", "lastUpdatedTime", "version":
		return []string{"node", name}, "int64", false
	case "type":
		if def != nil {
			return []string{"node", name}, "", false
		}
	}
	return []string{view.Space, viewKey, name}, "", false
}

// Only coerce dashboard text when the declared type can hold the result.
// A relation's space and externalId are independent of the containing type.
func syntheticPropertyValue(value any, kind string) any {
	switch v := value.(type) {
	case []syntheticFilterPair:
		object := make(map[string]any, len(v))
		for _, pair := range v {
			object[pair.Path] = syntheticPropertyValue(pair.Value, "")
		}
		return object
	case []any:
		values := make([]any, len(v))
		for i, item := range v {
			values[i] = syntheticPropertyValue(item, kind)
		}
		return values
	case bool:
		if kind == "text" {
			return strconv.FormatBool(v)
		}
	case float64:
		if kind == "text" {
			return syntheticNumberText(v)
		}
		if math.IsInf(v, 0) {
			return nil
		}
	case string:
		switch kind {
		case "boolean":
			if v == "true" || v == "false" {
				return v == "true"
			}
		case "int32", "int64", "float32", "float64":
			if v == "" || syntheticNumber.FindString(v) != v {
				return v
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return v
			}
			if strings.HasPrefix(kind, "int") && (math.Trunc(n) != n || math.Abs(n) > 1<<53-1) {
				return v
			}
			return n
		}
	}
	return value
}

var syntheticRangeKeys = map[string]string{">": "gt", ">=": "gte", "<": "lt", "<=": "lte"}

func buildSyntheticFilter(view View, def *orderedViewDef, pairs []syntheticFilterPair) (map[string]any, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	viewKey := view.ExternalID + "/" + view.Version
	remaining := maxQueryPayloadBytes
	var leaves []map[string]any
	ranges := map[string]map[string]any{}
	var order []string
	for _, pair := range pairs {
		if strings.Contains(pair.Path, ".") {
			return nil, fmt.Errorf("%q only works with !=, =~ and !~.", pair.Path)
		}
		path, kind, list := syntheticProperty(view, viewKey, def, pair.Path)
		key := syntheticRangeKeys[pair.Filter]
		if key != "" || pair.Filter == "^=" {
			if _, many := pair.Value.([]any); many {
				return nil, fmt.Errorf("%q takes one value, but %q has several.", pair.Filter, pair.Path)
			}
		}
		// Bound repeated view prefixes before allocating the serialized filter.
		if key == "" || ranges[pair.Path] == nil {
			for _, part := range path {
				remaining -= len(part)
			}
			if remaining < 0 {
				return nil, errSyntheticFilterSize
			}
		}
		if key != "" {
			bounds := ranges[pair.Path]
			if bounds == nil {
				bounds = map[string]any{"property": path}
				ranges[pair.Path] = bounds
				order = append(order, pair.Path)
			}
			if _, exists := bounds[key]; exists {
				return nil, fmt.Errorf("%q has two %q conditions; keep one.", pair.Path, pair.Filter)
			}
			bounds[key] = syntheticPropertyValue(pair.Value, kind)
			continue
		}
		leaf := map[string]any{"property": path}
		op := "equals"
		negate := pair.Filter == "!="
		switch {
		case pair.Filter == "^=":
			op = "prefix"
			leaf["value"] = pair.Value
		case pair.Value == nil:
			op = "exists"
			negate = !negate
		default:
			value := syntheticPropertyValue(pair.Value, kind)
			values, many := value.([]any)
			if many && len(values) == 0 {
				return nil, fmt.Errorf("The list for %q is empty.", pair.Path)
			}
			switch {
			case list:
				op = "containsAny"
				if !many {
					values = []any{value}
				}
				leaf["values"] = values
			case many:
				op = "in"
				leaf["values"] = values
			default:
				leaf["value"] = value
			}
		}
		condition := map[string]any{op: leaf}
		if negate {
			condition = map[string]any{"not": condition}
		}
		leaves = append(leaves, condition)
	}
	for _, name := range jsPropertyOrder(order) {
		leaves = append(leaves, map[string]any{"range": ranges[name]})
	}
	result := leaves[0]
	if len(leaves) > 1 {
		result = map[string]any{"and": leaves}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(encoded) > maxQueryPayloadBytes {
		return nil, errSyntheticFilterSize
	}
	return result, nil
}
