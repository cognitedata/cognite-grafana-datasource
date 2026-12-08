package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

const recordsMaxLimit = 1000

var recordEpochMillis = regexp.MustCompile(`^-?[0-9]+$`)
var recordDecimal = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

type recordFilterRow struct {
	Property     string   `json:"property"`
	PropertyType string   `json:"propertyType"`
	Operator     string   `json:"operator"`
	Value        string   `json:"value,omitempty"`
	Values       []string `json:"values,omitempty"`
	Gte          string   `json:"gte,omitempty"`
	Lte          string   `json:"lte,omitempty"`
	Negate       bool     `json:"negate,omitempty"`
}

type recordSortRow struct {
	Property                    string `json:"property"`
	Direction                   string `json:"direction"`
	ContainerSpace              string `json:"containerSpace,omitempty"`
	ContainerExternalID         string `json:"containerExternalId,omitempty"`
	ContainerPropertyIdentifier string `json:"containerPropertyIdentifier,omitempty"`
}

type recordTargetUnit struct {
	Property       string `json:"property"`
	UnitExternalID string `json:"unitExternalId"`
}

type recordsQueryPayload struct {
	View        *View              `json:"view"`
	Filters     []recordFilterRow  `json:"filters"`
	Sort        []recordSortRow    `json:"sort"`
	Limit       int                `json:"limit"`
	Columns     []string           `json:"columns"`
	TargetUnits []recordTargetUnit `json:"targetUnits"`
	UnitSystem  string             `json:"unitSystem"`
}
type recordTimeWindow struct {
	Gte int64 `json:"gte"`
	Lte int64 `json:"lte"`
}

func isTopLevelRecordProp(prop string) bool {
	switch prop {
	case "space", "externalId", "createdTime", "lastUpdatedTime":
		return true
	}
	return false
}
func recordPropertyPath(view *View, prop string) []string {
	if isTopLevelRecordProp(prop) {
		return []string{prop}
	}
	return []string{view.Space, view.ExternalID + "/" + view.Version, prop}
}

func coerceRecordFilterValue(raw, propType, propName string) (any, error) {
	value := trimJSSpace(raw)
	switch propType {
	case "int32", "int64", "float32", "float64":
		// Number() accepts unsigned binary, octal and hexadecimal integers as well as decimal literals.
		if len(value) > 2 && value[0] == '0' && strings.ContainsRune("xXoObB", rune(value[1])) && !strings.Contains(value, "_") {
			if n, ok := new(big.Int).SetString(value, 0); ok {
				f, _ := n.Float64()
				if !math.IsInf(f, 0) {
					return f, nil
				}
			}
		} else if recordDecimal.MatchString(value) {
			if f, _ := strconv.ParseFloat(value, 64); !math.IsInf(f, 0) {
				return f, nil
			}
		}
	case "boolean":
		return strings.EqualFold(value, "true"), nil
	case "direct":
		var obj map[string]any
		if json.Unmarshal([]byte(value), &obj) == nil {
			id := InstanceID{Space: trimJSSpace(stringProp(obj["space"])), ExternalID: trimJSSpace(stringProp(obj["externalId"]))}
			if id.Space != "" && id.ExternalID != "" {
				return id, nil
			}
		}
		return nil, fmt.Errorf("Filter on %q needs an instance reference like {\"space\":\"\u2026\",\"externalId\":\"\u2026\"}, but got: %s", propName, value)
	case "timestamp":
		if recordEpochMillis.MatchString(value) {
			f, _ := strconv.ParseFloat(value, 64)
			if isTopLevelRecordProp(propName) {
				if math.IsInf(f, 0) {
					return nil, nil
				}
				return f, nil
			}
			if math.Abs(f) > 8.64e15 {
				return nil, fmt.Errorf("Invalid time value")
			}
			return formatEpochISO(int64(f)), nil
		}
	}
	return value, nil
}
func buildRecordsFilter(rq recordsQueryPayload) (map[string]any, error) {
	var clauses []map[string]any
	for _, row := range rq.Filters {
		if row.Property == "" {
			continue
		}
		propPath := recordPropertyPath(rq.View, row.Property)
		var leaf map[string]any

		switch row.Operator {
		case "exists":
			leaf = map[string]any{
				"exists": map[string]any{"property": propPath},
			}
		case "equals":
			if trimJSSpace(row.Value) == "" {
				continue
			}
			val, err := coerceRecordFilterValue(row.Value, row.PropertyType, row.Property)
			if err != nil {
				return nil, err
			}
			leaf = map[string]any{
				"equals": map[string]any{"property": propPath, "value": val},
			}
		case "prefix":
			if trimJSSpace(row.Value) == "" {
				continue
			}
			leaf = map[string]any{
				"prefix": map[string]any{"property": propPath, "value": trimJSSpace(row.Value)},
			}
		case "in", "containsAny", "containsAll":
			var coerced []any
			for _, rawVal := range row.Values {
				if trimJSSpace(rawVal) == "" {
					continue
				}
				val, err := coerceRecordFilterValue(rawVal, row.PropertyType, row.Property)
				if err != nil {
					return nil, err
				}
				coerced = append(coerced, val)
			}
			if len(coerced) == 0 {
				continue
			}
			leaf = map[string]any{
				row.Operator: map[string]any{"property": propPath, "values": coerced},
			}
		case "range":
			rangeBody := map[string]any{"property": propPath}
			hasBound := false
			for _, pair := range []struct {
				key string
				raw string
			}{
				{"gte", row.Gte},
				{"lte", row.Lte},
			} {
				if trimJSSpace(pair.raw) == "" {
					continue
				}
				val, err := coerceRecordFilterValue(pair.raw, row.PropertyType, row.Property)
				if err != nil {
					return nil, err
				}
				rangeBody[pair.key] = val
				hasBound = true
			}
			if !hasBound {
				continue
			}
			leaf = map[string]any{"range": rangeBody}
		default:
			continue
		}

		if row.Negate {
			leaf = map[string]any{"not": leaf}
		}
		clauses = append(clauses, leaf)
	}

	if len(clauses) == 0 {
		return nil, nil
	}
	if len(clauses) == 1 {
		return clauses[0], nil
	}
	return map[string]any{"and": clauses}, nil
}

