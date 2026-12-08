package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

type recordMetric struct {
	Name     string `json:"name"`
	Function string `json:"function"`
	Property string `json:"property"`
}
type recordBucket struct {
	Kind     string           `json:"kind"`
	Property string           `json:"property"`
	Interval string           `json:"interval"`
	Size     recordBucketSize `json:"size"`
}

// Provisioned dashboards may store the numeric size as a string.
type recordBucketSize float64

func (size *recordBucketSize) UnmarshalJSON(raw []byte) error {
	value := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		value = trimJSSpace(value)
	}
	n, _ := finiteRecordNumber(value)
	*size = recordBucketSize(n)
	return nil
}

type recordsAggregateQuery struct {
	recordsQueryPayload
	Metrics []recordMetric `json:"metrics"`
	Buckets []recordBucket `json:"buckets"`
}

// Keep the accepted definitions in request order so the frame converter uses the
// same metric names and bucket indexes that were sent to CDF.
type recordsAggregatePlan struct {
	Body     map[string]any
	Metrics  []recordMetric
	Buckets  []recordBucket
	Warnings []string
}

func metricNameIssue(name string, definitions map[string]any) string {
	switch {
	case name == "":
		return "name is required"
	case strings.ContainsAny(name, ".[]>"):
		return "name cannot contain . [ ] or >"
	case name == "_count" || name == "_bucket_count":
		return fmt.Sprintf("%q is reserved by the api", name)
	case name == "__proto__":
		return `"__proto__" is a reserved metric name`
	case strings.HasPrefix(name, "bucket_"):
		return `"bucket_" is a reserved prefix`
	case definitions[name] != nil:
		return "names must be unique"
	}
	return ""
}

func (plan *recordsAggregatePlan) metricTree(metrics []recordMetric, paths *recordPaths) (map[string]any, error) {
	tree := map[string]any{}
	for _, metric := range metrics {
		name := trimJSSpace(metric.Name)
		issue := metricNameIssue(name, tree)
		args := map[string]any{}
		if issue == "" {
			switch metric.Function {
			case "count":
			case "avg", "sum", "min", "max":
				if metric.Property != "" {
					path, err := paths.property(metric.Property)
					if err != nil {
						return nil, err
					}
					args["property"] = path
					break
				}
				fallthrough
			default:
				issue = metric.Function + " requires a property"
			}
		}
		if issue != "" {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("Metric \"%s\" was skipped: %s.", metric.Name, issue))
			continue
		}
		metric.Name = name
		plan.Metrics = append(plan.Metrics, metric)
		tree[name] = map[string]any{metric.Function: args}
	}
	if len(tree) == 0 {
		plan.Metrics = []recordMetric{{Name: "count", Function: "count"}}
		tree["count"] = map[string]any{"count": map[string]any{}}
	}
	return tree, nil
}

var recordsFixedInterval = regexp.MustCompile(`^([0-9]+)(ms|s|m|h|d|w|M|y)$`)

func recordsHistogramInterval(raw string, span, points int64) (string, string) {
	raw = trimJSSpace(raw)
	if factor, auto := autoStepFactor(raw); auto {
		return autoBucketInterval(span, points, 10000, factor), ""
	}
	reason := fmt.Sprintf("Interval \"%s\" is not a valid fixed interval.", raw)
	if m := recordsFixedInterval.FindStringSubmatch(raw); m != nil {
		amount, _ := strconv.ParseFloat(m[1], 64)
		unit := m[2]
		if amount > 0 && !math.IsInf(amount, 0) {
			switch unit {
			case "w":
				amount *= 7
				unit = "d"
			case "M":
				amount *= 30
				unit = "d"
			case "y":
				amount *= 365
				unit = "d"
			}
			// Above the safe integer range a decimal interval can change during conversion.
			if amount <= (1<<53)-1 {
				return strconv.FormatInt(int64(amount), 10) + unit, ""
			}
		} else if amount == 0 {
			reason = fmt.Sprintf("Interval \"%s\" must be greater than zero.", raw)
		}
	}
	interval := autoBucketInterval(span, points, 10000, 1)
	return interval, reason + " Using " + interval + " (auto) instead."
}

func planRecordsAggregate(q recordsAggregateQuery, window *recordTimeWindow, dashboard recordTimeWindow, maxDataPoints int64) (*recordsAggregatePlan, error) {
	if q.View == nil {
		return nil, errors.New("Select a record view first.")
	}
	plan := &recordsAggregatePlan{}
	paths := recordPaths{space: q.View.Space, viewKey: q.View.ExternalID + "/" + q.View.Version, remaining: maxQueryPayloadBytes}
	tree, err := plan.metricTree(q.Metrics, &paths)
	if err != nil {
		return nil, err
	}
	for _, bucket := range q.Buckets {
		if bucket.Property != "" {
			plan.Buckets = append(plan.Buckets, bucket)
		}
	}
	// Each level expands into three nested JSON objects.
	if len(plan.Buckets) > (10000-10)/3 {
		return nil, errors.New("Records aggregate exceeds the JSON nesting limit")
	}
	body := map[string]any{"includeTyping": true}
	var filters []map[string]any
	filter, err := buildRecordsFilter(q.recordsQueryPayload, &paths)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		filters = append(filters, filter)
	}
	bounds := dashboard
	if window != nil {
		bounds = *window
		body["lastUpdatedTime"] = window
	}
	for i := len(plan.Buckets) - 1; i >= 0; i-- {
		bucket := plan.Buckets[i]
		path, err := paths.property(bucket.Property)
		if err != nil {
			return nil, err
		}
		args := map[string]any{"property": path, "aggregates": tree}
		kind := "uniqueValues"
		if bucket.Kind == "timeHistogram" {
			kind = bucket.Kind
			interval, warning := recordsHistogramInterval(bucket.Interval, bounds.Lte-bounds.Gte, maxDataPoints)
			args["fixedInterval"] = interval
			if warning != "" {
				plan.Warnings = append(plan.Warnings, warning)
			}
			if window != nil {
				axis, err := paths.property(bucket.Property)
				if err != nil {
					return nil, err
				}
				filters = append(filters, map[string]any{"range": map[string]any{"property": axis, "gte": formatEpochISO(window.Gte), "lte": formatEpochISO(window.Lte)}})
			}
		} else {
			size := 10
			if bucket.Size >= 1 {
				size = int(min(bucket.Size, 10000))
			}
			args["size"] = size
		}
		tree = map[string]any{fmt.Sprintf("bucket_%d", i): map[string]any{kind: args}}
	}
	body["aggregates"] = tree
	if len(filters) == 1 {
		body["filter"] = filters[0]
	} else if len(filters) > 1 {
		body["filter"] = map[string]any{"and": filters}
	}
	units, err := buildRecordsTargetUnits(q.recordsQueryPayload, &paths)
	if err != nil {
		return nil, err
	}
	if units != nil {
		body["targetUnits"] = units
	}
	if err := checkRecordsRequestSize(body); err != nil {
		return nil, err
	}
	plan.Body = body
	return plan, nil
}
