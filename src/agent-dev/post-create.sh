#!/usr/bin/env bash
set -Eeuo pipefail

MARKETPLACE_SOURCE=${AGENT_SKILLS_MARKETPLACE_SOURCE:-https://github.com/vnzzzz/agent-skills.git}
MARKETPLACE_NAME='vnzzzz-agent-skills'
PLUGIN_ID='agent-skills@vnzzzz-agent-skills'
AUTH_DIRS=(
  /var/lib/agentic-dev/claude
  /var/lib/agentic-dev/codex
  /var/lib/agentic-dev/gh
)

normalize_auth_volume_ownership() {
  local uid gid directory
  uid=$(id -u)
  gid=$(id -g)

  for directory in "${AUTH_DIRS[@]}"; do
    if [[ -w "$directory" ]]; then
      continue
    fi

    if [[ $uid -eq 0 ]]; then
      chown -R "$uid:$gid" "$directory"
    elif command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
      sudo chown -R "$uid:$gid" "$directory"
    else
      echo "ERROR: cannot make authentication volume writable: $directory" >&2
      echo "The Dev Container remote user must own the volume or have passwordless sudo." >&2
      exit 1
    fi
  done
}

# Record only safe version/revision fields. A local source without its own
# Git checkout, changed checkout, or an unavailable CLI metadata field is
# unknown, never inferred from a remote HEAD or a parent repository.
safe_version() {
  if [[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+([.+-][A-Za-z0-9.-]+)?$ ]]; then
    printf '%s\n' "$1"
  else
    printf 'unknown\n'
  fi
}

marketplace_revision() {
  local root="$1" canonical top revision status
  if [[ $root != /* ]] || ! canonical=$(realpath -e "$root" 2>/dev/null) ||
     [[ ! -d $canonical ]] || [[ ! -e $canonical/.git ]] ||
     ! top=$(git -C "$canonical" rev-parse --show-toplevel 2>/dev/null) ||
     [[ $top != "$canonical" ]] ||
     ! status=$(git -C "$canonical" status --porcelain --untracked-files=all 2>/dev/null) ||
     [[ -n $status ]] ||
     ! revision=$(GIT_NO_REPLACE_OBJECTS=1 git -C "$canonical" rev-parse --verify 'HEAD^{commit}' 2>/dev/null) ||
     [[ ! $revision =~ ^[0-9a-f]{40}$ ]]; then
    printf 'unknown\n'
    return
  fi
  printf '%s\n' "$revision"
}

# Claude Code 2.1.346 creates an empty root-level runtime .in_use directory in the
# installed cache. Allow only that observed difference, only for Claude,
# with the independently recorded install commit matching the checkout.
# Do not ignore .in_use elsewhere in either tree.
plugin_copy_matches() {
  local agent="$1" source="$2" installed="$3" revision="$4" recorded="$5"
  local source_markers nested_markers marker_contents
  if diff -qr --no-dereference "$source" "$installed" >/dev/null 2>&1; then
    return 0
  fi
  [[ $agent == Claude && $recorded == "$revision" &&
     -d $installed/.in_use && ! -L $installed/.in_use ]] || return 1
  marker_contents=$(find "$installed/.in_use" -mindepth 1 -printf 'x' -quit 2>/dev/null) || return 1
  [[ -z $marker_contents ]] || return 1
  source_markers=$(find "$source" -name .in_use -print -quit 2>/dev/null) || return 1
  nested_markers=$(find "$installed" -mindepth 2 -name .in_use -print -quit 2>/dev/null) || return 1
  [[ -z $source_markers && -z $nested_markers ]] || return 1
  diff -qr --no-dereference --exclude=.in_use "$source" "$installed" >/dev/null 2>&1
}

record_skills_evidence() {
  local agent="$1" cli_version="$2" market_root="$3" plugin_version="$4" installed_root="$5"
  local recorded="${6:-}"
  local revision plugin_revision=unknown
  revision=$(marketplace_revision "$market_root")
  # Both default manifests reference this local subdirectory. Attribute its
  # Git revision to the installed copy only when its files match. Custom
  # sources/cache layouts may not match; do not manufacture provenance.
  if [[ $revision != unknown && $installed_root == /* &&
        -d $installed_root && -d $market_root/plugins/agent-skills ]] &&
     plugin_copy_matches "$agent" "$market_root/plugins/agent-skills" "$installed_root" "$revision" "$recorded"; then
    plugin_revision=$revision
  fi
  printf 'agent-skills %s: cli_version=%s marketplace_revision=%s plugin_version=%s plugin_revision=%s\n' \
    "$agent" "$(safe_version "$cli_version")" "$revision" "$(safe_version "$plugin_version")" "$plugin_revision"
}

main() {
  normalize_auth_volume_ownership

  # The same first-use initialization is used by configure (including Feature tests).
  if [[ ${AGENT_GITHUB_APP_STORAGE:-volatile} == persistent ]]; then
    # shellcheck source=/dev/null
    source /usr/local/lib/agent-dev/github-auth-lib.sh
    agent_github_prepare_persistent_storage
  fi

  command -v codex >/dev/null || {
    echo "ERROR: codex CLI is required before installing the agent-skills Plugin." >&2
    exit 1
  }
  command -v claude >/dev/null || {
    echo "ERROR: claude CLI is required before installing the agent-skills Plugin." >&2
    exit 1
  }

  local codex_market codex_plugin codex_root codex_plugin_root codex_plugin_version codex_cli
  local claude_home claude_root claude_plugin claude_plugin_root claude_plugin_version claude_cli claude_commit
  codex plugin remove "$PLUGIN_ID" --json >/dev/null 2>&1 || true
  codex plugin marketplace remove "$MARKETPLACE_NAME" --json >/dev/null 2>&1 || true
  codex_market=$(codex plugin marketplace add "$MARKETPLACE_SOURCE" --json 2>/dev/null) || {
    echo "ERROR: Codex marketplace installation failed." >&2; exit 1;
  }
  codex_plugin=$(codex plugin add "$PLUGIN_ID" --json 2>/dev/null) || {
    echo "ERROR: Codex agent-skills installation failed." >&2; exit 1;
  }
  # Native JSON fields (Codex marketplace add / plugin add). Never echo
  # the raw response: it can contain paths or source information.
  codex_root=$(jq -er --arg name "$MARKETPLACE_NAME" 'select(.marketplaceName == $name) | .installedRoot | strings' <<<"$codex_market" 2>/dev/null) || codex_root=
  codex_plugin_root=$(jq -er --arg id "$PLUGIN_ID" 'select(.pluginId == $id) | .installedPath | strings' <<<"$codex_plugin" 2>/dev/null) || codex_plugin_root=
  codex_plugin_version=$(jq -er --arg id "$PLUGIN_ID" 'select(.pluginId == $id) | .version | strings' <<<"$codex_plugin" 2>/dev/null) || codex_plugin_version=
  codex_cli=$(codex --version)
  codex_cli=${codex_cli#* }
  record_skills_evidence Codex "${codex_cli%% *}" "$codex_root" "$codex_plugin_version" "$codex_plugin_root"

  claude plugin uninstall "$PLUGIN_ID" --scope user >/dev/null 2>&1 || true
  claude plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1 || true
  claude plugin marketplace add "$MARKETPLACE_SOURCE" --scope user >/dev/null 2>&1 || {
    echo "ERROR: Claude marketplace installation failed." >&2; exit 1;
  }
  claude plugin install "$PLUGIN_ID" --scope user >/dev/null 2>&1 || {
    echo "ERROR: Claude agent-skills installation failed." >&2; exit 1;
  }
  # Read only the relevant local installation fields. Do not trust a
  # recorded gitCommitSha on its own: it can be stale after updates.
  claude_home=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
  claude_root=$(jq -er --arg name "$MARKETPLACE_NAME" '.[$name].installLocation | strings' "$claude_home/plugins/known_marketplaces.json" 2>/dev/null) || claude_root=
  claude_plugin=$(jq -ec --arg id "$PLUGIN_ID" '.plugins[$id] | map(select(.scope == "user")) | select(length == 1) | .[0]' "$claude_home/plugins/installed_plugins.json" 2>/dev/null) || claude_plugin='{}'
  claude_plugin_root=$(jq -er '.installPath | strings' <<<"$claude_plugin" 2>/dev/null) || claude_plugin_root=
  claude_plugin_version=$(jq -er '.version | strings' <<<"$claude_plugin" 2>/dev/null) || claude_plugin_version=
  claude_commit=$(jq -er '.gitCommitSha | strings' <<<"$claude_plugin" 2>/dev/null) || claude_commit=
  claude_cli=$(claude --version)
  record_skills_evidence Claude "${claude_cli%% *}" "$claude_root" "$claude_plugin_version" "$claude_plugin_root" "$claude_commit"

  printf 'agent-skills Plugin installed for Codex and Claude Code.\n'
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
