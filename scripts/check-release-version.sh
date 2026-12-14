#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

FEATURE_METADATA="${FEATURE_METADATA:-src/agent-dev/devcontainer-feature.json}"
FEATURE_REPOSITORY="${FEATURE_REPOSITORY:-ghcr.io/vnzzzz/agentic-development-toolkit/agent-dev}"
GHCR_USERNAME="${GHCR_USERNAME:-${GITHUB_ACTOR:-}}"
GHCR_TOKEN="${GHCR_TOKEN:-}"
mode="${1:-check}"

fail() { echo "error: $1" >&2; exit 1; }
[[ $# -le 1 && ( $mode == check || $mode == verify ) ]] || fail "invalid release check mode"
[[ $FEATURE_REPOSITORY =~ ^ghcr\.io/[a-z0-9._-]+(/[a-z0-9._-]+)+$ ]] || fail "invalid Feature repository"
for name in jq oras; do
  command -v "$name" >/dev/null 2>&1 || fail "required release tool missing"
done
[[ -n $GHCR_USERNAME && -n $GHCR_TOKEN ]] || fail "GHCR authentication required"
version=$(jq -er '.version | select(type == "string" and test("^[0-9]+[.][0-9]+[.][0-9]+$"))' "$FEATURE_METADATA")
feature_ref="$FEATURE_REPOSITORY:$version"
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
config="$root/registry.json"

# Separate private registry configuration, no credential in argv or raw logs.
printf '%s' "$GHCR_TOKEN" | oras login --registry-config "$config" --username "$GHCR_USERNAME" --password-stdin ghcr.io >/dev/null 2>&1 ||
  fail "registry authentication failed"
unset GHCR_TOKEN

if [[ $mode == check ]]; then
  # The pinned ORAS tags command walks all pages and propagates lookup errors.
  # The package already exists; an empty or malformed list is indeterminate.
  oras repo tags --registry-config "$config" "$FEATURE_REPOSITORY" > "$root/tags" 2>/dev/null ||
    fail "registry tag lookup failed"
  [[ -s $root/tags ]] || fail "registry tag list empty"
  while IFS= read -r tag || [[ -n $tag ]]; do
    [[ $tag =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || fail "registry tag list malformed"
    [[ $tag != "$version" ]] || fail "Feature version is already published"
  done < "$root/tags"
  echo "Feature version $version is not published yet"
  exit 0
fi

# Only after publication: exact tag -> manifest digest -> exact layer bytes.
# Do not extract registry-controlled paths into the workspace.
source_sha=$(git rev-parse HEAD)
[[ $source_sha =~ ^[0-9a-f]{40}$ && $source_sha == "${GITHUB_SHA:-}" ]] || fail "release source commit mismatch"
git diff --quiet HEAD -- src/agent-dev || fail "release source changed"
feature_dir=$(dirname "$FEATURE_METADATA")
bin_dir="$feature_dir/dispatcher-bin"
(cd "$bin_dir" && sha256sum --check --strict --quiet SHA256SUMS) || fail "local binary checksum mismatch"

oras manifest fetch --registry-config "$config" --descriptor "$feature_ref" > "$root/descriptor.json" 2>/dev/null ||
  fail "published manifest resolution failed"
digest=$(jq -er '.digest | select(type == "string" and test("^sha256:[0-9a-f]{64}$"))' "$root/descriptor.json") ||
  fail "invalid manifest digest"
oras manifest fetch --registry-config "$config" --output "$root/manifest.json" "$FEATURE_REPOSITORY@$digest" >/dev/null 2>&1 ||
  fail "published manifest readback failed"
[[ "sha256:$(sha256sum "$root/manifest.json" | cut -d ' ' -f 1)" == "$digest" ]] || fail "manifest digest mismatch"
layer=$(jq -er '
  select(.schemaVersion == 2 and .config.mediaType == "application/vnd.devcontainers")
  | .layers | select(length == 1) | .[0]
  | select(.mediaType == "application/vnd.devcontainers.layer.v1+tar")
  | .digest | select(type == "string" and test("^sha256:[0-9a-f]{64}$"))
' "$root/manifest.json") || fail "unexpected Feature manifest"
oras blob fetch --registry-config "$config" --output "$root/feature.tar" "$FEATURE_REPOSITORY@$layer" >/dev/null 2>&1 ||
  fail "published Feature layer readback failed"
[[ "sha256:$(sha256sum "$root/feature.tar" | cut -d ' ' -f 1)" == "$layer" ]] || fail "Feature layer digest mismatch"
tar -tf "$root/feature.tar" > "$root/members" 2>/dev/null || fail "invalid Feature archive"
for entry in devcontainer-feature.json dispatcher-bin/SHA256SUMS \
  dispatcher-bin/agent-dispatcher-amd64 dispatcher-bin/agent-dispatcher-arm64 \
  dispatcher-bin/gitleaks-amd64 dispatcher-bin/gitleaks-arm64 \
  dispatcher-bin/GITLEAKS_LICENSE dispatcher-bin/GITLEAKS_VERSION; do
  # The pinned Dev Container CLI packages with cwd=feature and tar ['.'].
  [[ $(grep -Fxc "./$entry" "$root/members" || true) == 1 ]] || fail "missing or duplicate release member"
  tar -xOf "$root/feature.tar" "./$entry" > "$root/member" 2>/dev/null || fail "release member readback failed"
  cmp -s "$root/member" "$feature_dir/$entry" || fail "published release member mismatch"
done

# A final tag resolution detects a changed exact-version tag during readback.
oras manifest fetch --registry-config "$config" --descriptor "$feature_ref" > "$root/final-descriptor.json" 2>/dev/null ||
  fail "final manifest resolution failed"
[[ $(jq -er '.digest' "$root/final-descriptor.json") == "$digest" ]] || fail "published tag changed"
{
  printf '## Verified Feature release\n\nSource commit: \x60%s\x60\n\n' "$source_sha"
  printf 'Feature: \x60%s\x60\n\nManifest: \x60%s\x60\n\nLayer: \x60%s\x60\n\n' "$feature_ref" "$digest" "$layer"
  printf '\x60\x60\x60text\n'
  (cd "$bin_dir" && sha256sum agent-dispatcher-amd64 agent-dispatcher-arm64 gitleaks-amd64 gitleaks-arm64 GITLEAKS_LICENSE GITLEAKS_VERSION)
  printf '\x60\x60\x60\n'
} > "$root/evidence"
cat "$root/evidence"
if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
  cat "$root/evidence" >> "$GITHUB_STEP_SUMMARY"
fi
