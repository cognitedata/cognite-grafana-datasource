# CDF datapoint wire schema

The Go bindings in this directory come from Cognite's [upstream time-series schemas on master](https://github.com/cognitedata/protobuf-files/tree/master/v1/timeseries). The [upstream revision](upstream-revision.txt) records the exact commit used to generate the checked-in bindings. The upstream [Apache-2.0 license](LICENSE) accompanies them.

Normal builds use the committed Go files. To refresh them on macOS or Linux, install Git, Go, and protoc **33.2**, then run `sh scripts/generate-protobuf.sh` from the repository root. The [regeneration script](../../../scripts/generate-protobuf.sh) fetches the current upstream master into a temporary checkout, reads both schemas from that checkout, and generates bindings with protoc-gen-go **v1.36.12**. Review the upstream changes, license, and conversion tests when committing updated bindings and their revision.

`/timeseries/data/list` and `/timeseries/data/latest` accept JSON request bodies with `Accept: application/protobuf` and return DataPointListResponse. `/timeseries/synthetic/query` returns JSON and has no compatible response message in this schema. All three support gzip response negotiation. The codec accepts an explicitly declared JSON response without a second network request; it never treats malformed protobuf as JSON.

The handwritten conversion lives in `../datapoints.go`. It preserves proto3 scalar defaults, optional presence, numeric/string/state variants, null datapoints, identifiers, units and cursors. It normalizes non-finite doubles to null for the existing frame pipeline and does not serialize protobuf back through JSON.

Aggregate decoding retains the timestamp and requested aggregates, including a requested scalar whose wire value defaults to zero. Per-series aggregate selections override the request-wide selection. Before expanding a protobuf envelope, the decoder checks a response-wide budget of 100,000 datapoints and 200,000 other repeated messages (series and state entries). The JSON compatibility path requires a single envelope with an `items` array; an empty array represents a successful empty response.
