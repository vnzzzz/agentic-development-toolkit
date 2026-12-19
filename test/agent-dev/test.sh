#!/usr/bin/env bash
set -Eeuo pipefail
trap 'printf "ERROR: Feature test failed at line %s: %s\\n" "$LINENO" "$BASH_COMMAND" >&2' ERR

claude --version >/dev/null
codex --version >/dev/null
# Verify the installed CLI supports the bounded noninteractive adapter contract.
codex_exec_help=$(codex exec --help)
for flag in --json --sandbox --ephemeral --config; do
  grep -Fq -- "$flag" <<<"$codex_exec_help"
done
claude plugin --help >/dev/null
codex plugin --help >/dev/null
gh --version >/dev/null
git --version
jq --version
make --version >/dev/null
shellcheck --version >/dev/null
unzip -v >/dev/null
zip -v >/dev/null
curl --version >/dev/null
openssl version >/dev/null

# Check the installed CLI before any App or mount is available.
for command in setup authorize; do
  if result=$(agent-dispatcher "$command" --interactive </dev/null 2>&1); then
    echo "ERROR: redirected interactive approval succeeded" >&2
    exit 1
  fi
  grep -Fq 'requires terminal input and output' <<<"$result"
done
if result=$(script -qec 'agent-dispatcher setup --interactive' /dev/null </dev/null); then
  echo "ERROR: missing setup inputs accepted" >&2
  exit 1
fi
grep -Fq -- '--issue NUMBER --author ACTOR_ID --base BRANCH' <<<"$result"
if result=$(script -qec 'agent-dispatcher authorize --interactive' /dev/null </dev/null); then
  echo "ERROR: missing authorization limits accepted" >&2
  exit 1
fi
grep -Fq -- '--expires-at RFC3339' <<<"$result"
# A relative environment root is invalid. An explicit root takes precedence.
if result=$(AGENT_DISPATCHER_STATE_ROOT=relative script -qec 'agent-dispatcher setup --interactive --from-grant test' /dev/null </dev/null); then
  exit 1
fi
grep -Fq 'invalid project arguments' <<<"$result"
if result=$(AGENT_DISPATCHER_STATE_ROOT=relative script -qec 'agent-dispatcher setup --interactive --from-grant test --state /missing-test-mount/supervisor' /dev/null </dev/null); then
  exit 1
fi
grep -Fq 'provision the dedicated state mount' <<<"$result"
# The CI-built test executable is outside the distributed Feature.
if [[ -f ./project-review.test ]]; then
  claude --version
  AGENT_DEV_TEST_CLAUDE=1 ./project-review.test -test.v -test.run '^Test(InteractiveProjectFirstTask|InstalledClaudeReadonly)$'
fi

# A root-only smoke test would miss the npm EACCES regression.
if [[ $(id -u) -eq 0 ]]; then
  echo "ERROR: Feature integration tests must run as a non-root remote user." >&2
  exit 1
fi

npm_prefix=$(npm prefix --global)
npm_root=$(npm root --global)
printf 'npm test identity: uid=%s prefix=%s root=%s codex=%s claude=%s\\n' "$(id -u)" "$npm_prefix" "$npm_root" "$(command -v codex)" "$(command -v claude)"
[[ -w "$npm_prefix/bin" ]]
[[ -w "$npm_root" ]]
for package in @anthropic-ai/claude-code @openai/codex; do
  [[ -d "$npm_root/$package" ]]
  [[ -w "$npm_root/$package" ]]
done
[[ -w "$npm_root/@openai" ]]
[[ -w "$npm_root/@anthropic-ai" ]]
[[ $(realpath "$(command -v codex)") == "$npm_root/@openai/codex/"* ]]
[[ $(realpath "$(command -v claude)") == "$npm_root/@anthropic-ai/claude-code/"* ]]

# Exercise npm's package replacement (rename) and global bin-link update
# without registry traffic or sudo; this reproduces Codex's update path.
(
  probe_dir=$(mktemp -d)
  trap 'npm uninstall --global --offline --ignore-scripts --no-audit --no-fund @agent-dev/upgrade-probe >/dev/null 2>&1 || true; rm -rf "$probe_dir"' EXIT
  for version in 1.0.0 1.0.1; do
    mkdir -p "$probe_dir/$version"
    printf '{"name":"@agent-dev/upgrade-probe","version":"%s","bin":{"agent-dev-upgrade-probe":"cli.js"}}\n' "$version" >"$probe_dir/$version/package.json"
    printf '#!/usr/bin/env node\nconsole.log("upgrade-probe")\n' >"$probe_dir/$version/cli.js"
    npm pack --offline --ignore-scripts --pack-destination "$probe_dir" "$probe_dir/$version" >/dev/null
    npm install --global --offline --ignore-scripts --no-audit --no-fund "$probe_dir/agent-dev-upgrade-probe-$version.tgz" >/dev/null
    [[ $(jq -r .version "$npm_root/@agent-dev/upgrade-probe/package.json") == "$version" ]]
    [[ -x "$npm_prefix/bin/agent-dev-upgrade-probe" ]]
  done
)

