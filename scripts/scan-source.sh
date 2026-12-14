#!/usr/bin/env bash
# CI-only tracked source scan. No history, untracked files, or consumer data.
set -Eeuo pipefail
umask 077
[[ $# -eq 1 && $1 == /* && -x $1 ]] || { echo "SECRET_SCAN_UNAVAILABLE" >&2; exit 1; }
scanner=$1
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
mkdir "$root/inputs" "$root/home" "$root/cwd"
export GIT_NO_REPLACE_OBJECTS=1

# Read committed blobs, not the checkout's working files. Neutral names keep
# repository config/ignore files and path-based exclusions from controlling
# the scanner. Refuse non-regular, binary or oversize inputs.
git ls-tree -r --format='%(objectmode) %(objecttype) %(objectname)' HEAD > "$root/objects"
count=0
while read -r mode kind oid; do
  if [[ $kind != blob || ! $mode =~ ^100(644|755)$ || ! $oid =~ ^[0-9a-f]{40}$ ]]; then
    echo "SECRET_SCAN_UNINSPECTABLE" >&2
    exit 1
  fi
  size=$(git cat-file -s "$oid")
  if [[ ! $size =~ ^[0-9]+$ ]] || (( size > 2 * 1024 * 1024 )); then
    echo "SECRET_SCAN_UNINSPECTABLE" >&2
    exit 1
  fi
  count=$((count + 1))
  file="$root/inputs/input-$count.txt"
  git cat-file blob "$oid" > "$file"
  if ! iconv -f UTF-8 -t UTF-8 "$file" >/dev/null 2>&1 ||
     ! cmp -s "$file" <(tr -d '\000' < "$file"); then
    echo "SECRET_SCAN_UNINSPECTABLE" >&2
    exit 1
  fi
done < "$root/objects"
(( count > 0 )) || { echo "SECRET_SCAN_UNINSPECTABLE" >&2; exit 1; }

# The preceding CI canary tests exercise the same pinned executable and rules.
# No scanner findings, output, paths or raw report files are retained.
rc=0
(
  cd "$root/cwd"
  timeout 120s env -i PATH=/usr/bin:/bin HOME="$root/home" XDG_CONFIG_HOME="$root/home" LANG=C.UTF-8 \
    "$scanner" dir --no-banner --no-color --redact --log-level error --exit-code 2 \
      --max-target-megabytes 4 --ignore-gitleaks-allow "$root/inputs"
) >/dev/null 2>&1 || rc=$?
case "$rc" in
  0) echo "Tracked source secret scan passed" ;;
  2) echo "SECRET_SCAN_FINDING" >&2; exit 1 ;;
  *) echo "SECRET_SCAN_UNAVAILABLE" >&2; exit 1 ;;
esac
