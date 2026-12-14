#!/usr/bin/env bash
# Version SSOT: gitleaksVersion in secretscan.go. Archive digests are from
# the v8.30.0 upstream release asset metadata; update together on bump.
set -Eeuo pipefail
umask 077
[[ $# -ge 1 && $# -le 2 && $1 == /* ]] || { echo "Usage: bash $0 ABSOLUTE_INSTALL_DIR [amd64|arm64]" >&2; exit 2; }
dest=$1
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source_file="$root/src/agent-dev/dispatcher-go/cmd/agent-dispatcher/secretscan.go"
version=$(sed -n 's/^[[:space:]]*gitleaksVersion = "\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)"$/\1/p' "$source_file")
[[ $(uname -s) == Linux ]] || { echo "Linux build host required" >&2; exit 1; }
case "$(uname -m)" in
  x86_64) native=amd64 ;;
  aarch64|arm64) native=arm64 ;;
  *) echo "Unsupported build architecture" >&2; exit 1 ;;
esac
arch=${2:-$native}
case "$version:$arch" in
  8.30.0:amd64) asset_arch=x64; digest=79a3ab579b53f71efd634f3aaf7e04a0fa0cf206b7ed434638d1547a2470a66e ;;
  8.30.0:arm64) asset_arch=arm64; digest=b4cbbb6ddf7d1b2a603088cd03a4e3f7ce48ee7fd449b51f7de6ee2906f5fa2f ;;
  *) echo "No approved Gitleaks archive for version/architecture" >&2; exit 1 ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
archive="$tmp/archive.tar.gz"
url="https://github.com/gitleaks/gitleaks/releases/download/v$version/gitleaks_${version}_linux_$asset_arch.tar.gz"
curl --disable --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
  --retry 3 --max-time 180 --output "$archive" "$url"
printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --strict --status ||
  { echo "Gitleaks archive checksum mismatch" >&2; exit 1; }

# Read named files to stdout; never unpack archive-controlled paths.
tar -tzf "$archive" > "$tmp/members"
for name in gitleaks LICENSE; do
  mapfile -t matches < <(grep -Ex "(\./)?$name" "$tmp/members" || true)
  [[ ${#matches[@]} -eq 1 ]] || { echo "Invalid Gitleaks archive members" >&2; exit 1; }
  tar -xOzf "$archive" -- "${matches[0]}" > "$tmp/$name"
  [[ -s "$tmp/$name" ]] || { echo "Empty Gitleaks archive member" >&2; exit 1; }
done
chmod 0755 "$tmp/gitleaks"
if [[ $arch == "$native" ]]; then
  reported=$("$tmp/gitleaks" version)
  [[ ${reported#v} == "$version" ]] || { echo "Unexpected Gitleaks version" >&2; exit 1; }
fi
printf '%s\n' "$version" > "$tmp/GITLEAKS_VERSION"
mkdir -p "$dest"
install -m 0755 "$tmp/gitleaks" "$dest/gitleaks"
install -m 0644 "$tmp/LICENSE" "$dest/GITLEAKS_LICENSE"
install -m 0644 "$tmp/GITLEAKS_VERSION" "$dest/GITLEAKS_VERSION"
echo "Installed verified Gitleaks $version ($arch)"
