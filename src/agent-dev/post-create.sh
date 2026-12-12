#!/usr/bin/env bash
set -Eeuo pipefail

MARKETPLACE_SOURCE=${AGENT_SKILLS_MARKETPLACE_SOURCE:-https://github.com/vnzzzz/agent-skills.git}
MARKETPLACE_NAME=vnzzzz-agent-skills
PLUGIN_ID=agent-skills@vnzzzz-agent-skills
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

normalize_auth_volume_ownership

# Only initialize an empty dedicated volume; never recursively change key ownership.
if [[ ${AGENT_GITHUB_APP_STORAGE:-volatile} == persistent ]]; then
  apps=/var/lib/agentic-dev/github-apps
  if [[ -L $apps || -L /var/lib/agentic-dev ]] || ! mountpoint -q "$apps"; then
    echo 'ERROR: GitHub App volume is missing or symlinked.' >&2
    exit 1
  fi
  if [[ $(stat -c '%u:%a' "$apps") != "$(id -u):700" ]]; then
    if [[ $(id -u) -eq 0 ]]; then
      admin=()
    else
      admin=(sudo -n)
    fi
    existing=$("${admin[@]}" find "$apps" -mindepth 1 -maxdepth 1 -print -quit) || {
      echo 'ERROR: cannot inspect GitHub App volume.' >&2
      exit 1
    }
    if [[ -n $existing ]]; then
      echo 'ERROR: existing GitHub App volume ownership/mode mismatch; Owner intervention required.' >&2
      exit 1
    fi
    "${admin[@]}" chown "$(id -u):$(id -g)" "$apps"
    "${admin[@]}" chmod 0700 "$apps"
  fi
fi

command -v codex >/dev/null || {
  echo "ERROR: codex CLI is required before installing the agent-skills Plugin." >&2
  exit 1
}
command -v claude >/dev/null || {
  echo "ERROR: claude CLI is required before installing the agent-skills Plugin." >&2
  exit 1
}

codex plugin remove "$PLUGIN_ID" --json >/dev/null 2>&1 || true
codex plugin marketplace remove "$MARKETPLACE_NAME" --json >/dev/null 2>&1 || true
codex plugin marketplace add "$MARKETPLACE_SOURCE" --json >/dev/null
codex plugin add "$PLUGIN_ID" --json >/dev/null

claude plugin uninstall "$PLUGIN_ID" --scope user >/dev/null 2>&1 || true
claude plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1 || true
claude plugin marketplace add "$MARKETPLACE_SOURCE" --scope user >/dev/null
claude plugin install "$PLUGIN_ID" --scope user >/dev/null

printf 'agent-skills Plugin installed for Codex and Claude Code from %s.\n' "$MARKETPLACE_SOURCE"
