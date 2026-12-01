package cdf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"slices"
	"strconv"

	pb "github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type InstanceID struct {
	Space      string `json:"space"`
	ExternalID string `json:"externalId"`
}

type DatapointSeries struct {
	ID             int64            `json:"id"`
	ExternalID     string           `json:"externalId"`
	InstanceID     *InstanceID      `json:"instanceId,omitempty"`
	IsString       bool             `json:"isString"`
	IsStep         bool             `json:"isStep"`
	Unit           string           `json:"unit,omitempty"`
	UnitExternalID string           `json:"unitExternalId,omitempty"`
	NextCursor     string           `json:"nextCursor,omitempty"`
	Type           string           `json:"type,omitempty"`
	Datapoints     []map[string]any `json:"datapoints"`
}

type DatapointsResponse struct {
	Items []DatapointSeries `json:"items"`
}

// Both endpoints accept JSON queries and return the same protobuf envelope.
// Synthetic queries have a different, JSON-only response contract.
func (c *Client) Datapoints(ctx context.Context, auth, path string, body any) (DatapointsResponse, error) {
	var result DatapointsResponse
	if path != "/timeseries/data/list" && path != "/timeseries/data/latest" {
		return result, errors.New("Unsupported protobuf datapoint endpoint")
	}
	err := c.Do(ctx, auth, http.MethodPost, path, nil, body, &result)
	return result, err
}

// Aggregate defaults apply to all items unless overridden for that series.
type aggregateItem struct {
	ID         int64       `json:"id"`
	ExternalID string      `json:"externalId"`
	InstanceID *InstanceID `json:"instanceId"`
	Aggregates []string    `json:"aggregates"`
}
type aggregateSelection struct {
	Aggregates []string        `json:"aggregates"`
	Items      []aggregateItem `json:"items"`
}

// Match each response to the earliest unused request for that series. Omitted
// unknown items can shift positions, and repeated requests can select different aggregates.
type aggregateMatcher struct {
	aggregateSelection
	used        []bool
	firstUnused int
}

func (m *aggregateMatcher) take(item *pb.DataPointListItem) []string {
	for i := m.firstUnused; i < len(m.Items); i++ {
		q := m.Items[i]
		if m.used[i] {
			continue
		}
		matches := (q.ID != 0 && q.ID == item.Id) || (q.ExternalID != "" && q.ExternalID == item.ExternalId) ||
			(q.InstanceID != nil && item.InstanceId != nil && q.InstanceID.Space == item.InstanceId.Space && q.InstanceID.ExternalID == item.InstanceId.ExternalId)
		if !matches {
			continue
		}
		m.used[i] = true
		for m.firstUnused < len(m.used) && m.used[m.firstUnused] {
			m.firstUnused++
		}
		if q.Aggregates != nil {
			return q.Aggregates
		}
		break
	}
	return m.Aggregates
}

// Bound the expansion of compact repeated messages before protobuf allocates them.
// A CDF raw datapoint page can contain 100,000 points. Nested state entries and
// series envelopes have a separate budget so a full page fits.
const maxDecodedPoints = 100000

type wireBudget struct{ points, other int }

func (b *wireBudget) check(raw []byte, desc protoreflect.MessageDescriptor) error {
	for len(raw) > 0 {
		n, typ, tagLen := protowire.ConsumeTag(raw)
		if tagLen < 0 {
			return errors.New("CDF returned an invalid protobuf datapoint response")
		}
		raw = raw[tagLen:]
		field := desc.Fields().ByNumber(n)
		if typ == protowire.BytesType && field != nil && field.Kind() == protoreflect.MessageKind {
			child, size := protowire.ConsumeBytes(raw)
			if size < 0 {
				return errors.New("CDF returned an invalid protobuf datapoint response")
			}
			if field.Name() == "datapoints" {
				b.points++
			} else if field.IsList() {
				b.other++
			}
			if b.points > maxDecodedPoints || b.other > maxDecodedPoints*2 {
				return errors.New("CDF datapoint response exceeds the decoded point budget")
			}
			if err := b.check(child, field.Message()); err != nil {
				return err
			}
			raw = raw[size:]
		} else {
			size := protowire.ConsumeFieldValue(n, typ, raw)
			if size < 0 {
				return errors.New("CDF returned an invalid protobuf datapoint response")
			}
			raw = raw[size:]
		}
	}
	return nil
}

