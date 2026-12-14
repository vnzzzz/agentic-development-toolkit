#!/usr/bin/env bash
set -Eeuo pipefail

# agent-dev currently supports GitHub.com only. Do not inherit an API endpoint
# from the caller: App JWTs and installation tokens must never be sent to an
# arbitrary host through an environment override.
AGENT_GITHUB_API_URL=https://api.github.com
AGENT_GITHUB_API_VERSION=2026-03-10
AGENT_GITHUB_REAL_GIT=/usr/local/lib/agent-dev/real-bin/git

agent_github_die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

agent_github_validate_profile_name() {
  local profile=${1:-}
  [[ $profile =~ ^[A-Za-z0-9._-]+$ && $profile != . && $profile != .. ]] || agent_github_die "invalid GitHub App profile name: ${profile:-<empty>}"
}

agent_github_apps_root() {
  case ${AGENT_GITHUB_APP_STORAGE:-volatile} in
    volatile) printf '%s/.config/agent-dev/github-apps\n' "$HOME" ;;
    persistent)
      mountpoint -q /var/lib/agentic-dev/github-apps || agent_github_die 'GitHub App volume is not mounted'
      printf '%s\n' /var/lib/agentic-dev/github-apps
      ;;
    *) agent_github_die 'invalid AGENT_GITHUB_APP_STORAGE (expected volatile or persistent)' ;;
  esac
}

agent_github_profile_dir() {
  local profile=$1 root
  agent_github_validate_profile_name "$profile"
  root=$(agent_github_apps_root) || exit 1
  printf '%s/%s\n' "$root" "$profile"
}

agent_github_config_path() {
  local profile=$1
  local dir
  dir=$(agent_github_profile_dir "$profile") || exit 1
  printf '%s/config.json\n' "$dir"
}

agent_github_key_path() {
  local profile=$1
  local dir
  dir=$(agent_github_profile_dir "$profile") || exit 1
  printf '%s/private-key.pem\n' "$dir"
}

