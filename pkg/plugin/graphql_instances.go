package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

type modelInstancesQuery struct {
	View
	QueryType string `json:"queryType"`
	Query     string `json:"graphQlQuery"`
}

func (d *Datasource) queryModelInstances(ctx context.Context, auth, refID string, model *modelInstancesQuery) backend.DataResponse {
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
			frame, err := modelTableFrame(name, refID, rows)
			if err != nil {
				return backend.ErrDataResponse(http.StatusRequestEntityTooLarge, err.Error())
			}
			return backend.DataResponse{Frames: data.Frames{frame}}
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
	addColumn := func(k string) {
		if !seen[k] {
			seen[k] = true
			cols = append(cols, k)
		}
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
		base := map[string]any{indexCol: index}
		if obj != nil {
			for _, key := range obj.Keys {
				v := obj.Values[key]
				detail := map[string]any{indexCol: index, keyCol: key}
				switch child := v.(type) {
				case *orderedObj:
					for _, k := range child.Keys {
						addColumn(k)
						detail[k] = child.Values[k]
					}
				case []any:
					for i, element := range child {
						k := strconv.Itoa(i)
						addColumn(k)
						detail[k] = element
					}
				default:
					addColumn(key)
					base[key] = v
					continue
				}
				addColumn(keyCol)
				rows = append(rows, detail)
			}
		}
		rows = append(rows, base)
		index++
		// A sparse JSON result can expand into a much larger rectangular frame.
		if len(rows) > 2_000_000/len(cols) {
			return nil, errors.New("GraphQL table exceeds two million cells; select fewer rows or fields")
		}
	}
	frame := data.NewFrame(name)
	frame.RefID = refID
	for _, col := range cols {
		at := func(i int) any { return rows[i][col] }
		var sample any
		for _, row := range rows {
			if row[col] != nil {
				sample = row[col]
				break
			}
		}
		frame.Fields = append(frame.Fields, modelTableField(col, len(rows), at, sample))
	}
	return frame, nil
}

func modelTableField(name string, n int, at func(int) any, sample any) *data.Field {
	switch name {
	case "lastUpdatedTime", "createdTime", "startTime", "endTime":
		if sample != nil {
			return newNullableTimeField(name, n, at)
		}
	}
	if strings.EqualFold(name, "date") || strings.EqualFold(name, "time") {
		return newNullableTimeField(name, n, at)
	}
	switch sample.(type) {
	case int, json.Number:
		return newNullableFloatField(name, n, at)
	case bool:
		return newNullableBoolField(name, n, at)
	case string:
		return newNullableStringField(name, n, at, activityCellText)
	default:
		values := make([]json.RawMessage, n)
		for i := range values {
			values[i], _ = json.Marshal(at(i))
		}
		return data.NewField(name, nil, values)
	}
}
