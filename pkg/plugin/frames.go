package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
)

// StateValue represents a raw or interpolated state datapoint value.
type StateValue struct {
	HasNumeric   bool
	NumericValue float64
	HasString    bool
	StringValue  string
}

// StateAggregate mirrors one entry of a state bucket's stateAggregates array.
type StateAggregate struct {
	NumericValue     float64
	HasString        bool
	StringValue      string
	HasDuration      bool
	StateDuration    float64
	HasCount         bool
	StateCount       float64
	HasTransitions   bool
	StateTransitions float64
}

// StateBucket represents one bucket datapoint for state aggregates.
type StateBucket struct {
	Timestamp       int64
	StateAggregates []StateAggregate
}

var perStateAggregates = map[string]bool{
	"stateCount":       true,
	"stateTransitions": true,
	"stateDuration":    true,
}

func formatNumericCode(v float64) string {
	return renderLabelToken("", v, true)
}

func stringSeriesFrame(name string, timestamps []time.Time, values []*string) *data.Frame {
	label := withoutStateToken(name)
	valueField := data.NewField(label, nil, values)
	valueField.Config = &data.FieldConfig{DisplayNameFromDS: label}
	return data.NewFrame(label, data.NewField("Time", nil, timestamps), valueField)
}

func stateValueMappings(states []StateSetEntry) data.ValueMappings {
	mapper := make(data.ValueMapper, len(states))
	for i, s := range states {
		mapper[formatNumericCode(s.NumericValue)] = data.ValueMappingResult{
			Text:  s.StringValue,
			Index: i,
		}
	}
	return data.ValueMappings{mapper}
}

func stateValueFrame(name string, timestamps []time.Time, points []*StateValue, states []StateSetEntry) *data.Frame {
	label := withoutStateToken(name)
	if len(states) > 0 {
		codes := make(map[string]float64, len(states))
		for _, s := range states {
			codes[s.StringValue] = s.NumericValue
		}
		codeOf := func(st *StateValue) (float64, bool) {
			if st == nil {
				return 0, false
			}
			if st.HasNumeric {
				return st.NumericValue, true
			}
			if st.HasString {
				c, ok := codes[st.StringValue]
				return c, ok
			}
			return 0, false
		}
		allMapped := true
		for _, st := range points {
			if st != nil && st.HasString {
				if _, ok := codeOf(st); !ok {
					allMapped = false
					break
				}
			}
		}
		if allMapped {
			nums := make([]*float64, len(points))
			for i, st := range points {
				if c, ok := codeOf(st); ok {
					v := c
					nums[i] = &v
				}
			}
			valueField := data.NewField("Value", nil, nums)
			valueField.Config = &data.FieldConfig{
				DisplayNameFromDS: label,
				Mappings:          stateValueMappings(states),
			}
			return data.NewFrame(label, data.NewField("Time", nil, timestamps), valueField)
		}
	}

	texts := make([]*string, len(points))
	for i, st := range points {
		if st == nil {
			continue
		}
		if st.HasString {
			v := st.StringValue
			texts[i] = &v
		} else if st.HasNumeric {
			v := formatNumericCode(st.NumericValue)
			texts[i] = &v
		}
	}
	valueField := data.NewField(label, nil, texts)
	valueField.Config = &data.FieldConfig{DisplayNameFromDS: label}
	return data.NewFrame(label, data.NewField("Time", nil, timestamps), valueField)
}

func stateLabelForAgg(agg StateAggregate, states []StateSetEntry) string {
	if agg.HasString {
		return agg.StringValue
	}
	for _, s := range states {
		if s.NumericValue == agg.NumericValue {
			return s.StringValue
		}
	}
	return formatNumericCode(agg.NumericValue)
}

func perStateName(label, state string) string {
	if stateTokenRe.MatchString(label) {
		return stateTokenRe.ReplaceAllLiteralString(label, state)
	}
	return fmt.Sprintf("%s · %s", label, state)
}