agent_github_assert_no_symlink_components() {
  local path=$1 current

  [[ $path == /* ]] || agent_github_die "credential path must be absolute: $path"
  current=$path
  while [[ $current != / ]]; do
    [[ ! -L $current ]] || agent_github_die "GitHub App credential path must not contain symlinks: $current"
    current=$(dirname "$current")
  done
}

# First-use initialization only. Never repair or chown an existing credential tree.
agent_github_prepare_persistent_storage() {
  local apps existing
  local -a admin=()
  apps=$(agent_github_apps_root) || exit 1
  [[ ${AGENT_GITHUB_APP_STORAGE:-volatile} == persistent ]] || \
    agent_github_die 'persistent storage mode required'
  agent_github_assert_no_symlink_components "$apps"
  if [[ $(stat -c '%u:%a' "$apps") == "$(id -u):700" ]]; then
    return
  fi
  if [[ $(id -u) -ne 0 ]]; then
    admin=(sudo -n)
  fi
  existing=$("${admin[@]}" find "$apps" -mindepth 1 -maxdepth 1 -print -quit) || \
    agent_github_die 'cannot inspect GitHub App volume'
  [[ -z $existing ]] || \
    agent_github_die 'existing GitHub App volume ownership/mode mismatch; Owner intervention required'
  "${admin[@]}" chown "$(id -u):$(id -g)" "$apps"
  "${admin[@]}" chmod 0700 "$apps"
}

agent_github_validate_profile_storage() {
  local profile=$1 config_root apps_root profile_dir config_path dir mode owner_uid

  apps_root=$(agent_github_apps_root) || exit 1
  config_root=$(dirname "$apps_root")
  profile_dir=$(agent_github_profile_dir "$profile") || exit 1
  config_path=$(agent_github_config_path "$profile") || exit 1

  local -a directories=("$apps_root" "$profile_dir")
  if [[ ${AGENT_GITHUB_APP_STORAGE:-volatile} == volatile ]]; then
    directories=("$config_root" "${directories[@]}")
  fi
  agent_github_assert_no_symlink_components "$config_path"
  for dir in "${directories[@]}"; do
    [[ -d $dir ]] || agent_github_die "GitHub App credential directory is missing: $dir"
    mode=$(stat -c '%a' "$dir")
    owner_uid=$(stat -c '%u' "$dir")
    [[ $mode == 700 ]] || agent_github_die "GitHub App credential directory must have mode 0700: $dir (current: $mode)"
    [[ $owner_uid == "$(id -u)" ]] || agent_github_die "GitHub App credential directory must be owned by the current user: $dir"
  done

  [[ -f $config_path ]] || agent_github_die "GitHub App profile config is missing: $config_path"
  mode=$(stat -c '%a' "$config_path")
  owner_uid=$(stat -c '%u' "$config_path")
  [[ $mode == 600 ]] || agent_github_die "GitHub App profile config must have mode 0600: $config_path (current: $mode)"
  [[ $owner_uid == "$(id -u)" ]] || agent_github_die "GitHub App profile config must be owned by the current user: $config_path"
}

agent_github_load_profile() {
  local profile=$1
  local config_path

  agent_github_validate_profile_name "$profile"
  agent_github_validate_profile_storage "$profile"
  config_path=$(agent_github_config_path "$profile")

  jq -e . "$config_path" >/dev/null 2>&1 || agent_github_die "invalid JSON config: $config_path"

  AGENT_GITHUB_APP_ID=$(jq -er '.app_id | tostring | select(test("^[0-9]+$"))' "$config_path") || \
    agent_github_die "config app_id must be numeric: $config_path"
  AGENT_GITHUB_KEY_PATH=$(agent_github_key_path "$profile")
}

agent_github_validate_private_key() {
  local key_path=$1
  local mode owner_uid

  agent_github_assert_no_symlink_components "$key_path"
  [[ -f $key_path ]] || agent_github_die "GitHub App private key must be a regular file: $key_path"
  mode=$(stat -c '%a' "$key_path")
  owner_uid=$(stat -c '%u' "$key_path")
  [[ $mode == 600 ]] || agent_github_die "private key must have mode 0600: $key_path (current: $mode)"
  [[ $owner_uid == "$(id -u)" ]] || agent_github_die "private key must be owned by the current user: $key_path"
  openssl pkey -in "$key_path" -check -noout >/dev/null 2>&1 || agent_github_die "private key is not a readable unencrypted PEM private key: $key_path"
}

agent_github_set_repo_full_name() {
  local full_name=$1 owner repo

  owner=${full_name%%/*}
  repo=${full_name#*/}
  [[ -n $owner && -n $repo && $repo != "$full_name" && $repo != */* ]] || \
    agent_github_die "invalid GitHub repository name: $full_name"
  [[ $owner =~ ^[A-Za-z0-9_.-]+$ && $repo =~ ^[A-Za-z0-9_.-]+$ ]] || \
    agent_github_die "invalid GitHub repository name: $full_name"

  AGENT_GITHUB_REPO_OWNER=$owner
  AGENT_GITHUB_REPO_NAME=$repo
  AGENT_GITHUB_REPO_FULL_NAME=$owner/$repo
}

agent_github_current_repo() {
  local remote path

  [[ -x $AGENT_GITHUB_REAL_GIT ]] || agent_github_die "real git binary is unavailable: $AGENT_GITHUB_REAL_GIT"
  remote=$($AGENT_GITHUB_REAL_GIT remote get-url origin 2>/dev/null) || agent_github_die "cannot resolve git remote 'origin'"

  case "$remote" in
    https://github.com/*)
      path=${remote#https://github.com/}
      ;;
    git@github.com:*)
      path=${remote#git@github.com:}
      ;;
    ssh://git@github.com/*)
      path=${remote#ssh://git@github.com/}
      ;;
    *)
      agent_github_die "origin must be an HTTPS or git@github.com GitHub.com repository URL: $remote"
      ;;
  esac

  path=${path%.git}
  agent_github_set_repo_full_name "$path"
}

agent_github_base64url() {
  openssl base64 -A | tr '+/' '-_' | tr -d '='
}

agent_github_jwt() {
  local app_id=$1 key_path=$2
  local now header payload encoded_header encoded_payload unsigned signature

  now=$(date +%s)
  header=$(jq -cn '{alg:"RS256",typ:"JWT"}')
  payload=$(jq -cn \
    --argjson iat "$((now - 60))" \
    --argjson exp "$((now + 540))" \
    --argjson iss "$app_id" \
    '{iat:$iat,exp:$exp,iss:$iss}')
  encoded_header=$(printf '%s' "$header" | agent_github_base64url)
  encoded_payload=$(printf '%s' "$payload" | agent_github_base64url)
  unsigned=$encoded_header.$encoded_payload
  signature=$(printf '%s' "$unsigned" | openssl dgst -sha256 -sign "$key_path" | agent_github_base64url)
  printf '%s.%s\n' "$unsigned" "$signature"
}

agent_github_curl() {
  # -q must be curl's first option so ~/.curlrc and CURL_HOME-selected config are
  # never loaded for requests that carry App JWTs or Installation Tokens.
  command curl -q --proto '=https' --proto-redir '=https' "$@"
}

# Keep bearer material out of the external curl argv. The only stdin
# consumer in these requests is the header reader (request JSON uses --data).
# This reduces incidental exposure, not same-UID access to process memory.
agent_github_authorized_curl() {
  local bearer=$1
  shift
  [[ -n $bearer && $bearer != *
  local jwt=$1 owner=$2 repo=$3
  local response installation_id

  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/repos/$owner/$repo/installation") || \
    agent_github_die "GitHub App is not installed for $owner/$repo or the App JWT was rejected"
  installation_id=$(jq -er '.id' <<<"$response") || agent_github_die "GitHub installation response did not contain an id"
  printf '%s\n' "$installation_id"
}

agent_github_mint_response() {
  local profile=$1 repo_full_name=$2
  local jwt installation_id request response

  [[ -n $repo_full_name ]] || agent_github_die 'repository is required when minting a GitHub App token'
  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"
  agent_github_set_repo_full_name "$repo_full_name"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  installation_id=$(agent_github_installation_id "$jwt" "$AGENT_GITHUB_REPO_OWNER" "$AGENT_GITHUB_REPO_NAME")
  request=$(jq -cn --arg repo "$AGENT_GITHUB_REPO_NAME" '{repositories:[$repo]}')
  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -X POST \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    -H 'Content-Type: application/json' \
    --data "$request" \
    "$AGENT_GITHUB_API_URL/app/installations/$installation_id/access_tokens") || \
    agent_github_die "failed to mint a repository-scoped GitHub App installation token for $AGENT_GITHUB_REPO_FULL_NAME"
  printf '%s\n' "$response"
}

agent_github_mint_token() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  printf '%s\n' "$token"
}

# Only this fixed permission projection leaves the function; never the raw
# response or token. Revoke before parsing/printing permission metadata.
agent_github_token_permissions() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  agent_github_revoke_token "$token" >/dev/null 2>&1 || agent_github_die 'permission probe token revocation failed'
  jq -ce 'def access: if . == "read" or . == "write" then . else "" end;
    .permissions | select(type == "object") |
    {contents: (.contents | access), pull_requests: (.pull_requests | access),
     metadata: (.metadata | access), issues: (.issues | access), actions: (.actions | access)}' <<<"$response" 2>/dev/null ||
    agent_github_die 'installation token permissions unavailable'
}

agent_github_revoke_token() {
  local token=$1
  agent_github_authorized_curl "$token" --fail --silent --show-error \
    -X DELETE \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/installation/token" >/dev/null
}

# Do not turn a completed remote operation into a retryable failure merely
# because revocation could not be confirmed. Never print token or raw errors.
agent_github_revoke_after_use() {
  if ! agent_github_revoke_token "$1" >/dev/null 2>&1; then
    printf '%s\n' 'AGENT_GITHUB_TOKEN_REVOCATION_UNCONFIRMED' >&2
  fi
  return 0
}

agent_github_bot_identity() {
  local profile=$1 jwt app_response app_id app_slug user_response bot_id bot_login expected_login

  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  app_response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/app") || \
    agent_github_die "cannot resolve metadata for authenticated GitHub App ID $AGENT_GITHUB_APP_ID"
  app_id=$(jq -er '.id | tostring | select(test("^[0-9]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a numeric id'
  [[ $app_id == "$AGENT_GITHUB_APP_ID" ]] || \
    agent_github_die "authenticated App ID mismatch: configured $AGENT_GITHUB_APP_ID, returned $app_id"
  app_slug=$(jq -er '.slug | strings | select(test("^[A-Za-z0-9-]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a valid slug'

  user_response=$(agent_github_curl --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/users/${app_slug}%5Bbot%5D") || \
    agent_github_die "cannot resolve GitHub App bot user for authenticated App slug: $app_slug"
  bot_id=$(jq -er '.id' <<<"$user_response") || agent_github_die "bot user response did not contain an id"
  bot_login=$(jq -er '.login' <<<"$user_response") || agent_github_die "bot user response did not contain a login"
  expected_login="${app_slug}[bot]"
  [[ $bot_login == "$expected_login" ]] || \
    agent_github_die "bot login mismatch for authenticated App: expected $expected_login, returned $bot_login"

  export AGENT_GITHUB_APP_SLUG=$app_slug
  export AGENT_GITHUB_BOT_ID=$bot_id
  export AGENT_GITHUB_BOT_LOGIN=$bot_login
  export AGENT_GITHUB_BOT_EMAIL=${bot_id}+${bot_login}@users.noreply.github.com
}
\r'* && $bearer != *
  local jwt=$1 owner=$2 repo=$3
  local response installation_id

  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/repos/$owner/$repo/installation") || \
    agent_github_die "GitHub App is not installed for $owner/$repo or the App JWT was rejected"
  installation_id=$(jq -er '.id' <<<"$response") || agent_github_die "GitHub installation response did not contain an id"
  printf '%s\n' "$installation_id"
}

agent_github_mint_response() {
  local profile=$1 repo_full_name=$2
  local jwt installation_id request response

  [[ -n $repo_full_name ]] || agent_github_die 'repository is required when minting a GitHub App token'
  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"
  agent_github_set_repo_full_name "$repo_full_name"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  installation_id=$(agent_github_installation_id "$jwt" "$AGENT_GITHUB_REPO_OWNER" "$AGENT_GITHUB_REPO_NAME")
  request=$(jq -cn --arg repo "$AGENT_GITHUB_REPO_NAME" '{repositories:[$repo]}')
  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -X POST \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    -H 'Content-Type: application/json' \
    --data "$request" \
    "$AGENT_GITHUB_API_URL/app/installations/$installation_id/access_tokens") || \
    agent_github_die "failed to mint a repository-scoped GitHub App installation token for $AGENT_GITHUB_REPO_FULL_NAME"
  printf '%s\n' "$response"
}

agent_github_mint_token() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  printf '%s\n' "$token"
}

# Only this fixed permission projection leaves the function; never the raw
# response or token. Revoke before parsing/printing permission metadata.
agent_github_token_permissions() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  agent_github_revoke_token "$token" >/dev/null 2>&1 || agent_github_die 'permission probe token revocation failed'
  jq -ce 'def access: if . == "read" or . == "write" then . else "" end;
    .permissions | select(type == "object") |
    {contents: (.contents | access), pull_requests: (.pull_requests | access),
     metadata: (.metadata | access), issues: (.issues | access), actions: (.actions | access)}' <<<"$response" 2>/dev/null ||
    agent_github_die 'installation token permissions unavailable'
}

agent_github_revoke_token() {
  local token=$1
  agent_github_authorized_curl "$token" --fail --silent --show-error \
    -X DELETE \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/installation/token" >/dev/null
}

agent_github_bot_identity() {
  local profile=$1 jwt app_response app_id app_slug user_response bot_id bot_login expected_login

  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  app_response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/app") || \
    agent_github_die "cannot resolve metadata for authenticated GitHub App ID $AGENT_GITHUB_APP_ID"
  app_id=$(jq -er '.id | tostring | select(test("^[0-9]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a numeric id'
  [[ $app_id == "$AGENT_GITHUB_APP_ID" ]] || \
    agent_github_die "authenticated App ID mismatch: configured $AGENT_GITHUB_APP_ID, returned $app_id"
  app_slug=$(jq -er '.slug | strings | select(test("^[A-Za-z0-9-]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a valid slug'

  user_response=$(agent_github_curl --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/users/${app_slug}%5Bbot%5D") || \
    agent_github_die "cannot resolve GitHub App bot user for authenticated App slug: $app_slug"
  bot_id=$(jq -er '.id' <<<"$user_response") || agent_github_die "bot user response did not contain an id"
  bot_login=$(jq -er '.login' <<<"$user_response") || agent_github_die "bot user response did not contain a login"
  expected_login="${app_slug}[bot]"
  [[ $bot_login == "$expected_login" ]] || \
    agent_github_die "bot login mismatch for authenticated App: expected $expected_login, returned $bot_login"

  export AGENT_GITHUB_APP_SLUG=$app_slug
  export AGENT_GITHUB_BOT_ID=$bot_id
  export AGENT_GITHUB_BOT_LOGIN=$bot_login
  export AGENT_GITHUB_BOT_EMAIL=${bot_id}+${bot_login}@users.noreply.github.com
}
\n'* ]] || \
    agent_github_die 'invalid authorization material'
  printf 'Authorization: Bearer %s\n' "$bearer" | agent_github_curl --header @- "$@"
}

agent_github_installation_id() {
  local jwt=$1 owner=$2 repo=$3
  local response installation_id

  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/repos/$owner/$repo/installation") || \
    agent_github_die "GitHub App is not installed for $owner/$repo or the App JWT was rejected"
  installation_id=$(jq -er '.id' <<<"$response") || agent_github_die "GitHub installation response did not contain an id"
  printf '%s\n' "$installation_id"
}

agent_github_mint_response() {
  local profile=$1 repo_full_name=$2
  local jwt installation_id request response

  [[ -n $repo_full_name ]] || agent_github_die 'repository is required when minting a GitHub App token'
  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"
  agent_github_set_repo_full_name "$repo_full_name"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  installation_id=$(agent_github_installation_id "$jwt" "$AGENT_GITHUB_REPO_OWNER" "$AGENT_GITHUB_REPO_NAME")
  request=$(jq -cn --arg repo "$AGENT_GITHUB_REPO_NAME" '{repositories:[$repo]}')
  response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -X POST \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    -H 'Content-Type: application/json' \
    --data "$request" \
    "$AGENT_GITHUB_API_URL/app/installations/$installation_id/access_tokens") || \
    agent_github_die "failed to mint a repository-scoped GitHub App installation token for $AGENT_GITHUB_REPO_FULL_NAME"
  printf '%s\n' "$response"
}

agent_github_mint_token() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  printf '%s\n' "$token"
}

# Only this fixed permission projection leaves the function; never the raw
# response or token. Revoke before parsing/printing permission metadata.
agent_github_token_permissions() {
  local response token
  response=$(agent_github_mint_response "$1" "$2") || return 1
  token=$(jq -er '.token | strings | select(length > 0)' <<<"$response" 2>/dev/null) || agent_github_die "GitHub token response did not contain a token"
  agent_github_revoke_token "$token" >/dev/null 2>&1 || agent_github_die 'permission probe token revocation failed'
  jq -ce 'def access: if . == "read" or . == "write" then . else "" end;
    .permissions | select(type == "object") |
    {contents: (.contents | access), pull_requests: (.pull_requests | access),
     metadata: (.metadata | access), issues: (.issues | access), actions: (.actions | access)}' <<<"$response" 2>/dev/null ||
    agent_github_die 'installation token permissions unavailable'
}

agent_github_revoke_token() {
  local token=$1
  agent_github_authorized_curl "$token" --fail --silent --show-error \
    -X DELETE \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/installation/token" >/dev/null
}

agent_github_bot_identity() {
  local profile=$1 jwt app_response app_id app_slug user_response bot_id bot_login expected_login

  agent_github_load_profile "$profile"
  agent_github_validate_private_key "$AGENT_GITHUB_KEY_PATH"

  jwt=$(agent_github_jwt "$AGENT_GITHUB_APP_ID" "$AGENT_GITHUB_KEY_PATH")
  app_response=$(agent_github_authorized_curl "$jwt" --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/app") || \
    agent_github_die "cannot resolve metadata for authenticated GitHub App ID $AGENT_GITHUB_APP_ID"
  app_id=$(jq -er '.id | tostring | select(test("^[0-9]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a numeric id'
  [[ $app_id == "$AGENT_GITHUB_APP_ID" ]] || \
    agent_github_die "authenticated App ID mismatch: configured $AGENT_GITHUB_APP_ID, returned $app_id"
  app_slug=$(jq -er '.slug | strings | select(test("^[A-Za-z0-9-]+$"))' <<<"$app_response") || \
    agent_github_die 'authenticated App response did not contain a valid slug'

  user_response=$(agent_github_curl --fail-with-body --silent --show-error \
    -H 'Accept: application/vnd.github+json' \
    -H "X-GitHub-Api-Version: $AGENT_GITHUB_API_VERSION" \
    "$AGENT_GITHUB_API_URL/users/${app_slug}%5Bbot%5D") || \
    agent_github_die "cannot resolve GitHub App bot user for authenticated App slug: $app_slug"
  bot_id=$(jq -er '.id' <<<"$user_response") || agent_github_die "bot user response did not contain an id"
  bot_login=$(jq -er '.login' <<<"$user_response") || agent_github_die "bot user response did not contain a login"
  expected_login="${app_slug}[bot]"
  [[ $bot_login == "$expected_login" ]] || \
    agent_github_die "bot login mismatch for authenticated App: expected $expected_login, returned $bot_login"

  export AGENT_GITHUB_APP_SLUG=$app_slug
  export AGENT_GITHUB_BOT_ID=$bot_id
  export AGENT_GITHUB_BOT_LOGIN=$bot_login
  export AGENT_GITHUB_BOT_EMAIL=${bot_id}+${bot_login}@users.noreply.github.com
}
