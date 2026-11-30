# CDF datapoint wire schema

These two schema files are unmodified copies from Cognite's Apache-2.0-licensed [protobuf-files](https://github.com/cognitedata/protobuf-files) repository, directory `v1/timeseries`, at commit `fc6b85a6d443b992143142ae4243579c005db15c`. LICENSE is retained alongside the schemas. Only response definitions are included; this datasource does not ingest datapoints.

Generated Go files are committed so ordinary builds need no protobuf compiler. Regenerate on macOS or Linux with Go, protoc **33.2** and `sh scripts/generate-protobuf.sh` from the repository root. The script installs protoc-gen-go **v1.36.12** into an isolated temporary directory. Go package mappings are compiler options, keeping upstream schemas unchanged. Update the schema revision, compiler/runtime pins, generated files and conversion tests together when upgrading.

`/timeseries/data/list` and `/timeseries/data/latest` accept JSON request bodies with `Accept: application/protobuf` and return DataPointListResponse. `/timeseries/synthetic/query` returns JSON and has no compatible response message in this schema. All three support gzip response negotiation. The codec accepts an explicitly declared JSON response without a second network request; it never treats malformed protobuf as JSON.

The handwritten conversion lives in `../datapoints.go`. It preserves proto3 scalar defaults, optional presence, numeric/string/state variants, null datapoints, identifiers, units and cursors. It normalizes non-finite doubles to null for the existing frame pipeline and does not serialize protobuf back through JSON.

Aggregate decoding retains the timestamp and requested aggregates, including a requested scalar whose wire value defaults to zero. Per-series aggregate selections override the request-wide selection. Before expanding a protobuf envelope, the decoder checks a response-wide budget of 100,000 datapoints and 200,000 other repeated messages (series and state entries). The JSON compatibility path requires a single envelope with an `items` array; an empty array represents a successful empty response.
