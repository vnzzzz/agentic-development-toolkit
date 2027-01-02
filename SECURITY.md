# Security Policy

[日本語](SECURITY.ja.md)

Because `agent-dev` handles credentials, it is intended for use only with trusted repositories. Code running as the same user inside an authenticated container can access credentials readable by that user.

## Invariants

- Do not include credentials, tokens, or authenticated configuration in Feature source, test fixtures, or GHCR artifacts.
- Do not bind mount host credential directories, SSH directories, or the Docker socket.
- Keep authentication state for Claude Code, Codex, and the human GitHub CLI separate.
- Do not reuse a human PAT or human `gh auth` credentials for an Agent identity.
- Use a dedicated GitHub App for each principal that performs GitHub writes. If the Dispatcher is the only GitHub write principal, local implementation Agents such as Claude or Codex do not need individual GitHub Apps. This is distinct from CLI service authentication.
- Do not store GitHub App private keys in the workspace, repository, GHCR artifacts, or shared volumes. Only the explicitly enabled dedicated per-Dev-Container GitHub App volume is permitted.
- Do not persist Installation Tokens to disk or credential stores.
- Users must configure GitHub App permissions and installation repository scope with least privilege.

## Host worker pilot

The [worker](docs/worker.md) trusts the host, Docker daemon, pinned image, baseline code and requesting Owner. Use a private state directory outside every checkout. Only the host gets the single-repository GitHub App installation token. Never expose the host home, Docker socket, production or delivery credentials, or database access to either container. Use an internal network with a separately managed egress allowlist for the implementation container. It can read its Claude credential. Do not run untrusted code. The verification container gets no service credentials, session or network. Review downstream workflows before enabling publication. Keep the App out of main bypass lists and require independent CI and Owner acceptance.

## Credential storage

Authentication state for Claude Code, Codex, and the human GitHub CLI is isolated in per-Dev-Container named volumes.

```text
agentic-dev-claude-${devcontainerId}
agentic-dev-codex-${devcontainerId}
agentic-dev-gh-${devcontainerId}
```

A Dispatcher-specific CLI home may be separated within the existing named volume. This is not OS-level isolation from processes running as the same UID. Copying credentials from the normal home is unnecessary. Installation Tokens are never persisted.

Named volumes are not secret vaults. Any principal that can control the same Docker daemon can access the volumes, so the Docker daemon is part of the trust boundary and the Agent Container does not mount the Docker socket.

To discard authentication state, delete the container and the corresponding volumes, and revoke sessions or tokens at the provider when necessary.

## GitHub Agent identity

Place each GitHub App private key at the following container-local path.

```text
~/.config/agent-dev/github-apps/<profile>/private-key.pem
```

The volatile path above is the default of the distributed Feature (`AGENT_GITHUB_APP_STORAGE=volatile`) and is lost on rebuild. The persistent path is `/var/lib/agentic-dev/github-apps/<profile>/`. The Toolkit's own `.devcontainer/devcontainer.json` explicitly selects `persistent`; this is not the Feature default. Authentication retention after rebuild has not been verified, so it is not guaranteed. Trusted consumers may explicitly select `AGENT_GITHUB_APP_STORAGE=persistent`, using only the dedicated `agentic-dev-github-apps-${devcontainerId}` volume mounted at `/var/lib/agentic-dev/github-apps`. Both config and key persist there until explicitly removed; Docker daemon access, backups and same-UID access remain risks. Do not share this volume across containers. Revoke the App key at GitHub if compromised; removing a volume does not revoke a key. No automatic migration or fallback between modes. Credential directories must be mode `0700`; configuration files and private keys must be mode `0600` and owned by the current user. Symlinks, including symlinks in intermediate path components, are rejected.

An `agent-github-auth` session fails closed to guarantee the following:

- Issue an Installation Token scoped only to the repository active at session start.
- Dispatcher fixed transport requests a finite purpose-specific permission set and verifies the mint response before use: metadata-only activation and repository metadata reads; separate Issues, Contents or Pull requests read scopes for the corresponding API endpoints; comment API (Issues write and Pull requests write; no Contents permission); Git fetch (Contents read); Git push (Contents write); scoped startup/publication checks. All include Metadata read. No Actions or Workflows permission is requested and no broad fallback is allowed. Ordinary manual wrapper operations for non-Dispatcher profiles use repository scope. The dedicated Dispatcher profile always requires an explicit operation purpose; only operator inspection can request an unscoped permission probe. Explicit operator `status`/unscoped `permissions` can still inspect the App's full effective grant, with immediate revocation. These are token-level guardrails, not a boundary against possession of the App private key.
- Do not coexist with ambient GitHub tokens or saved human `gh auth` accounts.
- Use temporary configuration for `gh`, and reject explicit targets other than `github.com` before issuing a token.
- Before issuing a token, reject authenticated Git operations when another Authorization header or credential helper is active.
- Do not fall back to GitHub SSH or interactive credential prompts.
- GitHub App API requests use HTTPS only and do not read user curl configuration.
- Bearer headers are supplied through curl stdin, not external process arguments. The `gh` child still receives its token through the environment; this is exposure reduction, not protection from the same UID.
- Normal Git/gh operation exit codes are preserved if token revocation cannot be confirmed. A fixed warning is emitted without raw errors or secrets; the detached lifecycle includes the count `revoke_unconfirmed` for observed transport warnings. Do not replay a remote write on that basis. Preflight revocation remains fail-closed. Forced termination can prevent cleanup.