func perStateFrames(label string, buckets []StateBucket, aggregate string, states []StateSetEntry) data.Frames {
	seen := make(map[float64]string)
	var reported []StateBucket
	for _, b := range buckets {
		if len(b.StateAggregates) == 0 {
			continue
		}
		reported = append(reported, b)
		for _, agg := range b.StateAggregates {
			seen[agg.NumericValue] = stateLabelForAgg(agg, states)
		}
	}

	codes := make([]float64, 0, len(seen))
	for code := range seen {
		codes = append(codes, code)
	}
	slices.Sort(codes)

	timestamps := make([]time.Time, len(reported))
	for i, b := range reported {
		timestamps[i] = time.UnixMilli(b.Timestamp).UTC()
	}

	frames := make(data.Frames, 0, len(codes))
	for _, code := range codes {
		stateLabel := seen[code]
		name := perStateName(label, stateLabel)
		vals := make([]*float64, len(reported))
		for i, b := range reported {
			var v float64
			for _, agg := range b.StateAggregates {
				if agg.NumericValue == code {
					switch aggregate {
					case "stateDuration":
						if agg.HasDuration {
							v = agg.StateDuration
						}
					case "stateCount":
						if agg.HasCount {
							v = agg.StateCount
						}
					case "stateTransitions":
						if agg.HasTransitions {
							v = agg.StateTransitions
						}
					}
					break
				}
			}
			valCopy := v
			vals[i] = &valCopy
		}
		valueField := data.NewField("Value", data.Labels{"state": stateLabel}, vals)
		cfg := &data.FieldConfig{DisplayNameFromDS: name}
		if aggregate == "stateDuration" {
			cfg.Unit = "ms"
		}
		valueField.Config = cfg
		frames = append(frames, data.NewFrame(name, data.NewField("Time", nil, timestamps), valueField))
	}
	return frames
}

func mostTimeInStateFrame(label string, buckets []StateBucket, states []StateSetEntry) *data.Frame {
	timestamps := make([]time.Time, len(buckets))
	points := make([]*StateValue, len(buckets))
	for i, b := range buckets {
		timestamps[i] = time.UnixMilli(b.Timestamp).UTC()
		var top *StateAggregate
		for j := range b.StateAggregates {
			agg := &b.StateAggregates[j]
			if agg.HasDuration && agg.StateDuration > 0 && (top == nil || agg.StateDuration > top.StateDuration || (agg.StateDuration == top.StateDuration && agg.NumericValue < top.NumericValue)) {
				top = agg
			}
		}
		if top == nil {
			continue
		}
		points[i] = &StateValue{
			HasNumeric:   true,
			NumericValue: top.NumericValue,
			HasString:    top.HasString,
			StringValue:  top.StringValue,
		}
	}
	return stateValueFrame(label, timestamps, points, states)
}

func parseStateValueFromAny(raw any) *StateValue {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	sv := &StateValue{}
	if n, ok := number(m["numericValue"]); ok && !math.IsNaN(n) {
		sv.HasNumeric = true
		sv.NumericValue = n
	}
	if s, ok := m["stringValue"].(string); ok {
		sv.HasString = true
		sv.StringValue = s
	}
	if !sv.HasNumeric && !sv.HasString {
		return nil
	}
	return sv
}

func parseStateBuckets(dps []map[string]any) ([]StateBucket, error) {
	buckets := make([]StateBucket, 0, len(dps))
	for _, dp := range dps {
		ts, ok := number(dp["timestamp"])
		if !ok {
			return nil, fmt.Errorf("CDF datapoint has no valid timestamp")
		}
		var aggs []StateAggregate
		if rawList, ok := dp["stateAggregates"].([]any); ok {
			aggs = make([]StateAggregate, 0, len(rawList))
			for _, entry := range rawList {
				m, ok := entry.(map[string]any)
				if !ok || m == nil {
					continue
				}
				code, ok := number(m["numericValue"])
				if !ok {
					continue
				}
				agg := StateAggregate{NumericValue: code}
				if s, ok := m["stringValue"].(string); ok {
					agg.HasString = true
					agg.StringValue = s
				}
				if d, ok := number(m["stateDuration"]); ok {
					agg.HasDuration = true
					agg.StateDuration = d
				}
				if c, ok := number(m["stateCount"]); ok {
					agg.HasCount = true
					agg.StateCount = c
				}
				if tr, ok := number(m["stateTransitions"]); ok {
					agg.HasTransitions = true
					agg.StateTransitions = tr
				}
				aggs = append(aggs, agg)
			}
		}
		buckets = append(buckets, StateBucket{
			Timestamp:       int64(ts),
			StateAggregates: aggs,
		})
	}
	return buckets, nil
}

func stateFramesFor(label string, dps []map[string]any, aggregate string, states []StateSetEntry) (data.Frames, bool, error) {
	if aggregate == "dominantState" {
		buckets, err := parseStateBuckets(dps)
		if err != nil {
			return nil, true, err
		}
		return data.Frames{mostTimeInStateFrame(label, buckets, states)}, true, nil
	}
	if aggregate == "" || aggregate == "none" || aggregate == "interpolation" {
		timestamps := make([]time.Time, len(dps))
		points := make([]*StateValue, len(dps))
		for i, dp := range dps {
			ts, _ := number(dp["timestamp"]) // validated before frame conversion
			timestamps[i] = time.UnixMilli(int64(ts)).UTC()
			var value any = dp
			if aggregate == "interpolation" {
				value = dp[aggregate]
			}
			points[i] = parseStateValueFromAny(value)
		}
		return data.Frames{stateValueFrame(label, timestamps, points, states)}, true, nil
	}
	if perStateAggregates[aggregate] {
		buckets, err := parseStateBuckets(dps)
		if err != nil {
			return nil, true, err
		}
		return perStateFrames(label, buckets, aggregate, states), true, nil
	}
	return nil, false, nil
}

