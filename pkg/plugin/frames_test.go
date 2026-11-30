package plugin

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
)

// Construct the entire expected frame independently, including field types and metadata.
func expectedPointFrame(name string, ms []int64, value *data.Field, config data.FieldConfig) *data.Frame {
	times := make([]time.Time, len(ms))
	for i, t := range ms {
		times[i] = time.UnixMilli(t).UTC()
	}
	value.Config = &config
	frame := data.NewFrame(name, data.NewField("Time", nil, times), value)
	frame.RefID = "A"
	return frame
}

func checkPointFrames(t *testing.T, opts datapointFrameOptions, points []map[string]any, want data.Frames) {
	t.Helper()
	got, err := buildDatapointFrames("A", points, opts)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("frames differ: got %+v, want %+v, error %v", got, want, err)
	}
}

func TestNumericAndStringDatapointFrames(t *testing.T) {
	v := float64(2)
	frame := expectedPointFrame("quality", []int64{1000, 2000}, data.NewField("Value", nil, []*float64{&v, nil}), data.FieldConfig{DisplayNameFromDS: "quality", Unit: "ms"})
	frame.Meta = &data.FrameMeta{Notices: []data.Notice{{Severity: data.NoticeSeverityWarning, Text: datapointsLimitWarning}, {Severity: data.NoticeSeverityWarning, Text: "partial"}}}
	checkPointFrames(t, datapointFrameOptions{Label: "quality", Aggregate: "durationGood", Granularity: "1s", StartMS: 1500, EndMS: 2000, Limit: 4}, []map[string]any{
		{"timestamp": 500}, {"timestamp": 1000, "durationGood": 2, "error": "partial"}, {"timestamp": 2000, "error": "partial"}, {"timestamp": 2001},
	}, data.Frames{frame})

	text := ""
	frame = expectedPointFrame("mode :state", []int64{42, 43}, data.NewField("mode :state", nil, []*string{&text, nil}), data.FieldConfig{DisplayNameFromDS: "mode :state"})
	checkPointFrames(t, datapointFrameOptions{Label: "mode {{state}}", Kind: "string", Latest: true, Aggregate: "count"}, []map[string]any{{"timestamp": 42, "value": ""}, {"timestamp": 43}}, data.Frames{frame})
}

func TestStateDatapointFrames(t *testing.T) {
	zero, one := float64(0), float64(1)
	states := []StateSetEntry{{NumericValue: 0, StringValue: "off"}, {NumericValue: 1, StringValue: "on"}}
	cfg := data.FieldConfig{DisplayNameFromDS: "mode", Mappings: data.ValueMappings{data.ValueMapper{"0": {Text: "off", Index: 0}, "1": {Text: "on", Index: 1}}}}
	opts := datapointFrameOptions{Label: "mode", Kind: "state", States: states, EndMS: 9}
	frame := expectedPointFrame("mode", []int64{1, 2}, data.NewField("Value", nil, []*float64{&one, nil}), cfg)
	checkPointFrames(t, opts, []map[string]any{{"timestamp": 1, "stringValue": "on"}, {"timestamp": 2}}, data.Frames{frame})
	opts.Aggregate = "interpolation"
	unknown := "unknown"
	frame = expectedPointFrame("mode", []int64{1}, data.NewField("mode", nil, []*string{&unknown}), data.FieldConfig{DisplayNameFromDS: "mode"})
	checkPointFrames(t, opts, []map[string]any{{"timestamp": 1, "interpolation": map[string]any{"stringValue": unknown}}}, data.Frames{frame})

	points := []map[string]any{
		{"timestamp": 1, "stateAggregates": []any{map[string]any{"numericValue": 1, "stateDuration": 1}, map[string]any{"numericValue": 0, "stateDuration": 1}}},
		{"timestamp": 2}, {"timestamp": 3, "stateAggregates": []any{map[string]any{"numericValue": 1, "stateDuration": 1}}},
	}
	opts.Aggregate = "dominantState"
	frame = expectedPointFrame("mode", []int64{1, 2, 3}, data.NewField("Value", nil, []*float64{&zero, nil, &one}), cfg)
	checkPointFrames(t, opts, points, data.Frames{frame})
	opts.Label = "mode {{state}}"
	opts.Aggregate = "stateDuration"
	var want data.Frames
	for _, state := range []string{"off", "on"} {
		name := "mode " + state
		last := &zero
		if state == "on" {
			last = &one
		}
		want = append(want, expectedPointFrame(name, []int64{1, 3}, data.NewField("Value", data.Labels{"state": state}, []*float64{&one, last}), data.FieldConfig{DisplayNameFromDS: name, Unit: "ms"}))
	}
	checkPointFrames(t, opts, points, want)
}

func TestDatapointFrameErrorsAndEmptyNotice(t *testing.T) {
	if _, err := buildDatapointFrames("A", []map[string]any{{"value": 2}}, datapointFrameOptions{Latest: true}); err == nil {
		t.Fatal("missing timestamp accepted")
	}
	frame := data.NewFrame("")
	frame.RefID = "A"
	frame.Meta = &data.FrameMeta{Notices: []data.Notice{{Severity: data.NoticeSeverityWarning, Text: "partial"}}}
	checkPointFrames(t, datapointFrameOptions{Kind: "state", Aggregate: "stateCount"}, []map[string]any{{"timestamp": 0, "error": "partial"}}, data.Frames{frame})
}

func TestNumericAggregateFallback(t *testing.T) {
	v := float64(12)
	frame := expectedPointFrame("sensor", []int64{1, 2}, data.NewField("Value", nil, []*float64{&v, nil}), data.FieldConfig{DisplayNameFromDS: "sensor"})
	checkPointFrames(t, datapointFrameOptions{Label: "sensor", Aggregate: "average", EndMS: 2}, []map[string]any{
		{"timestamp": 1, "value": 12}, {"timestamp": 2, "value": 12, "average": nil},
	}, data.Frames{frame})
}

func TestStateBucketUsesFirstCountAndSkipsNaNCodes(t *testing.T) {
	v := float64(3)
	frame := expectedPointFrame("run", []int64{2}, data.NewField("Value", data.Labels{"state": "run"}, []*float64{&v}), data.FieldConfig{DisplayNameFromDS: "run"})
	checkPointFrames(t, datapointFrameOptions{Kind: "state", Label: "{{state}}", Aggregate: "stateCount", EndMS: 2}, []map[string]any{
		{"timestamp": 1, "stateAggregates": []any{map[string]any{"numericValue": math.NaN()}}},
		{"timestamp": 2, "stateAggregates": []any{map[string]any{"numericValue": 1, "stateCount": 3}, map[string]any{"numericValue": 1, "stateCount": 9, "stringValue": "run"}}},
	}, data.Frames{frame})
}
