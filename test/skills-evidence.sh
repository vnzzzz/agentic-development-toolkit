#!/usr/bin/env bash
set -Eeuo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=src/agent-dev/post-create.sh
source "$ROOT/src/agent-dev/post-create.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/market/plugins/agent-skills" "$tmp/cache"
printf 'synthetic skill\n' > "$tmp/market/plugins/agent-skills/README.md"
git -C "$tmp/market" init -q
git -C "$tmp/market" add .
git -C "$tmp/market" -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
sha=$(git -C "$tmp/market" rev-parse HEAD)
cp "$tmp/market/plugins/agent-skills/README.md" "$tmp/cache/"
[[ $(marketplace_revision "$tmp/market") == "$sha" ]]
[[ $(marketplace_revision "$tmp/market/plugins/agent-skills") == unknown ]]
[[ $(marketplace_revision "$tmp/cache") == unknown ]]
result=$(record_skills_evidence Codex 0.177.4 "$tmp/market" 0.20.0 "$tmp/cache")
[[ $result == "agent-skills Codex: cli_version=0.177.4 marketplace_revision=$sha plugin_version=0.20.0 plugin_revision=$sha" ]]
# Allow only the observed Claude cache-root runtime marker, with matching
# installation metadata and otherwise identical source content.
mkdir "$tmp/cache/.in_use"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=$sha" ]]
touch "$tmp/cache/.in_use/.hidden"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
rm "$tmp/cache/.in_use/.hidden"
rmdir "$tmp/cache/.in_use"
printf 'runtime marker\n' > "$tmp/cache/.in_use"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
rm "$tmp/cache/.in_use"
mkdir "$tmp/empty"
ln -s "$tmp/empty" "$tmp/cache/.in_use"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
rm "$tmp/cache/.in_use"
mkdir "$tmp/cache/.in_use"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" '')
[[ $result == *"plugin_revision=unknown" ]]
result=$(record_skills_evidence Codex 0.177.4 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
mkdir -p "$tmp/cache/nested"
touch "$tmp/cache/nested/.in_use"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
rm -r "$tmp/cache/nested"
printf 'changed\n' > "$tmp/cache/README.md"
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache" "$sha")
[[ $result == *"plugin_revision=unknown" ]]
result=$(record_skills_evidence Claude 2.1.346 "$tmp/market" 0.20.0 "$tmp/cache")
[[ $result == *"marketplace_revision=$sha plugin_version=0.20.0 plugin_revision=unknown" ]]
printf 'untracked\n' > "$tmp/market/untracked"
[[ $(marketplace_revision "$tmp/market") == unknown ]]
[[ $(safe_version 'unexpected output') == unknown ]]
[[ $(safe_version 2.1.346) == 2.1.346 ]]
result=$(record_skills_evidence Claude 'untrusted output' '' 'untrusted output' '')
[[ $result == 'agent-skills Claude: cli_version=unknown marketplace_revision=unknown plugin_version=unknown plugin_revision=unknown' ]]
echo 'skills evidence tests passed'