func appendUniqueWarning(dst []string, msg string) []string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return dst
	}
	if slices.Contains(dst, msg) {
		return dst
	}
	return append(dst, msg)
}

func attachWarningsToFrames(refID string, frames data.Frames, warnings []string) data.Frames {
	for _, frame := range frames {
		frame.RefID = refID
	}
	var unique []string
	for _, w := range warnings {
		unique = appendUniqueWarning(unique, w)
	}
	if len(unique) == 0 {
		return frames
	}
	notices := make([]data.Notice, 0, len(unique))
	for _, w := range unique {
		notices = append(notices, data.Notice{
			Severity: data.NoticeSeverityWarning,
			Text:     w,
		})
	}
	if len(frames) == 0 {
		empty := data.NewFrame("")
		empty.RefID = refID
		empty.Meta = &data.FrameMeta{Notices: notices}
		return data.Frames{empty}
	}
	if frames[0].Meta == nil {
		frames[0].Meta = &data.FrameMeta{}
	}
	frames[0].Meta.Notices = append(frames[0].Meta.Notices, notices...)
	return frames
}

const datapointsLimitWarning = "You have reached the data points limit, and some data points may not be displayed.\n" +
	"Try increasing the granularity, or choose a shorter time range."

type datapointFrameOptions struct {
	Label, Kind, Aggregate, Granularity string
	States                              []StateSetEntry
	Latest                              bool
	StartMS, EndMS                      int64
	Limit                               int
}

// buildDatapointFrames converts one CDF series. Apply response limits before trimming
// aggregate buckets to the dashboard time range.
func buildDatapointFrames(refID string, points []map[string]any, opts datapointFrameOptions) (data.Frames, error) {
	var warnings, calculationErrors []string
	if opts.Limit > 0 && len(points) >= opts.Limit {
		warnings = append(warnings, datapointsLimitWarning)
	}
	width, _ := granularityToMS(opts.Granularity)
	var dps []map[string]any
	var timestamps []time.Time
	for _, dp := range points {
		if msg, ok := dp["error"].(string); ok {
			calculationErrors = appendUniqueWarning(calculationErrors, msg)
		}
		ts, ok := number(dp["timestamp"])
		if !ok || math.IsNaN(ts) || math.IsInf(ts, 0) || ts != math.Trunc(ts) || ts >= math.Exp2(63) || ts < -math.Exp2(63) {
			return nil, fmt.Errorf("CDF datapoint has no valid timestamp")
		}
		t := int64(ts)
		if !opts.Latest && (t > opts.EndMS || (t < opts.StartMS && uint64(opts.StartMS)-uint64(t) >= uint64(width))) {
			continue
		}
		dps = append(dps, dp)
		timestamps = append(timestamps, time.UnixMilli(t).UTC())
	}
	if len(calculationErrors) > 0 {
		warnings = append(warnings, strings.Join(calculationErrors, "\n"))
	}
	agg := opts.Aggregate
	if opts.Latest {
		agg = ""
	}
	if opts.Kind == "state" {
		frames, handled, err := stateFramesFor(opts.Label, dps, agg, opts.States)
		if err != nil {
			return nil, err
		}
		if handled {
			return attachWarningsToFrames(refID, frames, warnings), nil
		}
	}
	key := agg
	if key == "" || key == "none" {
		key = "value"
	}
	if opts.Kind == "string" && (key == "value" || key == "interpolation" || key == "stepInterpolation") {
		values := make([]*string, len(dps))
		for i, dp := range dps {
			if v, ok := dp[key].(string); ok {
				values[i] = &v
			}
		}
		return attachWarningsToFrames(refID, data.Frames{stringSeriesFrame(opts.Label, timestamps, values)}, warnings), nil
	}
	values := make([]*float64, len(dps))
	for i, dp := range dps {
		if v, ok := number(dp[key]); ok {
			values[i] = &v
		}
	}
	label := withoutStateToken(opts.Label)
	field := data.NewField("Value", nil, values)
	field.Config = &data.FieldConfig{DisplayNameFromDS: label}
	if agg == "durationGood" || agg == "durationUncertain" || agg == "durationBad" {
		field.Config.Unit = "ms"
	}
	frame := data.NewFrame(label, data.NewField("Time", nil, timestamps), field)
	return attachWarningsToFrames(refID, data.Frames{frame}, warnings), nil
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
