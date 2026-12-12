#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
feature="$root/src/agent-dev"
module="$feature/dispatcher-go"
out="$feature/dispatcher-bin"
version=$(jq -er '.version | select(test("^[0-9]+[.][0-9]+[.][0-9]+$"))' "$feature/devcontainer-feature.json")
export GOTOOLCHAIN=local CGO_ENABLED=0
expected=$(awk '$1 == "go" {print "go" $2}' "$module/go.mod")
[[ $(go env GOVERSION) == "$expected" ]] || { echo "Expected $expected to build Dispatcher" >&2; exit 1; }
stage=$(mktemp -d "$feature/.dispatcher-build.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
for arch in amd64 arm64; do
  (cd "$module" && GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=$version" -o "$stage/agent-dispatcher-$arch" ./cmd/agent-dispatcher)
  file "$stage/agent-dispatcher-$arch"
  wc -c "$stage/agent-dispatcher-$arch"
done
(cd "$stage" && sha256sum agent-dispatcher-amd64 agent-dispatcher-arm64 > SHA256SUMS)
mkdir -p "$out"
for name in agent-dispatcher-amd64 agent-dispatcher-arm64 SHA256SUMS; do
  mv -f "$stage/$name" "$out/$name"
done
(cd "$out" && sha256sum --check --strict SHA256SUMS)
