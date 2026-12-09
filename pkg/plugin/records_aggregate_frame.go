package plugin

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
)

// Bucket values stay structured until grouping is complete. Their display text
// alone cannot distinguish a direct relation from a string with the same label.
type aggregateRow struct {
	keys    []any
	instant *time.Time
	metrics *orderedObj
}

func recordsAggregateFrames(raw *orderedObj, rq recordsAggregateQuery, plan *recordsAggregatePlan, units map[string]CogniteUnit, ref string) (data.Frames, error) {
	var labels []string
	histogram := false
	for _, b := range plan.Buckets {
		if b.Kind == "timeHistogram" {
			histogram = true
		} else {
			labels = append(labels, b.Property)
		}
	}
	keys := make([]any, len(labels))
	groups := map[string][]aggregateRow{}
	var order []string
	seenMetrics := map[string]bool{}
	var names []string
	var rows int
	remaining := 32 << 20
	var walk func(*orderedObj, int, int, *time.Time) error
	walk = func(node *orderedObj, depth, label int, instant *time.Time) error {
		if depth < len(plan.Buckets) {
			b := plan.Buckets[depth]
			bucket := recordObject(node, "bucket_"+strconv.Itoa(depth))
			if bucket != nil {
				field := "uniqueValueBuckets"
				if b.Kind == "timeHistogram" {
					field = "timeHistogramBuckets"
				}
				entries, _ := bucket.Values[field].([]any)
				for _, entry := range entries {
					item := recordObject(entry)
					if item == nil {
						continue
					}
					nextLabel, nextTime := label, instant
					if b.Kind == "timeHistogram" {
						nextTime = nil
						if t, ok := parseTableDateValue(item.Values["intervalStart"]); ok {
							nextTime = &t
						}
					} else {
						keys[label] = item.Values["value"]
						nextLabel++
					}
					if err := walk(recordObject(item, "aggregates"), depth+1, nextLabel, nextTime); err != nil {
						return err
					}
				}
				return nil
			}
		}
		rows++
		if node != nil {
			for _, name := range jsPropertyOrder(node.Keys) {
				if !strings.HasPrefix(name, "bucket_") && !seenMetrics[name] {
					names = append(names, name)
					seenMetrics[name] = true
				}
			}
		}
		if len(labels)+len(names)+1 > 2_000_000/rows {
			return errRecordFrameSize
		}
		group := ""
		if histogram {
			tuple := make([]any, len(labels))
			copy(tuple, keys[:label])
			for i, v := range tuple {
				if obj := recordObject(v); obj != nil {
					s, id := stringProp(obj.Values["space"]), stringProp(obj.Values["externalId"])
					if s != "" && id != "" {
						tuple[i] = []any{s, id}
					}
				}
			}
			encoded := jsTextBuffer{remaining: remaining}
			writeActivityJSON(&encoded, tuple)
			if encoded.exceeded {
				return errRecordFrameSize
			}
			remaining = encoded.remaining
			group = encoded.String()
		}
		if _, ok := groups[group]; !ok {
			if len(order) >= 10000 {
				return errRecordFrameSize
			}
			order = append(order, group)
		}
		groups[group] = append(groups[group], aggregateRow{append([]any(nil), keys[:label]...), instant, node})
		return nil
	}
	if err := walk(recordObject(raw, "aggregates"), 0, 0, nil); err != nil {
		return nil, err
	}
	if rows == 0 {
		f := data.NewFrame("")
		f.RefID = ref
		return data.Frames{f}, nil
	}
	types := recordObject(raw, "typing", rq.View.Space, rq.View.ExternalID+"/"+rq.View.Version)
	defs := map[string]recordMetric{}
	for _, m := range plan.Metrics {
		defs[m.Name] = m
	}
	var frames data.Frames
	for _, group := range order {
		rr := groups[group]
		f := data.NewFrame("aggregates")
		f.RefID = ref
		var fieldLabels data.Labels
		labelBytes := 0
		display := ""
		if histogram {
			var parts []string
			if len(labels) > 0 {
				fieldLabels = data.Labels{}
			}
			for i, k := range labels {
				s := ""
				if i < len(rr[0].keys) && rr[0].keys[i] != nil {
					s = recordStringCell(rr[0].keys[i])
				}
				parts = append(parts, s)
				fieldLabels[k] = s
			}
			for k, v := range fieldLabels {
				labelBytes += len(k) + len(v)
			}
			display = strings.Join(parts, " · ")
			if display != "" {
				f.Name = display
			}
			sort.SliceStable(rr, func(i, j int) bool {
				var a, b int64
				if rr[i].instant != nil {
					a = rr[i].instant.UnixMilli()
				}
				if rr[j].instant != nil {
					b = rr[j].instant.UnixMilli()
				}
				return a < b
			})
			timestamps := make([]*time.Time, len(rr))
			for i, r := range rr {
				timestamps[i] = r.instant
			}
			f.Fields = append(f.Fields, data.NewField("time", nil, timestamps))
		} else {
			for i, k := range labels {
				values := make([]*string, len(rr))
				for j, r := range rr {
					if i < len(r.keys) {
						s := ""
						if r.keys[i] != nil {
							s = recordStringCell(r.keys[i])
						}
						remaining -= len(s)
						if remaining < 0 {
							return nil, errRecordFrameSize
						}
						values[j] = &s
					}
				}
				f.Fields = append(f.Fields, data.NewField(k, nil, values))
			}
		}
		for _, name := range names {
			m := defs[name]
			typ := recordObject(types, m.Property, "type")
			timestamp := (m.Function == "min" || m.Function == "max") && (m.Property == "createdTime" || m.Property == "lastUpdatedTime" || (typ != nil && typ.Values["type"] == "timestamp"))
			title := name
			if u := recordObject(typ, "unit"); u != nil && !rq.HideUnitSuffix && m.Function != "count" {
				title = withUnitSuffix(title, stringProp(u.Values["externalId"]), units)
			}
			remaining -= len(display) + len(title) + labelBytes
			if remaining < 0 {
				return nil, errRecordFrameSize
			}
			at := func(i int) any {
				obj := recordObject(rr[i].metrics, name)
				if obj == nil {
					return nil
				}
				for _, key := range []string{"avg", "min", "max", "sum", "count"} {
					switch v := obj.Values[key].(type) {
					case string:
						if timestamp {
							return v
						}
						return nil
					case json.Number:
						if !timestamp {
							return v
						}
						return nil
					}
				}
				return nil
			}
			var field *data.Field
			if timestamp {
				field = newNullableTimeField(title, len(rr), at)
			} else {
				field = newNullableFloatField(title, len(rr), at)
			}
			if histogram {
				field.Labels = fieldLabels
				dn := title
				if display != "" {
					dn = display + " · " + title
				}
				field.Config = &data.FieldConfig{DisplayNameFromDS: dn}
			}
			f.Fields = append(f.Fields, field)
		}
		frames = append(frames, f)
	}
	return frames, nil
}