# Verify real CLI replacement without sudo, and that nvm remains functional.
# The fixture above exercises npm's rename path offline; this checks the
# production packages and default nvm activation end to end.
[[ -n ${NVM_DIR:-} ]]
[[ -r "$NVM_DIR/nvm.sh" ]]
[[ -z ${NPM_CONFIG_PREFIX:-} ]]
# shellcheck source=/dev/null
source "$NVM_DIR/nvm.sh"
nvm use default >/dev/null
[[ $(npm root --global) == "$npm_root" ]]
npm install --global --no-audit --no-fund @openai/codex @anthropic-ai/claude-code
nvm use default >/dev/null
[[ $(npm root --global) == "$npm_root" ]]
node --version >/dev/null
npm --version >/dev/null
codex --version >/dev/null
claude --version >/dev/null

[[ "${CLAUDE_CONFIG_DIR:-}" == "/var/lib/agentic-dev/claude" ]]
[[ "${CODEX_HOME:-}" == "/var/lib/agentic-dev/codex" ]]
[[ "${GH_CONFIG_DIR:-}" == "/var/lib/agentic-dev/gh" ]]
[[ -w /var/lib/agentic-dev/claude ]]
[[ -w /var/lib/agentic-dev/codex ]]
[[ -w /var/lib/agentic-dev/gh ]]
[[ -x /usr/local/share/agentic-dev/post-create.sh ]]

