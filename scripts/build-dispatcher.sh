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
  bash "$root/scripts/install-gitleaks.sh" "$stage/scanner-$arch" "$arch"
  mv "$stage/scanner-$arch/gitleaks" "$stage/gitleaks-$arch"
done
for name in GITLEAKS_LICENSE GITLEAKS_VERSION; do
  cmp "$stage/scanner-amd64/$name" "$stage/scanner-arm64/$name"
  cp "$stage/scanner-amd64/$name" "$stage/$name"
done
members=(agent-dispatcher-amd64 agent-dispatcher-arm64 gitleaks-amd64 gitleaks-arm64 GITLEAKS_LICENSE GITLEAKS_VERSION)
(cd "$stage" && sha256sum "${members[@]}" > SHA256SUMS)
mkdir -p "$out"
for name in "${members[@]}" SHA256SUMS; do
  mv -f "$stage/$name" "$out/$name"
done
(cd "$out" && sha256sum --check --strict SHA256SUMS)
