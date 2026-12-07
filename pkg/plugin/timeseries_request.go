package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

// seriesTarget contains the saved target fields needed to plan one CDM series.
type seriesTarget struct {
	Series struct {
		View
		InstanceID *InstanceID `json:"instanceId"`
		TargetUnit string      `json:"targetUnit"`
	} `json:"cogniteTimeSeries"`
	Aggregation string          `json:"aggregation"`
	Granularity string          `json:"granularity"`
	Latest      bool            `json:"latestValue"`
	TimeZone    string          `json:"timeZone"`
	GapFill     json.RawMessage `json:"gapFill"`
}

type seriesDatapointPlan struct {
	Path    string
	Body    seriesDatapointRequest
	Warning string
}

type seriesDatapointRequest struct {
	Items       []seriesDatapointItem `json:"items"`
	Start       *int64                `json:"start,omitempty"`
	End         *int64                `json:"end,omitempty"`
	Limit       int                   `json:"limit,omitempty"`
	Aggregates  []string              `json:"aggregates,omitempty"`
	Granularity string                `json:"granularity,omitempty"`
	TimeZone    string                `json:"timeZone,omitempty"`
}

type seriesDatapointItem struct {
	InstanceID *InstanceID `json:"instanceId,omitempty"`
	ExternalID string      `json:"externalId,omitempty"`
	Before     *int64      `json:"before,omitempty"`
	TargetUnit string      `json:"targetUnit,omitempty"`
	Fill       *seriesFill `json:"fill,omitempty"`
}

type seriesFill struct {
	Limit string `json:"limit"`
}

// A missing selection is a valid empty query. A partly specified ID cannot be sent to CDF.
func planSeriesDatapoints(q backend.DataQuery, target seriesTarget, kind string) (*seriesDatapointPlan, error) {
	id := target.Series.InstanceID
	if id == nil {
		return nil, nil
	}
	if id.Space == "" || id.ExternalID == "" {
		return nil, errors.New("Time series instance space and external ID are required")
	}
	plan, err := planDatapoints(q, target, kind)
	if err != nil {
		return nil, err
	}
	return plan.forSeries(id, ""), nil
}

// Bind a fresh request item so concurrent series can share the query plan.
func (plan seriesDatapointPlan) forSeries(id *InstanceID, externalID string) *seriesDatapointPlan {
	item := plan.Body.Items[0]
	item.InstanceID, item.ExternalID = id, externalID
	if id == nil {
		item.TargetUnit = ""
	}
	plan.Body.Items = []seriesDatapointItem{item}
	return &plan
}

func planDatapoints(q backend.DataQuery, target seriesTarget, kind string) (*seriesDatapointPlan, error) {
	plan := &seriesDatapointPlan{Path: "/timeseries/data/list", Body: seriesDatapointRequest{Items: []seriesDatapointItem{{}}}}
	item := &plan.Body.Items[0]
	end := q.TimeRange.To.UnixMilli()
	if target.Latest {
		plan.Path = "/timeseries/data/latest"
		item.Before = &end
		return plan, nil
	}
	if kind != "state" && kind != "string" {
		kind = "numeric"
	}
	start := q.TimeRange.From.UnixMilli()
	plan.Body.Start, plan.Body.End = &start, &end
	if kind == "numeric" {
		item.TargetUnit = target.Series.TargetUnit
	}
	if target.Aggregation == "" || target.Aggregation == "none" {
		plan.Body.Limit = 100000
		return plan, nil
	}
	if err := validateSeriesAggregate(kind, target.Aggregation); err != nil {
		return nil, err
	}
	aggregate := target.Aggregation
	if aggregate == "dominantState" {
		aggregate = "stateDuration"
	}
	plan.Body.Aggregates = []string{aggregate}
	plan.Body.Limit = 10000
	plan.Body.Granularity = resolveDatapointsGranularity(target.Granularity, q.Interval.Milliseconds())
	zone := strings.TrimSpace(target.TimeZone)
	switch {
	case strings.EqualFold(zone, "utc"):
		plan.Body.TimeZone = "UTC"
	case strings.EqualFold(zone, "browser"):
		return nil, errors.New("Resolve the browser time zone to an IANA time zone before requesting aggregates")
	default:
		plan.Body.TimeZone = zone
	}
	fill, warning := resolveFillLimit(parseGapFillConfig(target.GapFill), plan.Body.Granularity, target.Aggregation)
	if fill != "" {
		item.Fill = &seriesFill{Limit: fill}
	}
	plan.Warning = warning
	return plan, nil
}

// Keep names and ordering aligned with the editor's aggregate choices in src/cdf/aggregates.ts.
var seriesAggregateNames = map[string]string{
	"average": "Average", "max": "Max", "min": "Min", "count": "Count", "sum": "Sum",
	"interpolation": "Interpolation", "stepInterpolation": "Step Interpolation",
	"continuousVariance": "Continuous Variance", "discreteVariance": "Discrete Variance", "totalVariation": "Total Variation",
	"dominantState": "Most time in state", "stateDuration": "State duration", "stateCount": "State count", "stateTransitions": "State transitions",
	"countGood": "Count (good)", "countUncertain": "Count (uncertain)", "countBad": "Count (bad)",
	"durationGood": "Duration (good)", "durationUncertain": "Duration (uncertain)", "durationBad": "Duration (bad)",
}

var seriesAggregates = map[string][]string{
	"numeric": {"average", "max", "min", "count", "sum", "interpolation", "stepInterpolation", "continuousVariance", "discreteVariance", "totalVariation"},
	"string":  {"interpolation", "count"},
	"state":   {"interpolation", "dominantState", "stateDuration", "stateCount", "stateTransitions", "count"},
}
var seriesStatusAggregates = []string{"countGood", "countUncertain", "countBad", "durationGood", "durationUncertain", "durationBad"}

func validateSeriesAggregate(kind, aggregate string) error {
	choices := seriesAggregates[kind]
	if slices.Contains(choices, aggregate) || slices.Contains(seriesStatusAggregates, aggregate) {
		return nil
	}
	var labels []string
	for _, key := range slices.Concat(choices, seriesStatusAggregates) {
		labels = append(labels, seriesAggregateNames[key])
	}
	label := seriesAggregateNames[aggregate]
	if label == "" {
		label = aggregate
	}
	return fmt.Errorf("%s is not available for %s time series. Choose None (raw data points) or one of: %s.", label, kind, strings.Join(labels, ", "))
}