command -v agent-github-auth >/dev/null
command -v agent-github-credential >/dev/null
[[ -r /usr/local/lib/agent-dev/github-auth-lib.sh ]]
[[ -x /usr/local/lib/agent-dev/auth-bin/gh ]]
[[ -x /usr/local/lib/agent-dev/auth-bin/git ]]
[[ -x /usr/local/lib/agent-dev/real-bin/gh ]]
[[ -x /usr/local/lib/agent-dev/real-bin/git ]]
agent-github-auth --help >/dev/null
command -v agent-dispatcher >/dev/null
[[ $(command -v agent-dispatcher) == /usr/local/bin/agent-dispatcher ]]
[[ $(agent-dispatcher --version) =~ ^agent-dispatcher\ [0-9]+\.[0-9]+\.[0-9]+$ ]]
# Default hooks must not inspect state or authenticate, even if a root
# was configured. An opt-in missing mount is advisory, not an IDE failure.
[[ -z $(AGENT_DISPATCHER_AUTOSTART=0 AGENT_DISPATCHER_STATE_ROOT=/not/a/mount/supervisor agent-dispatcher supervisor-autostart 2>&1) ]]
autostart_output=$(AGENT_DISPATCHER_AUTOSTART=1 AGENT_DISPATCHER_STATE_ROOT=/not/a/mount/supervisor agent-dispatcher supervisor-autostart 2>&1)
[[ $autostart_output == *DISPATCHER_AUTOSTART_BLOCKED* ]]
scanner=/usr/local/lib/agent-dev/gitleaks
[[ -x $scanner && ! -w $scanner ]]
[[ $(stat -c %u "$scanner") == 0 ]]
scanner_version=$("$scanner" version)
[[ ${scanner_version#v} == "$(cat /usr/local/share/agentic-dev/GITLEAKS_VERSION)" ]]
[[ -s /usr/local/share/agentic-dev/GITLEAKS_LICENSE ]]
(
  probe=$(mktemp -d)
  trap 'rm -rf "$probe"' EXIT
  mkdir -m 0700 "$probe/work" "$probe/claude-config"
  # The installed scanner is used by check-policy, without any App credentials.
  jq -n --arg workspace "$probe/work" --arg claude "$(command -v claude)" \
    --arg claude_config_dir "$probe/claude-config" \
    --arg expires "$(date -u -d "+1 hour" +%Y-%m-%dT%H:%M:%SZ)" \
    '{version:2,repo:"example/repo",issue:1,author_id:1,publisher_id:2,after_comment_id:1,workspace:$workspace,claude:$claude,claude_config_dir:$claude_config_dir,expires_at:$expires,publish_text:false}' > "$probe/policy.json"
  agent-dispatcher policy-example goal-validation | jq -e '
    .version == 2 and .profile == "goal-validation" and .max_tasks == 1
    and .publish_text == false and .validation_commands == ["git status --short"]
    and (has("max_turns") | not)
  ' >/dev/null
  agent-dispatcher check-policy --state "$probe/state" --policy "$probe/policy.json"
  [[ ! -e "$probe/state" ]]
  agent-dispatcher policy-example command | jq -e '
    (.claude == null and .claude_config_dir == null and .secret_scanner == null)
    and .max_tasks == 1 and .profiles.check.mode == "command"
  ' >/dev/null
  jq 'del(.claude, .claude_config_dir) | .approved_heads = ["0000000000000000000000000000000000000000"] | .max_tasks = 1 | .profiles = {"check":{"mode":"command","max_seconds":30,"argv":["/bin/true"]}}' "$probe/policy.json" > "$probe/command.json"
  for _ in 1 2; do
    agent-dispatcher check-policy --state "$probe/command-state" --policy "$probe/command.json"
    [[ ! -e "$probe/command-state" ]]
  done
  jq '.secret_scanner = "/usr/bin/false"' "$probe/command.json" > "$probe/bad-scanner.json"
  if agent-dispatcher check-policy --state "$probe/command-state" --policy "$probe/bad-scanner.json"; then
    echo "ERROR: invalid scanner passed preflight" >&2
    exit 1
  fi
  [[ ! -e "$probe/command-state" ]]
  agent-dispatcher init --state "$probe/state" --policy "$probe/policy.json"
  agent-dispatcher status --state "$probe/state" | jq -e '.version == 3 and .records == {}' >/dev/null
  [[ $(stat -c %a "$probe/state") == 700 ]]
  agent-dispatcher inspect --state "$probe/state" | jq -e '
    .repo == "example/repo" and .policy_active and .lock == "idle"
    and .max_tasks == 0 and .records == {} and (.task_limit_reached | not)
  ' >/dev/null
  # Exercise the installed launcher from outside the policy workspace.
  # A synthetic ambient credential must be rejected before any network call.
  if launch_output=$(cd "$probe" && GH_TOKEN=fixture-not-a-token agent-dispatcher start --state "$probe/state" 2>&1); then
    echo "ERROR: Dispatcher start accepted ambient credentials" >&2
    exit 1
  fi
  grep -Fq 'ambient GitHub credential is set in GH_TOKEN' <<<"$launch_output"
  agent-dispatcher status --state "$probe/state" | jq -e '.records == {}' >/dev/null
  agent-dispatcher stop --state "$probe/state"
  agent-dispatcher inspect --state "$probe/state" | jq -e '(.policy_active | not)' >/dev/null
  if agent-dispatcher start --state "$probe/state" >/dev/null 2>&1; then
    echo "ERROR: stopped Dispatcher accepted start" >&2
    exit 1
  fi
  if agent-dispatcher run --state "$probe/state" >/dev/null 2>&1; then
    echo "ERROR: stopped Dispatcher accepted execution" >&2
    exit 1
  fi
  # Exercise the installed supervisor CLI without any real App credentials.
  # All grants are revoked before starting the synthetic idle process, so
  # this covers local lifecycle/STOP only, not authenticated task execution.
  jq '.state_storage = "persistent"' "$probe/command.json" > "$probe/grant.json"
  root="$probe/supervisor"
  first=$(agent-dispatcher supervisor-init --state "$root" --policy "$probe/grant.json")
  first=${first#GRANT_ID=}
  [[ $first =~ ^[0-9a-f]{32}$ && $(stat -c %a "$root") == 700 ]]
  jq '.issue = 2' "$probe/grant.json" > "$probe/next-grant.json"
  second=$(agent-dispatcher grant-add --state "$root" --policy "$probe/next-grant.json")
  second=${second#GRANT_ID=}
  [[ $second =~ ^[0-9a-f]{32}$ && $first != "$second" ]]
  agent-dispatcher supervisor-status --state "$root" | jq -e --arg first "$first" --arg second "$second" '
    .repo == "example/repo" and .lock == "idle"
    and [.grants[].grant_id] == [$first, $second]
    and all(.grants[]; .authorization_gate_open and .reserved == 0)
  ' >/dev/null
  # Use the installed CLI on a pseudo-terminal and a pipe with the same
  # offline fixture. The snapshots must never execute their suggested commands.
  check_terminal_summary() (
    export AGENT_DISPATCHER_STATE_ROOT="$root" TERM=xterm-256color
    unset NO_COLOR
    styled=$(script -qec 'agent-dispatcher summary' /dev/null </dev/null | tr -d '\r')
    [[ $styled == *$'\033['* && $styled == *"$1"* ]]
    printf '%s\n' "$styled"
    plain=$(agent-dispatcher summary)
    [[ $plain != *$'\033'* && $plain == *"$1"* ]]
    [[ $(script -qec 'agent-dispatcher summary --plain' /dev/null </dev/null | tr -d '\r') == "$plain" ]]
    [[ $(NO_COLOR=1 script -qec 'agent-dispatcher summary' /dev/null </dev/null | tr -d '\r') == "$plain" ]]
    [[ $(TERM=dumb script -qec 'agent-dispatcher summary' /dev/null </dev/null | tr -d '\r') == "$plain" ]]
    agent-dispatcher summary --json | jq -S . > "$probe/summary.json"
    agent-dispatcher supervisor-status --state "$root" | jq -S . > "$probe/status.json"
    cmp "$probe/summary.json" "$probe/status.json"
  )
  check_terminal_summary 'Start required'
  # A managed grant must not run through the old session entrypoint.
  if agent-dispatcher run --state "$root/grant-$first" >/dev/null 2>&1; then
    echo "ERROR: managed grant accepted legacy execution" >&2
    exit 1
  fi
  if launch_output=$(GH_TOKEN=fixture-not-a-token agent-dispatcher supervisor-start --state "$root" 2>&1); then
    echo "ERROR: supervisor accepted ambient credentials" >&2
    exit 1
  fi
  grep -Fq 'ambient GitHub credential is set in GH_TOKEN' <<<"$launch_output"
  agent-dispatcher grant-revoke --state "$root" --grant "$first"
  agent-dispatcher grant-revoke --state "$root" --grant "$second"
  check_terminal_summary 'No active authorization'
  # Measure the existing fixture only. No extra sleep or timing threshold.
  supervisor_start_ms=$(date +%s%3N)
  env -u GH_TOKEN -u GITHUB_TOKEN -u GH_ENTERPRISE_TOKEN -u GITHUB_ENTERPRISE_TOKEN \
    AGENT_GITHUB_PROFILE=dispatcher AGENT_GITHUB_REPOSITORY=example/repo \
    AGENT_GITHUB_BOT_ID=2 'AGENT_GITHUB_BOT_LOGIN=fixture[bot]' \
    timeout 20s agent-dispatcher supervisor-run --state "$root" &
  supervisor_pid=$!
  # Wait for ACTIVE without acquiring either supervisor/inventory lock.
  # supervisor-status probes the root lock and can race a nonblocking start.
  ready=0
  for _ in $(seq 1 100); do
    if [[ -f "$root/daemon.json" ]] && jq -e '.phase == "ACTIVE"' "$root/daemon.json" >/dev/null; then
      supervisor_ready_ms=$(date +%s%3N)
      ready=1
      break
    fi
    if ! kill -0 "$supervisor_pid" 2>/dev/null; then
      wait "$supervisor_pid" || :
      echo "ERROR: idle supervisor exited before ACTIVE" >&2
      exit 1
    fi
    sleep 0.1
  done
  if [[ $ready != 1 ]]; then
    echo "ERROR: idle supervisor did not reach ACTIVE" >&2
    agent-dispatcher supervisor-stop --state "$root"
    wait "$supervisor_pid" || :
    exit 1
  fi
  agent-dispatcher supervisor-status --state "$root" | jq -e '
    .lifecycle.phase == "ACTIVE" and .lock == "locked_or_unavailable"
    and all(.grants[]; (.authorization_gate_open | not))
  ' >/dev/null
  agent-dispatcher supervisor-stop --state "$root"
  wait "$supervisor_pid"
  agent-dispatcher supervisor-status --state "$root" | jq -e '
    .stopped and .lock == "idle" and .lifecycle.phase == "EXITED"
    and .lifecycle.transport.attempts == 0
    and all(.grants[]; .reserved == 0 and (.authorization_gate_open | not))
  ' >/dev/null
  jq -ce --argjson ready_ms "$((supervisor_ready_ms - supervisor_start_ms))" '
    select(.phase == "EXITED" and .dispatcher_resources != null and .transport.attempts == 0)
    | {fixture: "revoked-grants", ready_observed_ms: $ready_ms, started_at, ended_at,
       dispatcher_resources, wrapper_attempts: .transport.attempts}
  ' "$root/daemon.json"
  check_terminal_summary 'Recovery needs review'
  agent-dispatcher supervisor-recover --state "$root"
  agent-dispatcher supervisor-status --state "$root" | jq -e '
    (.stopped | not) and .lock == "idle"
    and all(.grants[]; (.authorization_gate_open | not))
  ' >/dev/null
  git -C "$probe/work" init -q
  mkdir "$probe/work/.cache"
  printf data >"$probe/work/.cache/probe"
  agent-dispatcher workspace --state "$root" --json | jq -e '
    .lock == "idle" and any(.assets[]; .kind == "cache" and .bytes == 4)
    and any(.assets[]; .kind == "worktree" and .usage == "anchor")
  ' >/dev/null
)

export AGENT_GITHUB_API_URL=https://example.invalid
# shellcheck source=/dev/null
source /usr/local/lib/agent-dev/github-auth-lib.sh
[[ $AGENT_GITHUB_API_URL == https://api.github.com ]]

# Offline authorization header transport and advisory revocation. Only
# synthetic fixtures; no network or real credentials.
(
  # shellcheck disable=SC2317,SC2329
  agent_github_curl() {
    [[ $1 == --header && $2 == @- && $# == 3 && $3 == https://example.invalid ]]
    local header
    IFS= read -r header
    [[ $header == 'Authorization: Bearer fixture-value' ]]
  }
  agent_github_authorized_curl fixture-value https://example.invalid
  # shellcheck disable=SC2317,SC2329
  agent_github_revoke_token() { return 1; }
  warning=$(agent_github_revoke_after_use fixture-value 2>&1)
  [[ $warning == AGENT_GITHUB_TOKEN_REVOCATION_UNCONFIRMED ]]
  # shellcheck disable=SC2317,SC2329
  agent_github_revoke_token() { return 0; }
  [[ -z $(agent_github_revoke_after_use fixture-value 2>&1) ]]
)

# Offline scoped-token request and response verification. No real token.
(
  # shellcheck disable=SC2034,SC2317,SC2329
  agent_github_load_profile() { AGENT_GITHUB_APP_ID=1; AGENT_GITHUB_KEY_PATH=/fixture; }
  # shellcheck disable=SC2317,SC2329
  agent_github_validate_private_key() { :; }
  # shellcheck disable=SC2317,SC2329
  agent_github_jwt() { printf '%s\n' fixture-jwt; }
  # shellcheck disable=SC2317,SC2329
  agent_github_installation_id() { printf '%s\n' 123; }
  # shellcheck disable=SC2317,SC2329
  agent_github_authorized_curl() {
    local arg request=
    while (($#)); do
      arg=$1
      shift
      if [[ $arg == --data ]]; then
        request=$1
        shift
      fi
    done
    jq -e '.repositories == ["repo"] and .permissions == {metadata:"read",issues:"write",pull_requests:"write"}' <<<"$request" >/dev/null || return 1
    printf '%s\n' '{"token":"fixture-secret","permissions":{"metadata":"read","issues":"write","pull_requests":"write"}}'
  }
  [[ $(agent_github_operation_token dispatcher example/repo api-comment) == fixture-secret ]]
  if unscoped=$(agent_github_operation_token dispatcher example/repo '' 2>/dev/null); then
    echo 'ERROR: unscoped Dispatcher operation accepted' >&2
    exit 1
  fi
  [[ -z $unscoped ]]
  # Each read purpose has only the permission needed by that operation.
  [[ $(agent_github_permission_scope dispatcher metadata-read) == '{"metadata":"read"}' ]]
  [[ $(agent_github_permission_scope dispatcher issues-read) == '{"metadata":"read","issues":"read"}' ]]
  [[ $(agent_github_permission_scope dispatcher contents-read) == '{"metadata":"read","contents":"read"}' ]]
  [[ $(agent_github_permission_scope dispatcher pull-requests-read) == '{"metadata":"read","pull_requests":"read"}' ]]
  [[ $(agent_github_permission_scope dispatcher git-fetch) == '{"metadata":"read","contents":"read"}' ]]
  [[ $(agent_github_permission_scope dispatcher git-push) == '{"metadata":"read","contents":"write"}' ]]
  [[ $(agent_github_permission_scope dispatcher api-comment) == '{"metadata":"read","issues":"write","pull_requests":"write"}' ]]
  [[ $(agent_github_permission_scope dispatcher publication-check) == '{"metadata":"read","contents":"write","issues":"write","pull_requests":"write"}' ]]
  [[ -z $(agent_github_permission_scope claude '') ]]
  if (agent_github_permission_scope claude api-comment) >/dev/null 2>&1; then
    echo 'ERROR: non-Dispatcher scope accepted' >&2
    exit 1
  fi
  # shellcheck disable=SC2317,SC2329
  agent_github_authorized_curl() {
    printf '%s\n' '{"token":"fixture-secret","permissions":{"metadata":"read","issues":"write","pull_requests":"write","contents":"write"}}'
  }
  # shellcheck disable=SC2317,SC2329
  agent_github_revoke_token() { [[ $1 == fixture-secret ]]; }
  if scoped=$(agent_github_operation_token dispatcher example/repo api-comment 2>/dev/null); then
    echo 'ERROR: unexpectedly broad token accepted' >&2
    exit 1
  fi
  [[ -z $scoped ]]
)

# Offline effective permission projection: no raw token or unexpected fields.
(
  # Called indirectly by the installed library's permission probe.
  # shellcheck disable=SC2317,SC2329
  agent_github_mint_response() {
    printf '%s\n' '{"token":"fixture-secret","permissions":{"issues":"write","pull_requests":"read","metadata":"read","unexpected":"fixture-secret"}}'
  }
  # shellcheck disable=SC2317,SC2329
  agent_github_revoke_token() { [[ $1 == fixture-secret ]]; }
  permissions=$(agent_github_probe_permissions dispatcher example/repo '')
  jq -e '.contents == "" and .pull_requests == "read" and .metadata == "read" and .issues == "write" and .actions == "" and (keys | length == 5)' <<<"$permissions" >/dev/null
  [[ $permissions != *fixture-secret* ]]
  # shellcheck disable=SC2317,SC2329
  agent_github_revoke_token() { return 1; }
  if permissions=$(agent_github_probe_permissions dispatcher example/repo '' 2>/dev/null); then
    echo 'ERROR: permission probe accepted failed revocation' >&2
    exit 1
  fi
  [[ -z $permissions ]]
)

agent_github_set_repo_full_name 'vnzzzz/example-repo'
[[ $AGENT_GITHUB_REPO_OWNER == vnzzzz ]]
[[ $AGENT_GITHUB_REPO_NAME == example-repo ]]
[[ $AGENT_GITHUB_REPO_FULL_NAME == vnzzzz/example-repo ]]
if (agent_github_set_repo_full_name 'vnzzzz/example/repo') >/dev/null 2>&1; then
  echo 'ERROR: repository parser accepted a multi-segment repository path.' >&2
  exit 1
fi

tmp_repo=$(mktemp -d)
trap 'rm -rf "$tmp_repo"' EXIT
git -C "$tmp_repo" init -q
git -C "$tmp_repo" remote add origin http://github.com/vnzzzz/example-repo.git
if (cd "$tmp_repo" && agent_github_current_repo) >/dev/null 2>&1; then
  echo 'ERROR: insecure HTTP GitHub origin was accepted.' >&2
  exit 1
fi
rm -rf "$tmp_repo"
trap - EXIT

# Persistent storage is explicit; a separate volume must be mounted.
mountpoint -q /var/lib/agentic-dev/github-apps
AGENT_GITHUB_APP_STORAGE=persistent agent-github-auth configure persistence-test 123456 >/dev/null
persistent_profile=/var/lib/agentic-dev/github-apps/persistence-test
[[ $(stat -c '%a' "$persistent_profile") == 700 ]]
[[ $(stat -c '%a' "$persistent_profile/config.json") == 600 ]]
[[ $(jq -r '.app_id' "$persistent_profile/config.json") == 123456 ]]
[[ $(stat -c '%u:%a' /var/lib/agentic-dev/github-apps) == "$(id -u):700" ]]
# Nonempty volume with wrong mode must not be silently repaired.
chmod 0755 /var/lib/agentic-dev/github-apps
if AGENT_GITHUB_APP_STORAGE=persistent agent-github-auth configure persistence-test 999999 >/dev/null 2>&1; then
  echo 'ERROR: insecure nonempty credential volume accepted.' >&2
  exit 1
fi
[[ $(stat -c '%a' /var/lib/agentic-dev/github-apps) == 755 ]]
[[ $(jq -r '.app_id' "$persistent_profile/config.json") == 123456 ]]
chmod 0700 /var/lib/agentic-dev/github-apps
[[ ! -e "$HOME/.config/agent-dev/github-apps/persistence-test" ]]
if AGENT_GITHUB_APP_STORAGE=persistent agent-github-auth configure .. 123456 >/dev/null 2>&1; then
  echo 'ERROR: path traversal profile accepted.' >&2
  exit 1
fi
if AGENT_GITHUB_APP_STORAGE=invalid agent-github-auth configure persistence-test 123456 >/dev/null 2>&1; then
  echo 'ERROR: invalid storage mode accepted.' >&2
  exit 1
fi
rm "$persistent_profile/config.json"
rmdir "$persistent_profile"

agent-github-auth configure claude 123456 >/dev/null
profile_dir="$HOME/.config/agent-dev/github-apps/claude"
config_path="$profile_dir/config.json"
[[ -f $config_path ]]
[[ $(jq -r '.app_id' "$config_path") == 123456 ]]
if jq -e 'has("app_slug")' "$config_path" >/dev/null; then
  echo 'ERROR: GitHub App slug must not be stored in profile config.' >&2
  exit 1
fi

ambient_output=$(GH_TOKEN=human-test-token agent-github-auth claude -- true 2>&1 || true)
grep -q 'ambient GitHub credential is set in GH_TOKEN' <<<"$ambient_output"

symlink_target=$(mktemp -d)
ln -s "$symlink_target" "$HOME/.config/agent-dev/github-apps/symlink-profile"
if agent-github-auth configure symlink-profile 123456 >/dev/null 2>&1; then
  echo 'ERROR: symlinked GitHub App profile directory was accepted.' >&2
  exit 1
fi
rm "$HOME/.config/agent-dev/github-apps/symlink-profile"
rm -rf "$symlink_target"

profile_backup=$(mktemp -d)
profile_redirect=$(mktemp -d)
rmdir "$profile_backup"
mv "$profile_dir" "$profile_backup"
cp -a "$profile_backup/." "$profile_redirect/"
ln -s "$profile_redirect" "$profile_dir"
if (agent_github_load_profile claude) >/dev/null 2>&1; then
  echo 'ERROR: profile load accepted a symlink inserted after configuration.' >&2
  exit 1
fi
rm "$profile_dir"
mv "$profile_backup" "$profile_dir"
rm -rf "$profile_redirect"

key_target=$(mktemp)
chmod 0600 "$key_target"
ln -s "$key_target" "$profile_dir/private-key.pem"
if (agent_github_validate_private_key "$profile_dir/private-key.pem") >/dev/null 2>&1; then
  echo 'ERROR: symlinked GitHub App private key was accepted.' >&2
  exit 1
fi
rm "$profile_dir/private-key.pem" "$key_target"

if agent-github-auth claude -- true >/dev/null 2>&1; then
  echo 'ERROR: GitHub App auth must fail closed when the private key is not configured.' >&2
  exit 1
fi

fake_bin=$(mktemp -d)
cat >"$fake_bin/curl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "${1:-}"
EOF
chmod 0755 "$fake_bin/curl"
[[ $(PATH="$fake_bin:$PATH" agent_github_curl --version) == -q ]]
rm -rf "$fake_bin"

export AGENT_GITHUB_PROFILE=claude
export AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo
ghe_host_output=$(/usr/local/lib/agent-dev/auth-bin/gh api --hostname tenant.ghe.com /user 2>&1 || true)
grep -q 'refuses non-github.com --hostname target' <<<"$ghe_host_output"
ghe_repo_output=$(/usr/local/lib/agent-dev/auth-bin/gh repo view -R tenant.ghe.com/example/repo 2>&1 || true)
grep -q 'refuses non-github.com repository host' <<<"$ghe_repo_output"
ghe_short_host_output=$(/usr/local/lib/agent-dev/auth-bin/gh auth status -h tenant.ghe.com 2>&1 || true)
grep -q 'refuses non-github.com -h target' <<<"$ghe_short_host_output"
ghe_joined_host_output=$(/usr/local/lib/agent-dev/auth-bin/gh auth status -htenant.ghe.com 2>&1 || true)
grep -q 'refuses non-github.com -h target' <<<"$ghe_joined_host_output"
auth_token_output=$(/usr/local/lib/agent-dev/auth-bin/gh auth token 2>&1 || true)
grep -q 'gh auth token is disabled in GitHub App session' <<<"$auth_token_output"
unset AGENT_GITHUB_PROFILE AGENT_GITHUB_REPOSITORY

# Authenticated Git tests reproduce the activation helper reset exactly.
export GIT_CONFIG_COUNT=2
export GIT_CONFIG_KEY_0=credential.helper
export GIT_CONFIG_VALUE_0=''
export GIT_CONFIG_KEY_1=credential.helper
export GIT_CONFIG_VALUE_1='!agent-github-credential'

header_repo=$(mktemp -d)
git -C "$header_repo" init -q
git -C "$header_repo" config --local \
  'http.https://github.com/vnzzzz/example-repo.git/info/refs.extraHeader' \
  'Authorization: human-test-token'
header_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  ls-remote https://github.com/vnzzzz/example-repo.git 2>&1 || true)
grep -q 'refuses configured Git HTTP Authorization extraHeader' <<<"$header_output"
git -C "$header_repo" config --unset-all \
  'http.https://github.com/vnzzzz/example-repo.git/info/refs.extraHeader'

# Lower-precedence URL-specific helpers are also cleared by activation's empty helper.
git -C "$header_repo" config --local \
  'credential.https://github.com/vnzzzz/example-repo.git.helper' \
  '!human-helper'
url_helper_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  ls-remote https://github.com/vnzzzz/example-repo.git 2>&1 || true)
if grep -q 'refuses configured Git credential helper' <<<"$url_helper_output"; then
  echo 'ERROR: reset URL-specific Git credential helper was treated as active.' >&2
  exit 1
fi
grep -q 'GitHub App private key must be a regular file' <<<"$url_helper_output"
git -C "$header_repo" config --unset-all \
  'credential.https://github.com/vnzzzz/example-repo.git.helper'

# Generic system/global/local helpers must likewise be ignored after the reset.
git -C "$header_repo" config --local credential.helper '!human-helper'
reset_helper_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  ls-remote https://github.com/vnzzzz/example-repo.git 2>&1 || true)
if grep -q 'refuses configured Git credential helper' <<<"$reset_helper_output"; then
  echo 'ERROR: reset lower-precedence Git credential helper was treated as active.' >&2
  exit 1
fi
grep -q 'GitHub App private key must be a regular file' <<<"$reset_helper_output"

# A helper added after activation's reset remains active and must be rejected.
late_helper_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  -c 'credential.helper=!human-helper' \
  ls-remote https://github.com/vnzzzz/example-repo.git 2>&1 || true)
grep -q 'refuses configured Git credential helper' <<<"$late_helper_output"
git -C "$header_repo" config --unset-all credential.helper

cli_header_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  -c 'http.https://github.com/vnzzzz/example-repo.git/info/refs.extraHeader=Authorization: human-test-token' \
  ls-remote https://github.com/vnzzzz/example-repo.git 2>&1 || true)
grep -q 'refuses configured Git HTTP Authorization extraHeader' <<<"$cli_header_output"

embedded_url_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" \
  push https://human:human-test-token@github.com/vnzzzz/example-repo.git HEAD 2>&1 || true)
grep -q 'refuses HTTP Git URLs with embedded credentials' <<<"$embedded_url_output"

git -C "$header_repo" remote add origin https://github.com/vnzzzz/example-repo.git
git -C "$header_repo" remote set-url --push origin \
  https://human:human-test-token@github.com/vnzzzz/example-repo.git
remote_url_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" push origin HEAD 2>&1 || true)
grep -q 'refuses HTTP Git URLs with embedded credentials' <<<"$remote_url_output"
git -C "$header_repo" remote set-url --push origin https://github.com/vnzzzz/example-repo.git

git -C "$header_repo" config alias.publish push
alias_output=$(AGENT_GITHUB_PROFILE=claude \
  AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo \
  /usr/local/lib/agent-dev/auth-bin/git -C "$header_repo" publish origin HEAD 2>&1 || true)
grep -q "Git alias 'publish' is not supported in GitHub App session" <<<"$alias_output"
git -C "$header_repo" config --unset alias.publish
rm -rf "$header_repo"

unset GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0 GIT_CONFIG_KEY_1 GIT_CONFIG_VALUE_1

export AGENT_GITHUB_PROFILE=claude
export AGENT_GITHUB_REPOSITORY=vnzzzz/example-repo
export AGENT_GITHUB_GIT_TOKEN=test-installation-token
credential=$(printf 'protocol=https\nhost=github.com\npath=vnzzzz/example-repo.git\n\n' | agent-github-credential get)
grep -q '^username=x-access-token$' <<<"$credential"
grep -q '^password=test-installation-token$' <<<"$credential"
[[ -z $(printf 'protocol=https\nhost=github.com\n\n' | agent-github-credential get) ]]
[[ -z $(printf 'protocol=https\nhost=github.com\npath=vnzzzz/other-repo.git\n\n' | agent-github-credential get) ]]
[[ -z $(printf 'protocol=https\nhost=ghe.example\npath=vnzzzz/example-repo.git\n\n' | agent-github-credential get) ]]
unset AGENT_GITHUB_PROFILE AGENT_GITHUB_REPOSITORY AGENT_GITHUB_GIT_TOKEN

grep -Fq 'mktemp -d' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'GH_CONFIG_DIR=' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'GH_HOST=github.com' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'GH_REPO=' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'GH_PROMPT_DISABLED=1' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'assert_github_com_command_target' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'assert_safe_git_credentials' /usr/local/lib/agent-dev/auth-bin/git
grep -Fq 'assert_safe_git_urls' /usr/local/lib/agent-dev/auth-bin/git
grep -Fq 'assert_not_git_alias' /usr/local/lib/agent-dev/auth-bin/git
grep -Fq 'trap cleanup EXIT' /usr/local/lib/agent-dev/auth-bin/gh
grep -Fq 'trap cleanup EXIT' /usr/local/lib/agent-dev/auth-bin/git
grep -Fq 'auth status --json hosts' /usr/local/bin/agent-github-auth
grep -Fq 'agent_github_curl --fail' /usr/local/lib/agent-dev/github-auth-lib.sh
grep -Fq "command curl -q --proto '=https'" /usr/local/lib/agent-dev/github-auth-lib.sh

printf 'agent-dev Feature validation passed.\n'