func buildRecordsSort(sortRows []recordSortRow) ([]map[string]any, []string) {
	var out []map[string]any
	var unmapped []string
	for _, s := range sortRows {
		if s.Property == "" {
			continue
		}
		path := []string{s.Property}
		if !isTopLevelRecordProp(s.Property) {
			if s.ContainerSpace == "" || s.ContainerExternalID == "" || s.ContainerPropertyIdentifier == "" {
				unmapped = append(unmapped, s.Property)
				continue
			}
			path = []string{s.ContainerSpace, s.ContainerExternalID, s.ContainerPropertyIdentifier}
		}
		if len(out) < 5 {
			dir := "ascending"
			if s.Direction == "desc" {
				dir = "descending"
			}
			out = append(out, map[string]any{"property": path, "direction": dir})
		}
	}
	return out, unmapped
}

func buildRecordsTargetUnits(rq recordsQueryPayload) map[string]any {
	if sys := trimJSSpace(rq.UnitSystem); sys != "" {
		return map[string]any{"unitSystemName": sys}
	}
	var props []map[string]any
	for _, tu := range rq.TargetUnits {
		prop := tu.Property
		uid := trimJSSpace(tu.UnitExternalID)
		if trimJSSpace(prop) == "" || uid == "" {
			continue
		}
		props = append(props, map[string]any{
			"property": recordPropertyPath(rq.View, prop),
			"unit":     map[string]any{"externalId": uid},
		})
	}
	if len(props) == 0 {
		return nil
	}
	return map[string]any{"properties": props}
}

func clampRecordsLimit(limit int) int {
	if limit == 0 {
		return recordsMaxLimit
	}
	return min(max(limit, 1), recordsMaxLimit)
}

func buildRecordsFilterRequest(rq recordsQueryPayload, win *recordTimeWindow) (map[string]any, []string, error) {
	if rq.View == nil {
		return nil, nil, fmt.Errorf("Select a record view first.")
	}
	filter, err := buildRecordsFilter(rq)
	if err != nil {
		return nil, nil, err
	}
	limit := clampRecordsLimit(rq.Limit)

	var sourceProps []string
	for _, col := range rq.Columns {
		if trimJSSpace(col) != "" && !isTopLevelRecordProp(col) {
			sourceProps = append(sourceProps, col)
		}
	}
	if len(sourceProps) == 0 {
		sourceProps = []string{"*"}
	}

	req := map[string]any{
		"limit":         limit,
		"includeTyping": true,
		"sources": []any{
			map[string]any{
				"source": map[string]any{
					"type":       "view",
					"space":      rq.View.Space,
					"externalId": rq.View.ExternalID,
					"version":    rq.View.Version,
				},
				"properties": sourceProps,
			},
		},
	}
	if win != nil {
		req["lastUpdatedTime"] = map[string]any{"gte": win.Gte, "lte": win.Lte}
	}
	if filter != nil {
		req["filter"] = filter
	}

	sortClause, unmapped := buildRecordsSort(rq.Sort)
	var warnings []string
	if len(unmapped) > 0 {
		warnings = append(warnings, fmt.Sprintf("Sorting by %s was skipped: the property is no longer mapped by this view. Re-select it under \"Sort by\".", strings.Join(unmapped, ", ")))
	}
	if len(sortClause) > 0 {
		req["sort"] = sortClause
	}
	if tu := buildRecordsTargetUnits(rq); tu != nil {
		req["targetUnits"] = tu
	}
	return req, warnings, nil
}
