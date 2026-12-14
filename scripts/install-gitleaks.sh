#!/usr/bin/env bash
# Install the fixed Gitleaks version the Dispatcher expects, using the normal Go
# module mechanism. Integrity is verified by the Go checksum database; no
# hand-maintained hash or downloaded binary is involved. The version has a
# single source: gitleaksVersion in the Dispatcher's secretscan.go.
set -Eeuo pipefail
[[ $# -eq 1 && $1 == /* ]] || { echo "Usage: bash $0 ABSOLUTE_INSTALL_DIR" >&2; exit 2; }
dest=$1
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source_file="$root/src/agent-dev/dispatcher-go/cmd/agent-dispatcher/secretscan.go"
version=$(sed -n 's/^[[:space:]]*gitleaksVersion = "\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)"$/\1/p' "$source_file")
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Cannot determine the pinned Gitleaks version" >&2; exit 1; }
(umask 077 && mkdir -p "$dest")
env -u GOFLAGS -u GONOSUMDB -u GONOSUMCHECK -u GOINSECURE -u GOPRIVATE -u GONOPROXY \
  GOENV=off GOTOOLCHAIN=local GOBIN="$dest" GOSUMDB=sum.golang.org CGO_ENABLED=0 \
  go install -ldflags "-X=github.com/zricethezav/gitleaks/v8/version.Version=v$version" \
    "github.com/zricethezav/gitleaks/v8@v$version"
reported=$("$dest/gitleaks" version)
[[ ${reported#v} == "$version" ]] || { echo "Installed Gitleaks does not report the pinned version" >&2; exit 1; }
echo "Installed Gitleaks $version at $dest/gitleaks"
