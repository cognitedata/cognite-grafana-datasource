#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
# Generated sources are committed; normal builds do not require protoc.
if [ "$(protoc --version)" != "libprotoc 33.2" ]; then
  echo "Install protoc 33.2 before regenerating the datapoint bindings." >&2
  exit 1
fi
generator_dir=$(mktemp -d)
trap 'rm -rf "$generator_dir"' EXIT HUP INT TERM
GOBIN="$generator_dir" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
PATH="$generator_dir:$PATH" protoc -I pkg/cdf/proto \
  --go_out=paths=source_relative:pkg/cdf/proto \
  --go_opt=Mdata_points.proto=github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto \
  --go_opt=Mdata_point_list_response.proto=github.com/cognitedata/cognite-grafana-datasource/pkg/cdf/proto \
  data_points.proto data_point_list_response.proto