func (r *DatapointsResponse) decode(raw []byte, contentType string, selection aggregateSelection) error {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return errors.New("CDF returned an invalid datapoint content type")
	}
	switch media {
	case "application/json":
		// Honor an explicitly declared JSON response without retrying the request.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var result DatapointsResponse
		if err := decoder.Decode(&result); err != nil || result.Items == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			return errors.New("CDF returned an invalid JSON datapoint response")
		}
		*r = result
		return nil
	case "application/protobuf", "application/x-protobuf":
	default:
		return errors.New("CDF returned an unsupported datapoint content type")
	}
	var response pb.DataPointListResponse
	var budget wireBudget
	if err := budget.check(raw, response.ProtoReflect().Descriptor()); err != nil {
		return err
	}
	if err := (proto.UnmarshalOptions{RecursionLimit: 64, DiscardUnknown: true}).Unmarshal(raw, &response); err != nil {
		return errors.New("CDF returned an invalid protobuf datapoint response")
	}
	r.Items = make([]DatapointSeries, 0, len(response.Items))
	matcher := aggregateMatcher{aggregateSelection: selection, used: make([]bool, len(selection.Items))}
	for _, item := range response.Items {
		aggregates := matcher.take(item)
		series := DatapointSeries{ID: item.Id, ExternalID: item.ExternalId, IsString: item.IsString, IsStep: item.IsStep, Unit: item.Unit, UnitExternalID: item.UnitExternalId, NextCursor: item.NextCursor, Datapoints: []map[string]any{}}
		if item.InstanceId != nil {
			series.InstanceID = &InstanceID{Space: item.InstanceId.Space, ExternalID: item.InstanceId.ExternalId}
		}
		switch item.Type {
		case pb.TimeSeriesType_TIMESERIES_TYPE_NUMERIC:
			series.Type = "numeric"
		case pb.TimeSeriesType_TIMESERIES_TYPE_STRING:
			series.Type = "string"
		case pb.TimeSeriesType_TIMESERIES_TYPE_STATE:
			series.Type = "state"
		}
		message := item.ProtoReflect()
		variant := message.WhichOneof(message.Descriptor().Oneofs().ByName("datapointType"))
		if variant != nil {
			container := message.Get(variant).Message()
			points := container.Get(container.Descriptor().Fields().ByName("datapoints")).List()
			series.Datapoints = make([]map[string]any, points.Len())
			fields := pointsFieldDescriptors(container.Descriptor().Fields().ByName("datapoints").Message(), aggregates)
			for i := 0; i < points.Len(); i++ {
				series.Datapoints[i] = datapointObject(points.Get(i).Message(), fields)
			}
		}
		r.Items = append(r.Items, series)
	}
	return nil
}

func pointsFieldDescriptors(desc protoreflect.MessageDescriptor, names []string) []protoreflect.FieldDescriptor {
	aggregate := desc.Name() == "AggregateDatapoint" || desc.Name() == "StateAggregateDatapoint" || desc.Name() == "StringAggregateDatapoint"
	var selected []protoreflect.FieldDescriptor
	for i := 0; i < desc.Fields().Len(); i++ {
		field := desc.Fields().Get(i)
		name := field.JSONName()
		if !aggregate || name == "timestamp" || slices.Contains(names, name) || (name == "stateAggregates" && (slices.Contains(names, "stateCount") || slices.Contains(names, "stateTransitions") || slices.Contains(names, "stateDuration"))) {
			selected = append(selected, field)
		}
	}
	return selected
}

// Proto3 omits zero-valued scalar fields on the wire. Preserve those zeros,
// including epoch timestamps and state code 0, but respect optional presence.
// Convert directly to the existing frame model: no protobuf-to-JSON round trip.
func datapointObject(message protoreflect.Message, fields []protoreflect.FieldDescriptor) map[string]any {
	out := make(map[string]any, len(fields))
	for _, field := range fields {
		if field.HasPresence() && !message.Has(field) {
			continue
		}
		value := message.Get(field)
		name := field.JSONName()
		if field.IsList() {
			list := value.List()
			if list.Len() == 0 {
				continue
			}
			values := make([]any, list.Len())
			elementFields := pointsFieldDescriptors(field.Message(), nil)
			for j := 0; j < list.Len(); j++ {
				values[j] = datapointObject(list.Get(j).Message(), elementFields)
			}
			out[name] = values
			continue
		}
		switch field.Kind() {
		case protoreflect.MessageKind:
			out[name] = datapointObject(value.Message(), pointsFieldDescriptors(field.Message(), nil))
		case protoreflect.Int64Kind:
			out[name] = json.Number(strconv.FormatInt(value.Int(), 10))
		case protoreflect.DoubleKind:
			number := value.Float()
			if math.IsNaN(number) || math.IsInf(number, 0) {
				out[name] = nil
			} else {
				out[name] = number
			}
		case protoreflect.StringKind:
			out[name] = value.String()
		case protoreflect.BoolKind:
			out[name] = value.Bool()
		}
	}
	if null, ok := out["nullValue"].(bool); ok {
		if null {
			out["value"] = nil
		}
		delete(out, "nullValue")
	}
	return out
}
