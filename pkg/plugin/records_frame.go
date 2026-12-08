package plugin

import (
	"encoding/json"
	"errors"

	"github.com/grafana/grafana-plugin-sdk-go/data"
)

var errRecordFrameSize = errors.New("Records table exceeds the frame size limit; select fewer columns or records")

// Use literal property keys: space, view and property identifiers can contain dots.
func recordObject(value any, keys ...string) *orderedObj {
	obj, _ := value.(*orderedObj)
	for _, key := range keys {
		if obj == nil {
			return nil
		}
		obj, _ = obj.Values[key].(*orderedObj)
	}
	return obj
}

func recordStringCell(v any) string {
	if ref := recordObject(v); ref != nil {
		space, id := stringProp(ref.Values["space"]), stringProp(ref.Values["externalId"])
		if space != "" && id != "" {
			return space + ":" + id
		}
	}
	return activityCellText(v)
}

func recordsListFrame(items []json.RawMessage, typing json.RawMessage, rq *recordsQueryPayload, units map[string]CogniteUnit) (*data.Frame, error) {
	view := rq.View
	key := view.ExternalID + "/" + view.Version
	var types *orderedObj
	if len(typing) > 0 {
		raw, err := decodeOrderedJSON(typing)
		if err != nil {
			return nil, err
		}
		types = recordObject(raw, view.Space, key)
	}
	var columns []string
	for _, col := range rq.Columns {
		if trimJSSpace(col) != "" {
			columns = append(columns, col)
		}
	}
	auto := len(columns) == 0
	seen := map[string]bool{}
	if auto {
		columns = append(columns, "externalId", "space")
	}
	addProperties := func(obj *orderedObj) {
		if obj == nil {
			return
		}
		for _, name := range obj.Keys {
			if !seen[name] && !isTopLevelRecordProp(name) {
				seen[name] = true
				columns = append(columns, name)
			}
		}
	}
	type record struct{ top, props *orderedObj }
	rows := make([]record, len(items))
	for i, item := range items {
		raw, err := decodeOrderedJSON(item)
		if err != nil {
			return nil, err
		}
		rows[i] = record{recordObject(raw), recordObject(raw, "properties", view.Space, key)}
		if auto {
			addProperties(rows[i].props)
		}
	}
	if auto {
		if len(rows) == 0 {
			addProperties(types)
		}
		columns = append(columns, "lastUpdatedTime", "createdTime")
	}
	if len(columns) > 2_000_000/max(1, len(rows)) || len(columns) > 10000 {
		return nil, errRecordFrameSize
	}
	// Field vectors are cell-limited above. Repeated projections must also fit
	// within a cumulative budget for names and variable-width values.
	remaining := (32 << 20) - len(key)
	frame := data.NewFrame(key)
	for _, col := range columns {
		top := isTopLevelRecordProp(col)
		at := func(i int) any {
			obj := rows[i].props
			if top {
				obj = rows[i].top
			}
			if obj == nil {
				return nil
			}
			return obj.Values[col]
		}
		name, kind := col, ""
		if col == "createdTime" || col == "lastUpdatedTime" {
			kind = "timestamp"
		}
		if typ := recordObject(types, col, "type"); typ != nil && !top {
			kind = stringProp(typ.Values["type"])
			if typ.Values["list"] == true {
				kind = "list"
			}
			if unit := recordObject(typ, "unit"); unit != nil && !rq.HideUnitSuffix {
				name = withUnitSuffix(col, stringProp(unit.Values["externalId"]), units)
			}
		}
		remaining -= len(name)
		if remaining < 0 {
			return nil, errRecordFrameSize
		}
		n := len(rows)
		var field *data.Field
		switch kind {
		case "timestamp":
			field = newNullableTimeField(name, n, at)
		case "boolean":
			field = newNullableBoolField(name, n, at)
		case "float32", "float64", "int32", "int64":
			field = newNullableFloatField(name, n, at)
		case "list", "json":
			values := make([]json.RawMessage, n)
			for i := range values {
				v, err := json.Marshal(at(i))
				if err != nil {
					return nil, err
				}
				remaining -= len(v)
				if remaining < 0 {
					return nil, errRecordFrameSize
				}
				values[i] = v
			}
			field = data.NewField(name, nil, values)
		default:
			values := make([]*string, n)
			for i := range values {
				if v := at(i); v != nil {
					text := recordStringCell(v)
					remaining -= len(text)
					if remaining < 0 {
						return nil, errRecordFrameSize
					}
					values[i] = &text
				}
			}
			field = data.NewField(name, nil, values)
		}
		frame.Fields = append(frame.Fields, field)
	}
	return frame, nil
}
