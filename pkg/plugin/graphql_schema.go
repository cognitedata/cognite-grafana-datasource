package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/vektah/gqlparser/v2/ast"
)

// The CDF model schema can expose a series directly or through a connection.
// Keys identify response fields, so preserve aliases and first-selection order.
const timeSeriesRootKey = "_root"

type gqlTypeRef struct {
	Name   string      `json:"name"`
	OfType *gqlTypeRef `json:"ofType"`
}

type gqlSchemaType struct {
	Name       string `json:"name"`
	Interfaces []struct {
		Name string `json:"name"`
	} `json:"interfaces"`
	Fields []struct {
		Name string     `json:"name"`
		Type gqlTypeRef `json:"type"`
	} `json:"fields"`
}

type gqlSchema struct {
	QueryType struct {
		Name string `json:"name"`
	} `json:"queryType"`
	Types []gqlSchemaType `json:"types"`
}

const modelSchemaQuery = `query ModelSchema {
  __schema {
    queryType { name }
    types {
      name interfaces { name }
      fields(includeDeprecated: true) {
        name type { name ofType { name ofType { name ofType { name ofType { name ofType { name ofType { name ofType { name } } } } } } } }
      }
    }
  }
}`

func modelGraphQLPath(model View) string {
	return "/userapis/spaces/" + url.PathEscape(model.Space) + "/datamodels/" + url.PathEscape(model.ExternalID) + "/versions/" + url.PathEscape(model.Version) + "/graphql"
}

