#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT
mkdir -p "$TMP_DIR/bin" "$TMP_DIR/repo/src/agent-dev/dispatcher-bin"
cd "$TMP_DIR/repo"
cat > src/agent-dev/devcontainer-feature.json <<'JSON'
{"id":"agent-dev","version":"1.2.3"}
JSON
printf 'synthetic amd64\n' > src/agent-dev/dispatcher-bin/agent-dispatcher-amd64
printf 'synthetic arm64\n' > src/agent-dev/dispatcher-bin/agent-dispatcher-arm64
printf 'synthetic scanner amd64\n' > src/agent-dev/dispatcher-bin/gitleaks-amd64
printf 'synthetic scanner arm64\n' > src/agent-dev/dispatcher-bin/gitleaks-arm64
printf 'synthetic license\n' > src/agent-dev/dispatcher-bin/GITLEAKS_LICENSE
printf '8.30.0\n' > src/agent-dev/dispatcher-bin/GITLEAKS_VERSION
(cd src/agent-dev/dispatcher-bin && sha256sum agent-dispatcher-amd64 agent-dispatcher-arm64 gitleaks-amd64 gitleaks-arm64 GITLEAKS_LICENSE GITLEAKS_VERSION > SHA256SUMS)
git init -q
git add src
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
export GITHUB_SHA
GITHUB_SHA=$(git rev-parse HEAD)
tar -cf "$TMP_DIR/layer.tar" -C src/agent-dev .
layer="sha256:$(sha256sum "$TMP_DIR/layer.tar" | cut -d ' ' -f 1)"
jq -n --arg layer "$layer" '{schemaVersion:2,config:{mediaType:"application/vnd.devcontainers"},layers:[{mediaType:"application/vnd.devcontainers.layer.v1+tar",digest:$layer}]}' > "$TMP_DIR/manifest.json"
digest="sha256:$(sha256sum "$TMP_DIR/manifest.json" | cut -d ' ' -f 1)"
jq -n --arg digest "$digest" '{digest:$digest}' > "$TMP_DIR/descriptor.json"
export FIXTURE_DIR="$TMP_DIR"

cat > "$TMP_DIR/bin/oras" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
case "$1" in
  login) cat >/dev/null; [[ $MOCK_RESULT != auth-error ]]; exit ;;
  repo)
    case "$MOCK_RESULT" in
      exists) printf '1.2.2\n1.2.3\n' ;;
      missing) printf '1.2.2\nlatest\n' ;;
      empty) ;;
      malformed) echo 'unexpected registry text' ;;
      partial) echo '1.2.2'; exit 1 ;;
      *) exit 1 ;;
    esac ;;
  manifest)
    shift 2
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --descriptor) cat "$FIXTURE_DIR/descriptor.json"; exit ;;
        --output)
          cp "$FIXTURE_DIR/manifest.json" "$2"
          if [[ $MOCK_RESULT == manifest-mismatch ]]; then echo x >> "$2"; fi
          exit ;;
      esac
      shift
    done
    exit 1 ;;
  blob)
    shift 2
    while [[ $# -gt 0 ]]; do
      if [[ $1 == --output ]]; then
        [[ $MOCK_RESULT != readback-error ]] || exit 1
        cp "$FIXTURE_DIR/layer.tar" "$2"
        if [[ $MOCK_RESULT == layer-mismatch ]]; then echo x >> "$2"; fi
        exit
      fi
      shift
    done
    exit 1 ;;
  *) exit 1 ;;
esac
SH
chmod +x "$TMP_DIR/bin/oras"

run_check() {
  local result=$1
  shift
  env PATH="$TMP_DIR/bin:$PATH" GHCR_USERNAME=fixture GHCR_TOKEN=fixture \
    FEATURE_REPOSITORY=ghcr.io/example/toolkit/agent-dev MOCK_RESULT="$result" \
    GITHUB_STEP_SUMMARY="$TMP_DIR/summary" \
    bash "$ROOT_DIR/scripts/check-release-version.sh" "$@"
}

run_check missing
for result in exists empty malformed partial auth-error lookup-error; do
  if run_check "$result"; then
    echo "unexpected release guard success: $result" >&2
    exit 1
  fi
done
run_check valid verify
grep -Fq "$GITHUB_SHA" "$TMP_DIR/summary"
grep -Fq "$digest" "$TMP_DIR/summary"
for result in manifest-mismatch layer-mismatch readback-error; do
  if run_check "$result" verify; then
    echo "unexpected release readback success: $result" >&2
    exit 1
  fi
done
# Valid registry digest but wrong scanner content must still fail.
printf 'different synthetic bytes\n' > "$TMP_DIR/repo/src/agent-dev/dispatcher-bin/gitleaks-arm64"
tar -cf "$TMP_DIR/layer.tar" -C src/agent-dev .
layer="sha256:$(sha256sum "$TMP_DIR/layer.tar" | cut -d ' ' -f 1)"
jq --arg layer "$layer" '.layers[0].digest=$layer' "$TMP_DIR/manifest.json" > "$TMP_DIR/new-manifest"
mv "$TMP_DIR/new-manifest" "$TMP_DIR/manifest.json"
digest="sha256:$(sha256sum "$TMP_DIR/manifest.json" | cut -d ' ' -f 1)"
jq -n --arg digest "$digest" '{digest:$digest}' > "$TMP_DIR/descriptor.json"
git checkout -- src
if run_check valid verify; then
  echo 'published binary mismatch accepted' >&2
  exit 1
fi
echo 'release guard and readback tests passed'
