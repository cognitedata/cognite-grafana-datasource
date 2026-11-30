package cdf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"net/http"
	"strconv"

	pb "github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto"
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

func (r *DatapointsResponse) decode(raw []byte, contentType string) error {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return errors.New("CDF returned an invalid datapoint content type")
	}
	switch media {
	case "application/json":
		// Honor an explicitly declared JSON response without retrying the request.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(r); err != nil {
			return errors.New("CDF returned an invalid JSON datapoint response")
		}
		return nil
	case "application/protobuf", "application/x-protobuf":
	default:
		return errors.New("CDF returned an unsupported datapoint content type")
	}
	var response pb.DataPointListResponse
	if err := (proto.UnmarshalOptions{RecursionLimit: 64}).Unmarshal(raw, &response); err != nil {
		return errors.New("CDF returned an invalid protobuf datapoint response")
	}
	r.Items = make([]DatapointSeries, 0, len(response.Items))
	for _, item := range response.Items {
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
			for i := 0; i < points.Len(); i++ {
				series.Datapoints[i] = datapointObject(points.Get(i).Message())
			}
		}
		r.Items = append(r.Items, series)
	}
	return nil
}

// Proto3 omits zero-valued scalar fields on the wire. Preserve those zeros,
// including epoch timestamps and state code 0, but respect optional presence.
// Convert directly to the existing frame model: no protobuf-to-JSON round trip.
func datapointObject(message protoreflect.Message) map[string]any {
	fields := message.Descriptor().Fields()
	out := make(map[string]any, fields.Len())
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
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
			for j := 0; j < list.Len(); j++ {
				values[j] = datapointObject(list.Get(j).Message())
			}
			out[name] = values
			continue
		}
		switch field.Kind() {
		case protoreflect.MessageKind:
			out[name] = datapointObject(value.Message())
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
