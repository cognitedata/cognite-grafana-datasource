package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

type modelQuery struct {
	View
	TSKeys     []string `json:"tsKeys"`
	SchemaKeys []string `json:"schemaTsKeys"`
	Label      string   `json:"label"`
	QueryType  string   `json:"queryType"`
	Query      string   `json:"graphQlQuery"`
}

func (d *Datasource) queryDataModel(ctx context.Context, auth string, q backend.DataQuery, target *Query) backend.DataResponse {
	model := target.Model
	if strings.TrimSpace(model.Query) == "" {
		return backend.DataResponse{}
	}
	if model.Space == "" || model.ExternalID == "" || model.Version == "" {
		return backend.ErrDataResponse(http.StatusBadRequest, "GraphQL query requires data model space, externalId, and version")
	}
	root, err := firstModelField(model.Query, nil)
	if err != nil {
		return backend.ErrDataResponse(http.StatusBadRequest, err.Error())
	}
	if root.key == "" {
		return backend.DataResponse{}
	}
	var response struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	err = d.client.Do(ctx, auth, http.MethodPost, modelGraphQLPath(model.View), nil, map[string]string{"query": model.Query}, &response)
	if err != nil {
		return errorResponse(err)
	}
	if len(response.Errors) > 0 {
		msg := response.Errors[0].Message
		if msg == "" {
			msg = "CDF returned a GraphQL query error"
		}
		return backend.ErrDataResponseWithSource(http.StatusBadRequest, backend.ErrorSourceDownstream, msg)
	}
	raw := response.Data[root.key]
	if len(raw) == 0 || string(raw) == "null" {
		return backend.ErrDataResponseWithSource(http.StatusBadGateway, backend.ErrorSourceDownstream, "The response has no rows for the query's first field.")
	}
	value, err := decodeOrderedJSON(raw)
	if err != nil {
		return errorResponse(err)
	}
	obj, _ := value.(*orderedObj)
	if obj == nil {
		return backend.DataResponse{}
	}
	for _, name := range []string{"items", "edges"} {
		if rows, ok := obj.Values[name].([]any); ok {
			frame, err := modelTableFrame(name, q.RefID, rows)
			if err != nil {
				return backend.ErrDataResponse(http.StatusRequestEntityTooLarge, err.Error())
			}
			if model.QueryType == "instances" || len(rows) == 0 {
				return backend.DataResponse{Frames: data.Frames{frame}}
			}
			return d.queryGraphQLSeries(ctx, auth, q, target, root, name, rows, frame)
		}
	}
	return backend.DataResponse{}
}

// Flatten one level: each nested object or list gets a detail row, followed by
// the scalar fields of the parent. Column order follows the GraphQL response.
func modelTableFrame(name, refID string, entries []any) (*data.Frame, error) {
	indexCol, keyCol := "item", "itemKey"
	if name == "edges" {
		indexCol, keyCol = "node", "nodeKey"
	}
	cols := []string{indexCol}
	seen := map[string]bool{indexCol: true}
	var rows []map[string]any
	const maxCells = 2_000_000
	tooLarge := errors.New("GraphQL table exceeds two million cells; select fewer rows or fields")
	addColumn := func(k string, maxColumns int) bool {
		if !seen[k] {
			if len(cols) >= maxColumns {
				return false
			}
			seen[k] = true
			cols = append(cols, k)
		}
		return true
	}
	index := 0
	for _, entry := range entries {
		obj, _ := entry.(*orderedObj)
		if name == "edges" && obj != nil {
			obj, _ = obj.Values["node"].(*orderedObj)
		}
		if name == "items" && obj == nil {
			continue
		}
		// Reserve the scalar row even though it is emitted after its detail rows.
		maxColumns := maxCells / (len(rows) + 1)
		if len(cols) > maxColumns {
			return nil, tooLarge
		}
		base := map[string]any{indexCol: index}
		if obj != nil {
			for _, key := range obj.Keys {
				v := obj.Values[key]
				var width int
				switch child := v.(type) {
				case *orderedObj:
					width = len(child.Keys)
				case []any:
					width = len(child)
				default:
					if !addColumn(key, maxColumns) {
						return nil, tooLarge
					}
					base[key] = v
					continue
				}
				maxColumns = maxCells / (len(rows) + 2)
				if width > maxColumns || len(cols) > maxColumns {
					return nil, tooLarge
				}
				detail := map[string]any{indexCol: index, keyCol: key}
				switch child := v.(type) {
				case *orderedObj:
					for _, k := range child.Keys {
						if !addColumn(k, maxColumns) {
							return nil, tooLarge
						}
						detail[k] = child.Values[k]
					}
				case []any:
					for i, element := range child {
						k := strconv.Itoa(i)
						if !addColumn(k, maxColumns) {
							return nil, tooLarge
						}
						detail[k] = element
					}
				}
				if !addColumn(keyCol, maxColumns) {
					return nil, tooLarge
				}
				rows = append(rows, detail)
			}
		}
		rows = append(rows, base)
		index++

	}
	frame := data.NewFrame(name)
	frame.RefID = refID
	for _, col := range cols {
		at := func(i int) any { return rows[i][col] }
		frame.Fields = append(frame.Fields, modelTableField(col, len(rows), at))
	}
	return frame, nil
}