func (d *Datasource) fetchModelSchema(ctx context.Context, auth string, model View) (*gqlSchema, error) {
	key := d.client.CacheKey(auth, "graphql_schema", model.Space, model.ExternalID, model.Version)
	return cdf.GetOrLoadJSON(ctx, d.cache, key, metadataTTL, func(ctx context.Context) (*gqlSchema, error) {
		var response struct {
			Data struct {
				Schema *gqlSchema `json:"__schema"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		err := d.client.Do(ctx, auth, http.MethodPost, modelGraphQLPath(model), nil, map[string]string{"query": modelSchemaQuery}, &response)
		if err != nil {
			return nil, err
		}
		if len(response.Errors) > 0 || response.Data.Schema == nil || response.Data.Schema.QueryType.Name == "" {
			return nil, errors.New("CDF did not return a usable GraphQL query schema")
		}
		return response.Data.Schema, nil
	})
}

type gqlSelectedField struct {
	name, key, parent string
	children          []gqlSelectedField
}

// Directive conditions use the operation default only when the caller omitted the variable.
func includeModelSelection(selection ast.Selection, defaults ast.VariableDefinitionList, variables map[string]any) (bool, error) {
	var directives ast.DirectiveList
	switch n := selection.(type) {
	case *ast.Field:
		directives = n.Directives
	case *ast.InlineFragment:
		directives = n.Directives
	case *ast.FragmentSpread:
		directives = n.Directives
	}
	include := true
	for _, directive := range directives {
		if directive.Name != "skip" && directive.Name != "include" {
			continue
		}
		arg := directive.Arguments.ForName("if")
		if arg == nil {
			return false, errors.New("GraphQL conditional directive requires an if argument")
		}
		value := arg.Value
		var condition bool
		if value.Kind == ast.Variable {
			supplied, exists := variables[value.Raw]
			if exists {
				var ok bool
				condition, ok = supplied.(bool)
				if !ok {
					return false, errors.New("GraphQL directive variable must be Boolean")
				}
			} else {
				def := defaults.ForName(value.Raw)
				if def == nil || def.DefaultValue == nil {
					return false, errors.New("Missing GraphQL directive variable")
				}
				value = def.DefaultValue
			}
		}
		if value.Kind != ast.Variable {
			if value.Kind != ast.BooleanValue {
				return false, errors.New("GraphQL directive condition must be Boolean")
			}
			condition = value.Raw == "true"
		}
		if (directive.Name == "skip" && condition) || (directive.Name == "include" && !condition) {
			include = false
		}
	}
	return include, nil
}

// Expand fragments with a separate budget: a small document can spread a fragment many times.
func firstModelField(query string, variables map[string]any) (gqlSelectedField, error) {
	doc, err := parseReadOnlyGraphQL(query)
	if err != nil {
		return gqlSelectedField{}, err
	}
	remaining := 10000
	fragments := make(map[string]*ast.FragmentDefinition, len(doc.Fragments))
	for _, f := range doc.Fragments {
		fragments[f.Name] = f
	}
	active := map[string]bool{}
	var expand func(ast.SelectionSet, string, int) ([]gqlSelectedField, error)
	expand = func(set ast.SelectionSet, parent string, depth int) ([]gqlSelectedField, error) {
		var fields []gqlSelectedField
		for _, s := range set {
			remaining--
			if remaining < 0 || depth > 64 {
				return nil, errors.New("GraphQL selection exceeds the expansion limit")
			}
			include, err := includeModelSelection(s, doc.Operations[0].VariableDefinitions, variables)
			if err != nil {
				return nil, err
			}
			if !include {
				continue
			}
			switch n := s.(type) {
			case *ast.Field:
				children, err := expand(n.SelectionSet, "", depth+1)
				if err != nil {
					return nil, err
				}
				fields = append(fields, gqlSelectedField{n.Name, n.Alias, parent, children})
			case *ast.InlineFragment:
				condition := n.TypeCondition
				if condition == "" {
					condition = parent
				}
				children, err := expand(n.SelectionSet, condition, depth+1)
				if err != nil {
					return nil, err
				}
				fields = append(fields, children...)
			case *ast.FragmentSpread:
				f := fragments[n.Name]
				if f == nil || active[n.Name] {
					return nil, errors.New("Unknown or cyclic GraphQL fragment")
				}
				active[n.Name] = true
				children, err := expand(f.SelectionSet, f.TypeCondition, depth+1)
				delete(active, n.Name)
				if err != nil {
					return nil, err
				}
				fields = append(fields, children...)
			}
		}
		return fields, nil
	}
	fields, err := expand(doc.Operations[0].SelectionSet, "", 0)
	if err != nil {
		return gqlSelectedField{}, err
	}
	if len(fields) == 0 {
		// A valid operation can skip every root field.
		return gqlSelectedField{}, nil
	}
	root, _ := modelFieldByKey(fields, fields[0].key)
	return root, nil
}

// GraphQL combines selections that share a response key, including fragment selections.
func modelFieldByKey(fields []gqlSelectedField, key string) (gqlSelectedField, bool) {
	var merged gqlSelectedField
	for _, field := range fields {
		if field.key != key {
			continue
		}
		if merged.key == "" {
			merged = field
			merged.children = nil
		}
		merged.children = append(merged.children, field.children...)
	}
	return merged, merged.key != ""
}

func (s *gqlSchema) seriesKeys(root gqlSelectedField) []string {
	types := make(map[string]gqlSchemaType, len(s.Types))
	for _, t := range s.Types {
		types[t.Name] = t
	}
	fieldType := func(parent, name string) string {
		for _, field := range types[parent].Fields {
			if field.Name != name {
				continue
			}
			for ref := &field.Type; ref != nil; ref = ref.OfType {
				if ref.Name != "" {
					return ref.Name
				}
			}
		}
		return ""
	}
	isSeries := func(name string) bool {
		if name == "CogniteTimeSeries" {
			return true
		}
		for _, iface := range types[name].Interfaces {
			if iface.Name == "CogniteTimeSeries" {
				return true
			}
		}
		return false
	}
	selectionType := func(parent string, sel gqlSelectedField) string {
		if sel.parent != "" {
			parent = sel.parent
		}
		return fieldType(parent, sel.name)
	}
	rowType := selectionType(s.QueryType.Name, root)
	row := root
	if items, ok := modelFieldByKey(root.children, "items"); ok {
		rowType, row = selectionType(rowType, items), items
	} else if edges, ok := modelFieldByKey(root.children, "edges"); ok {
		node, ok := modelFieldByKey(edges.children, "node")
		if !ok {
			return nil
		}
		rowType, row = selectionType(selectionType(rowType, edges), node), node
	}
	isSeriesKey := map[string]bool{}
	var keys []string
	if isSeries(rowType) {
		keys = append(keys, timeSeriesRootKey)
		isSeriesKey[timeSeriesRootKey] = true
	}
	for _, field := range row.children {
		name := selectionType(rowType, field)
		series := isSeries(name) || isSeries(fieldType(name, "items")) || isSeries(fieldType(fieldType(name, "edges"), "node"))
		previous, seen := isSeriesKey[field.key]
		if !seen {
			keys = append(keys, field.key)
		}
		// A response alias is safe for every row only if every active branch agrees.
		isSeriesKey[field.key] = series && (!seen || previous)
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return !isSeriesKey[key] })
	return keys
}
