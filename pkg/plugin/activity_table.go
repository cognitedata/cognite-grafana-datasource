package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

var (
	legacyActivityColumns    = []string{"externalId", "description", "startTime", "endTime"}
	activityInstanceMetaCols = []string{"space", "externalId", "createdTime", "lastUpdatedTime"}
	activityKnownTimeFields  = map[string]bool{
		"startTime":          true,
		"endTime":            true,
		"scheduledStartTime": true,
		"scheduledEndTime":   true,
		"createdTime":        true,
		"lastUpdatedTime":    true,
	}
)

type activitySortProp struct {
	Property string `json:"property"`
	Order    string `json:"order"`
}

type activityAssetRef struct {
	Space      string  `json:"space"`
	ExternalID string  `json:"externalId"`
	Name       *string `json:"name,omitempty"`
}

type activityTabConfig struct {
	Space        string `json:"space"`
	ExternalID   string `json:"externalId"`
	Version      string `json:"version"`
	ResourceType string `json:"resourceType"`

	AssetInstances []activityAssetRef `json:"assetInstances"`
	ActiveOnly     *bool              `json:"activeOnly,omitempty"`
	Columns        []string           `json:"columns"`
	Sort           []activitySortProp `json:"sort,omitempty"`
}

func activityResourceMapping(resourceType string) (filterProp string, colName string) {
	switch resourceType {
	case "CogniteAsset":
		return "assets", "asset"
	case "CogniteEquipment":
		return "equipment", "equipment"
	case "CogniteTimeSeries":
		return "timeSeries", "timeSeries"
	default:
		return "assets", "Instance"
	}
}

func (d *Datasource) cogniteActivityTab(ctx context.Context, auth string, q backend.DataQuery, cfg *activityTabConfig) (data.Frames, error) {
	if cfg == nil {
		return nil, nil
	}
	if len(cfg.AssetInstances) == 0 {
		return nil, nil
	}
	if cfg.Space == "" {
		cfg.Space = "cdf_cdm"
	}
	if cfg.ExternalID == "" {
		cfg.ExternalID = "CogniteActivity"
	}
	if cfg.Version == "" {
		cfg.Version = "v1"
	}

	filterProp, resColName := activityResourceMapping(cfg.ResourceType)
	filterValues := make([]map[string]any, 0, len(cfg.AssetInstances))
	selectedNames := make(map[InstanceID]string, len(cfg.AssetInstances))
	for _, ref := range cfg.AssetInstances {
		if ref.Space == "" || ref.ExternalID == "" {
			continue
		}
		filterValues = append(filterValues, map[string]any{
			"space":      ref.Space,
			"externalId": ref.ExternalID,
		})
		display := ref.ExternalID
		if ref.Name != nil {
			display = *ref.Name
		}
		selectedNames[InstanceID{ref.Space, ref.ExternalID}] = display
	}
	if len(filterValues) == 0 {
		return nil, nil
	}

	viewKey := cfg.ExternalID + "/" + cfg.Version
	listBody := map[string]any{
		"instanceType": "node",
		"limit":        1000,
		"sources": dmsViewSources(View{
			Space:      cfg.Space,
			ExternalID: cfg.ExternalID,
			Version:    cfg.Version,
		}),
		"filter": map[string]any{
			"in": map[string]any{
				"property": []string{cfg.Space, viewKey, filterProp},
				"values":   filterValues,
			},
		},
	}

	// Fetch instances and view definition concurrently.
	var (
		rawInstances []orderedActivityRecord
		instErr      error
		viewDef      *orderedViewDef
		viewErr      error
		wg           sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		rawInstances, instErr = d.fetchOrderedActivityInstances(ctx, auth, listBody, cfg.Space, viewKey)
	}()
	go func() {
		defer wg.Done()
		viewDef, viewErr = d.fetchOrderedDMSView(ctx, auth, View{
			Space:      cfg.Space,
			ExternalID: cfg.ExternalID,
			Version:    cfg.Version,
		})
	}()
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	if instErr != nil {
		return nil, instErr
	}

	var warnings []string
	if viewErr != nil {
		warnings = appendUniqueWarning(warnings, "Couldn't read the activity view, so its column order and time formats aren't used: "+viewErr.Error())
		viewDef = nil
	}

	activeOnly := true
	if cfg.ActiveOnly != nil {
		activeOnly = *cfg.ActiveOnly
	}
	rangeStart := q.TimeRange.From.UTC()
	rangeEnd := q.TimeRange.To.UTC()

	filtered := make([]orderedActivityRecord, 0, len(rawInstances))
	for _, rec := range rawInstances {
		if activeOnly {
			startT, hasStart := parseTableDateValue(rec.Props["startTime"])
			if !hasStart || startT.After(rangeEnd) {
				continue
			}
			if endRaw, ok := rec.Props["endTime"]; ok && endRaw != nil && endRaw != "" {
				if endT, hasEnd := parseTableDateValue(endRaw); !hasEnd || endT.Before(rangeStart) {
					continue
				}
			}
		}
		filtered = append(filtered, rec)
	}

	if len(cfg.Sort) > 0 {
		sortActivities(filtered, cfg.Sort)
	}

	cols := resolveActivityColumns(cfg.Columns, viewDef, filtered)
	frame := buildActivityDataFrame(filtered, cols, viewDef, filterProp, resColName, selectedNames, q.RefID)
	return attachWarningsToFrames(q.RefID, data.Frames{frame}, warnings), nil
}