These controls prevent accidental credential misuse; they do not sandbox processes running as the same user. Because an Agent process can read its private key, the GitHub App installation scope is the final repository boundary if the private key is compromised. Runtime token repository scope is defense in depth.

See [GitHub Agent identity](docs/github-agent-identity.md) for usage and GitHub App permissions.

## Dispatcher worker and outbound content

- The Claude worker runs with a dedicated, operator-provisioned `CLAUDE_CONFIG_DIR` (never the interactive home; credentials are not copied), `--setting-sources user,project`, flag settings that disable hooks, project MCP servers and claude.ai connectors, an explicitly empty strict MCP configuration, and a tool allowlist. The CLI's reported effective tools/MCP/plugins are checked after each run (only CLI-reported builtin plugins are allowed); unexpected evidence blocks publication. This is not preventive plugin isolation or independent provenance verification. When Bash is exposed, CLI-native read-only commands can run without explicit rules even in `dontAsk`; listed validation commands are additional explicit approvals, not an exclusive shell allowlist. Use a fixed `command` profile when agent-selected Bash is unnecessary. These are launch-enforced or observed controls for this CLI version, not an OS sandbox; managed settings, installed plugins and project instructions of the trusted repository remain operator trust. Codex keeps its dedicated `CODEX_HOME`, workspace-write sandbox, `approval_policy="never"` and disabled network.
- Before result publication and any associated candidate push, the exact outbound result body and the exact candidate commit delta (if pushed) are scanned with a fixed-version Gitleaks using its embedded rules in an isolated environment. Findings, scanner failure, timeout, incomplete scanner execution and uninspectable (non-text, oversize, non-regular) content block both the push and the comment fail-closed, without auto-redaction or bypass, without raw scanner output, and without replay. This reduces accidental exposure and is not proof of absence. The displayed report may be bounded and sanitized before the exact outbound body is scanned; this is not a secret-removal mechanism or proof that the original private report is safe. History, protected local stores and fixed-vocabulary status/reaction metadata are outside scan scope.

See [Dispatcher execution contract](docs/dispatcher-pilot.md#worker-isolation-and-outbound-secret-scan) for scope, limits and installation.

## Release supply chain

- Claude Code / Codex CLI default to the npm `latest` dist-tag; select exact versions for reproducible builds and record the installed versions for validation.
- Install Node.js and GitHub CLI from official Dev Container Features.
- Pin external GitHub Actions to full commit SHAs.
- Release workflows use only `contents: read` and `packages: write`, and do not use personal PATs.
- Treat each published exact Feature version as immutable.

[Shared Dev Container Feature](docs/dev-container-feature.md#release-workflow) is canonical for release behavior.

## Authoring boundary

The repository's own `.devcontainer/` uses only a published Feature and does not self-reference the Feature source under development. Do not add Docker socket mounts or privileged settings to the distributed Feature for real-container tests.

The Toolkit repository explicitly opts out of the outer Docker seccomp filter in its own `.devcontainer/devcontainer.json` to support Codex Linux bubblewrap. This is a trusted-development-container decision, not a default of the distributed Feature. It removes a defense-in-depth layer for **all** container processes. Do not add privileged mode, SYS_ADMIN, an AppArmor override, setuid bubblewrap or a Docker socket to compensate. Keep non-root execution, scoped credentials and the Codex internal sandbox enabled. Verify actual sandbox operation and write/network restrictions after relevant CLI or runtime changes; do not automatically fall back to unrestricted execution. See [OpenAI upstream rationale](https://github.com/openai/codex/pull/17547).

## Reporting

Do not paste credentials or confidential source into Issues. Share only the minimum information required to reproduce a problem and output with sensitive data removed.

## Supporting documents

- Feature contract: [docs/dev-container-feature.md](docs/dev-container-feature.md)
- GitHub Agent identity: [docs/github-agent-identity.md](docs/github-agent-identity.md)
- Repository change rules: [AGENTS.md](AGENTS.md)

### Repository security CI

The existing `security` workflow checks the committed source snapshot using the same pinned Gitleaks installer and embedded rules as the Dispatcher. The scanner receives neutral filenames, a clean environment, and no repository-controlled config or inline allow override. Non-regular, non-text and files over 2 MiB fail closed. Scanner output is discarded; only fixed outcome categories are logged. The real-scanner canary and coupled-publication tests run with the actual executable. This is a source-content check, not a scan of Git history, filenames, consumer data or generated artifacts. Fixed-version govulncheck checks reachable vulnerabilities for the Linux amd64 and arm64 Go builds; errors and reachable findings fail CI. zizmor reports medium findings for review, fails on high findings or tool errors, and does not require workflow write permissions.
