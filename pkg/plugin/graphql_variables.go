package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

type variableOption struct {
	Text  string `json:"text"`
	Value string `json:"value"`
}

func (d *Datasource) queryGraphQLVariable(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	var input struct {
		QueryType    string `json:"queryType"`
		GraphQLQuery string `json:"graphqlQuery"`
		DataModel    View   `json:"dataModel"`
		ValueType    struct {
			Value string `json:"value"`
		} `json:"valueType"`
		DisplayField string `json:"displayField"`
	}
	badRequest := func(message string) error {
		return sendJSONResource(sender, http.StatusBadRequest, map[string]string{"message": message})
	}
	if err := json.Unmarshal(req.Body, &input); err != nil {
		return badRequest("Invalid variables query payload")
	}
	if input.QueryType != "graphql" {
		return badRequest("Only GraphQL dashboard variables support backend execution")
	}
	options := []variableOption{}
	if input.GraphQLQuery != "" && input.DataModel.Space != "" && input.DataModel.ExternalID != "" && input.DataModel.Version != "" {
		if err := validateReadOnlyGraphQL(input.GraphQLQuery); err != nil {
			return badRequest(err.Error())
		}
		if d.configErr != nil {
			return badRequest(d.configErr.Error())
		}
		var response struct {
			Data   json.RawMessage
			Errors json.RawMessage
		}
		auth := req.GetHTTPHeader(backend.OAuthIdentityTokenHeaderName)
		err := d.client.Do(ctx, auth, http.MethodPost, modelGraphQLPath(input.DataModel), nil, map[string]string{"query": input.GraphQLQuery}, &response)
		if err != nil {
			return sendErrorResource(sender, err)
		}
		if len(response.Errors) > 0 && string(response.Errors) != "null" {
			return badRequest("GraphQL variable query failed: " + formatGraphqlErrorsPayload(response.Errors))
		}
		if len(response.Data) > 0 {
			value, err := decodeOrderedJSON(response.Data)
			if err != nil {
				return sendErrorResource(sender, err)
			}
			options = graphQLVariableOptions(value, cmp.Or(input.ValueType.Value, "name"), input.DisplayField)
		}
	}
	return sendJSONResource(sender, http.StatusOK, map[string][]variableOption{"items": options})
}

func graphQLVariableOptions(data any, field, display string) []variableOption {
	options := []variableOption{}
	root, ok := data.(*orderedObj)
	if !ok {
		return options
	}
	fieldPath := strings.Split(field, ".")
	displayPath := strings.Split(display, ".")
	for _, key := range root.Keys {
		value := root.Values[key]
		if value == nil {
			continue
		}
		// Variables use the first non-null root, even if its result has no rows.
		if obj, ok := value.(*orderedObj); ok {
			_, items := obj.Values["items"].([]any)
			_, edges := obj.Values["edges"].([]any)
			if !items && !edges {
				break
			}
		}
		for row := range relatedObjects(value) {
			result := variableValue(row, fieldPath)
			if result != "" {
				var text string
				if display != "" {
					v, _ := modelLabelPath(row, displayPath)
					text = variableScalar(v)
				}
				options = append(options, variableOption{cmp.Or(text, result), result})
			}
		}
		break
	}
	return options
}

func variableValue(row *orderedObj, field []string) string {
	if len(field) == 1 && field[0] == "__instanceId" {
		return variableRef(row)
	}
	selected, _ := modelLabelPath(row, field)
	switch v := selected.(type) {
	case []any:
		return ""
	case *orderedObj:
		return variableRef(v)
	default:
		return cmp.Or(variableScalar(v), variableScalar(row.Values["id"]), variableScalar(row.Values["externalId"]))
	}
}

func variableScalar(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return modelNumberText(v)
	default:
		return ""
	}
}

// ECMAScript trim includes BOM and excludes the Unicode NEXT LINE character.
func trimInstanceRefPart(value string) string {
	return strings.TrimFunc(value, func(r rune) bool { return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r)) })
}

func variableRef(row *orderedObj) string {
	own := func(obj *orderedObj) *orderedObj {
		space := trimInstanceRefPart(stringProp(obj.Values["space"]))
		id := trimInstanceRefPart(stringProp(obj.Values["externalId"]))
		if space == "" || id == "" {
			return nil
		}
		return &orderedObj{Keys: []string{"space", "externalId"}, Values: map[string]any{"space": space, "externalId": id}}
	}
	ref := own(row)
	if ref == nil {
		for _, value := range row.Values {
			if child, ok := value.(*orderedObj); ok {
				if candidate := own(child); candidate != nil {
					if ref != nil {
						return ""
					}
					ref = candidate
				}
			}
		}
	}
	if ref == nil {
		return ""
	}
	return activityCellText(ref)
}

func formatGraphqlErrorsPayload(raw json.RawMessage) string {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw)
	}
	var entries []any
	if arr, ok := parsed.([]any); ok {
		entries = arr
	} else {
		entries = []any{parsed}
	}
	var messages []string
	for _, entry := range entries {
		switch v := entry.(type) {
		case string:
			if v != "" {
				messages = append(messages, v)
			}
		case map[string]any:
			if msg, ok := v["message"].(string); ok && msg != "" {
				messages = append(messages, msg)
			}
		}
	}
	if len(messages) > 0 {
		return strings.Join(messages, "; ")
	}
	return string(raw)
}