type orderedActivityRecord struct {
	Props        map[string]any
	ViewPropKeys []string // JSON order of view properties (excluding system metadata)
}

func isRelationRefObject(v any) bool {
	m, ok := orderedToPlainMap(v).(map[string]any)
	if !ok || m == nil {
		return false
	}
	space := stringProp(m["space"])
	extID := stringProp(m["externalId"])
	if space == "" || extID == "" {
		return false
	}
	for k := range m {
		if k != "space" && k != "externalId" {
			return false
		}
	}
	return true
}

func isFallbackRelationValue(v any) bool {
	if v == nil {
		return false
	}
	if arr, ok := v.([]any); ok {
		if len(arr) == 0 {
			// Empty list omitted from fallback so unused direct-relation arrays don't leak into columns.
			return true
		}
		for _, elem := range arr {
			if !isRelationRefObject(elem) {
				return false
			}
		}
		return true
	}
	return isRelationRefObject(v)
}

func resolveActivityColumns(rawCols []string, viewDef *orderedViewDef, records []orderedActivityRecord) []string {
	if rawCols == nil {
		out := make([]string, len(legacyActivityColumns))
		copy(out, legacyActivityColumns)
		return out
	}
	if len(rawCols) == 0 {
		return nil
	}
	hasWildcard := false
	for _, c := range rawCols {
		if c == "*" {
			hasWildcard = true
			break
		}
	}
	if !hasWildcard {
		return rawCols
	}

	seen := make(map[string]bool)
	var cols []string
	addCol := func(c string) {
		if c != "" && !seen[c] {
			seen[c] = true
			cols = append(cols, c)
		}
	}

	if viewDef != nil && viewDef.Properties != nil {
		for _, name := range viewDef.PropertyNames {
			kind := activityPropertyType(viewDef, name)
			if kind == "" || kind == "direct" {
				continue
			}
			addCol(name)
		}
	} else {
		for _, rec := range records {
			for _, k := range rec.ViewPropKeys {
				if k == "version" || slices.Contains(activityInstanceMetaCols, k) || rec.Props[k] == nil || isFallbackRelationValue(rec.Props[k]) {
					continue
				}
				addCol(k)
			}
		}
	}
	for _, metaCol := range activityInstanceMetaCols {
		addCol(metaCol)
	}
	return cols
}

func sortActivities(records []orderedActivityRecord, sortProps []activitySortProp) {
	sort.SliceStable(records, func(i, j int) bool {
		for _, sp := range sortProps {
			a := records[i].Props[sp.Property]
			b := records[j].Props[sp.Property]
			if a == nil && b == nil {
				continue
			}
			if a == nil {
				return false
			}
			if b == nil {
				return true
			}
			cmp := compareActivityValues(a, b)
			if cmp == 0 {
				continue
			}
			if strings.EqualFold(sp.Order, "desc") {
				return cmp > 0
			}
			return cmp < 0
		}
		return false
	})
}

func compareActivityValues(a, b any) int {
	if fa, okA := number(a); okA {
		if fb, okB := number(b); okB {
			if fa < fb {
				return -1
			}
			if fa > fb {
				return 1
			}
			return 0
		}
	}
	if ba, okA := a.(bool); okA {
		if bb, okB := b.(bool); okB {
			if ba == bb {
				return 0
			}
			if !ba {
				return -1
			}
			return 1
		}
	}
	sa := activityCellText(a)
	sb := activityCellText(b)
	return slices.Compare(utf16.Encode([]rune(sa)), utf16.Encode([]rune(sb)))
}

