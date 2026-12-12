#!/usr/bin/env bash
# Developer-only bootstrap. Consumer Feature does not execute this.
set -Eeuo pipefail
umask 077
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
version=$(awk '$1 == "go" {print $2}' "$root/src/agent-dev/dispatcher-go/go.mod")
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ $(uname -s) == Linux ]]
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported Go developer architecture" >&2; exit 1 ;;
esac
store="$HOME/.local/share/toolkit-go"
mkdir -p "$store"
exec 9>"$store/.install.lock"
flock 9
target="$store/go$version"
archive="go$version.linux-$arch.tar.gz"
stage=$(mktemp -d "$store/.setup.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
if [[ ! -e "$target" ]]; then
  # The official versioned distribution and its published SHA-256, no latest tag.
  curl -q --fail --silent --show-error --location --proto "=https" --proto-redir "=https" --max-time 60 \
    "https://go.dev/dl/?mode=json&include=all" >"$stage/releases.json"
  checksum=$(jq -er --arg version "go$version" --arg archive "$archive" \
    '[.[] | select(.version == $version) | .files[] | select(.filename == $archive and .kind == "archive") | .sha256] | select(length == 1) | .[0] | select(test("^[0-9a-f]{64}$"))' "$stage/releases.json")
  curl -q --fail --silent --show-error --location --proto "=https" --proto-redir "=https" --max-time 300 \
    "https://go.dev/dl/$archive" -o "$stage/$archive"
  (cd "$stage" && printf "%s  %s\n" "$checksum" "$archive" | sha256sum --check --strict)
  tar -xzf "$stage/$archive" -C "$stage"
  [[ $(env -u GOROOT GOTOOLCHAIN=local "$stage/go/bin/go" env GOVERSION) == "go$version" ]]
  mv -T "$stage/go" "$target"
fi
[[ -d "$target" && ! -L "$target" ]]
[[ $(env -u GOROOT GOTOOLCHAIN=local "$target/bin/go" env GOVERSION) == "go$version" ]]
ln -s "go$version" "$stage/current"
mv -Tf "$stage/current" "$store/current"
env -u GOROOT GOTOOLCHAIN=local "$store/current/bin/go" version