// Grafana's legacy table conversion recognizes these string spellings.
var modelNumericText = regexp.MustCompile(`(?i)^(-?([0-9]*\.?[0-9]+|[0-9]+\.?[0-9]*)(e[-+]?[0-9]+)?|nan)$`)

func modelTextValue(s string) any {
	switch s {
	case "true", "TRUE", "True":
		return true
	case "false", "FALSE", "False":
		return false
	}
	trimmed := strings.TrimSpace(s)
	if modelNumericText.MatchString(trimmed) {
		if v, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return v
		}
	}
	return s
}

func modelTableField(name string, n int, at func(int) any) *data.Field {
	namedTime := strings.EqualFold(name, "date") || strings.EqualFold(name, "time")
	dateColumn := namedTime || name == "lastUpdatedTime" || name == "createdTime" || name == "startTime" || name == "endTime"
	kind := data.FieldTypeUnknown
	var stringSource bool
	normalize := func(i int) any {
		v := at(i)
		if s, ok := v.(string); ok {
			return modelTextValue(s)
		}
		return v
	}
	for i := 0; i < n; i++ {
		v := at(i)
		if v == nil {
			continue
		}
		_, isText := v.(string)
		var next data.FieldType
		if dateColumn {
			if _, ok := parseTableDateValue(v); ok {
				next = data.FieldTypeNullableTime
			} else {
				next = data.FieldTypeJSON
			}
		} else {
			switch normalize(i).(type) {
			case int, json.Number, float64:
				next = data.FieldTypeNullableFloat64
			case bool:
				next = data.FieldTypeNullableBool
			case string:
				next = data.FieldTypeNullableString
			default:
				next = data.FieldTypeJSON
			}
		}
		if kind != data.FieldTypeUnknown && (kind != next || (!dateColumn && stringSource != isText)) {
			kind = data.FieldTypeJSON
			break
		}
		kind, stringSource = next, isText
	}
	switch kind {
	case data.FieldTypeUnknown:
		if namedTime {
			return newNullableTimeField(name, n, at)
		}
	case data.FieldTypeNullableTime:
		return newNullableTimeField(name, n, at)
	case data.FieldTypeNullableFloat64:
		return newNullableFloatField(name, n, normalize)
	case data.FieldTypeNullableBool:
		return newNullableBoolField(name, n, normalize)
	case data.FieldTypeNullableString:
		return newNullableStringField(name, n, at, activityCellText)
	}
	// JSON vectors preserve original cell values when a column has multiple types.
	values := make([]json.RawMessage, n)
	for i := range values {
		values[i], _ = json.Marshal(at(i))
	}
	return data.NewField(name, nil, values)
}