func activityPropertyType(view *orderedViewDef, col string) string {
	if view == nil {
		return ""
	}
	prop, _ := view.Properties[col].(map[string]any)
	typ, _ := prop["type"].(map[string]any)
	return stringProp(typ["type"])
}
func parseTableDateValue(v any) (time.Time, bool) {
	if n, ok := number(v); ok {
		return time.UnixMilli(int64(n)).UTC(), true
	}
	ms, ok := parseUTCInstantMs(stringProp(v))
	return time.UnixMilli(ms).UTC(), ok
}

func buildActivityDataFrame(
	records []orderedActivityRecord,
	cols []string,
	viewDef *orderedViewDef,
	filterProp string,
	resColName string,
	selectedNames map[InstanceID]string,
	refID string,
) *data.Frame {
	frame := data.NewFrame("CogniteActivities")
	frame.RefID = refID

	for _, col := range cols {
		var sample any
		for _, row := range records {
			if row.Props[col] != nil {
				sample = row.Props[col]
				break
			}
		}
		at := func(i int) any { return records[i].Props[col] }
		typ := activityPropertyType(viewDef, col)
		var field *data.Field
		switch sample.(type) {
		case nil:
			field = newNullableStringField(col, len(records), at, activityCellText)
		case bool:
			field = newNullableBoolField(col, len(records), at)
		default:
			_, numeric := number(sample)
			_, text := sample.(string)
			if (activityKnownTimeFields[col] && (text || numeric)) || (text && (typ == "timestamp" || typ == "date")) {
				field = newNullableTimeField(col, len(records), at)
			} else if numeric {
				field = newNullableFloatField(col, len(records), at)
			} else {
				field = newNullableStringField(col, len(records), at, activityCellText)
			}
		}
		frame.Fields = append(frame.Fields, field)
	}
	// Trailing matched resource column (nullable string, joined by ", ").
	resVals := make([]*string, len(records))
	for i, r := range records {
		names := matchedActivityResourceNames(r.Props[filterProp], selectedNames)
		if joined := strings.Join(names, ", "); joined != "" {
			resVals[i] = &joined
		}
	}
	frame.Fields = append(frame.Fields, data.NewField(resColName, nil, resVals))
	return frame
}

func matchedActivityResourceNames(raw any, selectedNames map[InstanceID]string) []string {
	if raw == nil {
		return nil
	}
	var refs []any
	switch tv := raw.(type) {
	case []any:
		refs = tv
	case map[string]any, *orderedObj:
		refs = []any{tv}
	default:
		return nil
	}

	var names []string
	for _, ref := range refs {
		m, ok := orderedToPlainMap(ref).(map[string]any)
		if !ok || m == nil {
			continue
		}
		space := stringProp(m["space"])
		extID := stringProp(m["externalId"])
		if display, ok := selectedNames[InstanceID{space, extID}]; ok {
			names = append(names, display)
		}
	}
	return names
}

func (d *Datasource) fetchOrderedActivityInstances(ctx context.Context, auth string, body map[string]any, viewSpace, viewKey string) ([]orderedActivityRecord, error) {
	type instance struct {
		Space           string                                `json:"space"`
		ExternalID      string                                `json:"externalId"`
		CreatedTime     *int64                                `json:"createdTime"`
		LastUpdatedTime *int64                                `json:"lastUpdatedTime"`
		Version         *int64                                `json:"version"`
		Properties      map[string]map[string]json.RawMessage `json:"properties"`
	}
	items, err := cdf.FetchItems[instance](ctx, d.client, auth, http.MethodPost, "/models/instances/list", nil, body)
	if err != nil {
		return nil, err
	}
	rows := make([]orderedActivityRecord, 0, len(items))
	for _, item := range items {
		props := map[string]any{"space": item.Space, "externalId": item.ExternalID}
		if item.CreatedTime != nil {
			props["createdTime"] = *item.CreatedTime
		}
		if item.LastUpdatedTime != nil {
			props["lastUpdatedTime"] = *item.LastUpdatedTime
		}
		if item.Version != nil {
			props["version"] = *item.Version
		}
		var keys []string
		if raw := item.Properties[viewSpace][viewKey]; len(raw) > 0 {
			value, err := decodeOrderedJSON(raw)
			if err != nil {
				return nil, err
			}
			if obj, ok := value.(*orderedObj); ok {
				// The frontend materializes the common activity fields before spreading the view properties.
				common := []string{"name", "description", "startTime", "endTime", "scheduledStartTime", "scheduledEndTime", "type"}
				for _, k := range common {
					if _, exists := obj.Values[k]; exists {
						keys = append(keys, k)
					}
				}
				for _, k := range obj.Keys {
					if !slices.Contains(common, k) {
						keys = append(keys, k)
					}
					props[k] = obj.Values[k]
				}
			}
		}
		rows = append(rows, orderedActivityRecord{props, keys})
	}
	return rows, nil
}
