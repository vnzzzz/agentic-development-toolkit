# Shared Dev Container Feature

[日本語](dev-container-feature.ja.md)

`agent-dev` is a Dev Container Feature that installs existing tools and authentication configuration in a shared setup for development environments using Claude Code and Codex. Project-specific runtimes and dependencies remain in each consumer project.

## Scope

### Tools

| Installed component | Current setting | Version policy | Notes |
|---|---|---|---|
| Node.js | `22` | Latest in the 22 series | Installed from the `node:1` Feature[^3] |
| GitHub CLI | `latest` | Latest at build time | Installed from the `github-cli:1` Feature[^4] |
| Claude Code CLI | `latest` | Latest npm release at build time | Can be pinned with `claudeCodeVersion` |
| Codex CLI | `latest` | Latest npm release at build time | Can be pinned with `codexVersion` |
| Claude Code VS Code extension | `anthropic.claude-code` | Unpinned | Uses the Marketplace version[^5] |
| ChatGPT VS Code extension | `openai.chatgpt` | Unpinned | Uses the Marketplace version[^5] |
| [vnzzzz/agent-skills](https://github.com/vnzzzz/agent-skills) | Default branch | Unpinned | Installed for Claude Code / Codex at post-create time |
| `agent-dispatcher` | Bundled static Linux amd64/arm64 executable | Feature version | Opt-in Go Dispatcher; no extra runtime; automatic startup disabled by default ([lifecycle](dispatcher-lifecycle.md)) |
| Gitleaks | Bundled Linux amd64/arm64 upstream release | Dispatcher scanner version | Fixed upstream archive SHA-256; no consumer download or Go SDK |
| Base tools | OS package repository | Unpinned | `git`, `curl`, `jq`, `make`, `openssl`, `shellcheck`, `unzip`, `zip`, and others |

`src/agent-dev/devcontainer-feature.json` is canonical for the Claude Code / Codex CLI version options. Both default to the npm `latest` dist-tag; an exact version can still be specified. Installation verifies version equality when an exact version is requested.

`latest` is resolved **on each Dev Container build**, not on every start. Rebuilding the same locked Feature can therefore install newer CLI versions. Existing containers are not automatically updated, and Claude Code auto-updates remain disabled.

Both npm CLIs are installed as the Dev Container remote user into the Node Feature's npm global prefix. As that user, you can update them in a running container without `sudo`:

```bash
npm install --global @openai/codex@latest
npm install --global @anthropic-ai/claude-code@latest
```

This fixes npm ownership for **newly rebuilt containers** using agent-dev 1.2.1 or later. Existing containers built with 1.2.0 retain their root-owned packages until rebuilt with the released update.

The Node Feature's nvm-managed npm prefix remains unchanged; do not set `NPM_CONFIG_PREFIX` or a user `.npmrc` `prefix`, which can break `nvm use`. When exact CLI versions are configured, rebuilding restores those pinned versions even if a newer version was manually installed.

### Authentication

| Feature | Description |
|---|---|
| `agent-github-auth` | Uses GitHub Apps to separate GitHub operations and commit Author / Committer identities by Agent |
| Authentication volumes | Separates authentication state for Claude Code, Codex, and GitHub CLI |
| GitHub App configuration | Separates GitHub App configuration by Agent |

[SECURITY.md](../SECURITY.md) is canonical for security boundaries, including credential storage and lifetime. See [GitHub App authentication for agents](github-agent-identity.md) for GitHub App configuration.

### What the lockfile pins

`.devcontainer-lock.json` pins versions and digests for `agent-dev` and dependent Features. It does not pin tools resolved externally during Feature installation, `vnzzzz/agent-skills` fetched during post-create, or extensions from the VS Code Marketplace.[^6] Post-create records safe fields for each CLI: the actual CLI version, local marketplace checkout revision, installed plugin version, and plugin revision when the installed copy matches the clean Git checkout's `plugins/agent-skills` directory. Claude Code's observed empty root-level cache runtime directory `.in_use` may be excluded only if it is not a symlink, the installed record's `gitCommitSha` matches the checkout, and all other content matches. Regular files, nonempty directories, symlinks, and nested or source `.in_use` entries are not excluded. The marketplace revision is not the remote HEAD. Missing metadata, a non-Git/dirty source or an unmatched cache yields `unknown` for the unverified field; this is point-in-time installation evidence, not a lock or continuous integrity monitor. Raw source URLs, metadata and private paths are not printed. Latest defaults and the existing marketplace source override remain unchanged.

`agent-dev:1` does not automatically move to `2.x`.

The supported target is Debian / Ubuntu-based Linux amd64 or arm64 Dev Containers. See the official documentation for the Dev Container Feature specification.[^1][^2]

## Installation

Add the Feature to `features` in `.devcontainer/devcontainer.json`.

```json
{
  "name": "example-project",
  "image": "mcr.microsoft.com/devcontainers/base:bookworm",
  "features": {
    "ghcr.io/vnzzzz/agentic-development-toolkit/agent-dev:2": {}
  },
  "remoteUser": "vscode"
}
```

### Optional shared development services

Projects that use [docker-manager](https://github.com/vnzzzz/docker-manager/blob/main/docs/integration.md) can keep the integration in a separate Compose override. Leave it out for standalone development. Check the existing stack on the host with `docker compose ps` in its directory. Confirm the required network names and Keycloak health if used. If the stack is unavailable, leave the override disabled.

Follow the linked routing example for the target service only. Keep its default network, route to the container's listening port and check the URL from the host. For container-side names, check DNS from the calling service too. The Feature needs no Docker socket or admin credentials.

## Updating

Use the Dev Containers CLI to inspect and apply updates.

```bash
devcontainer outdated
devcontainer upgrade
```

After updating, review the `.devcontainer-lock.json` diff and rebuild the Dev Container.

## agent-dev versioning

`agent-dev` follows SemVer.

- patch: backward-compatible fixes
- minor: backward-compatible feature additions
- major: breaking changes that require consumer changes

Choose the next version for the integrated release relative to the last published Feature, based on the compatibility of all changes since that release, not the number of PRs. Multiple PRs may share the same unpublished candidate; do not bump it for each PR unless the overall compatibility classification changes. Development identity is the exact source commit SHA and its CI evidence, not the metadata version alone. Finalize the next version before dispatching release. A development checkout may retain the last published metadata version until a release candidate is selected; it is not proof that the checkout matches the published artifact.

Published exact versions are never overwritten. Do not publish intermediate versions merely to fill gaps.

<a id="release-workflow"></a>

## Development and release

Implementation lives under `src/agent-dev/`; real-container tests live under `test/agent-dev/`. Dispatcher requires the exact Go toolchain in `src/agent-dev/dispatcher-go/go.mod` only when building from source. `make test` builds the Dispatcher and packages the pinned upstream Gitleaks archives (see `scripts/install-gitleaks.sh`) for both architectures before running the Feature integration test. The existing manual release workflow builds and checks the bundle before publication; consumer installation checks the bundled checksums and native scanner version. The scanner and its upstream license are included in the Feature; no download or Go SDK is required during consumer installation.

```bash
make validate
make test
```

Feature 2.0.0 introduced the breaking Dispatcher policy contract (dedicated Claude configuration and explicit scanner, scoped auth purposes, no `max_turns`). The 2.1.0 source retains that contract while bundling the scanner and permitting omission of Claude configuration for validated command-only catalogs. See the [policy contract](dispatcher-pilot.md) and check the installed Feature before using 2.1.0 capabilities. Existing `agent-dev:1` references remain on the published 1.x series; adopting 2.x requires an explicit consumer Feature reference change after publication.

For release-bearing changes, merge only after `feature-ci` and `security` succeed. Set the next Feature version using the integrated-release policy above, and verify CI on the exact release source on `main` before manually running `.github/workflows/release-feature.yml`. The existing unpublished-version check must still pass; do not dispatch a source that retains an already published version.

The release workflow uses pinned ORAS 1.3.0 and a successful complete tag listing from the existing GHCR package to establish that the exact version is unpublished. Missing/empty/malformed or failed listings stop release. Publishing uses the workflow-specific `GITHUB_TOKEN`. After publishing, it resolves the exact tag, checks manifest and Feature layer digests, reads back the packaged Feature metadata, the Dispatcher and Gitleaks binaries for both architectures, the scanner license/version and SHA256SUMS, and compares them to the built files. The job summary records the verified source commit, exact Feature version, OCI digests and the bundled file checksums only after all checks pass. Readback failure does not undo publication; investigate the published version and never blindly rerun it. This is release evidence, not a signed attestation.

This repository's own Dev Container uses the published `agent-dev:2` and does not point `.devcontainer-lock.json` at an unpublished version.

### Dispatcher developer workflow

The Toolkit repository's own Dev Container provisions the exact Go SDK from the module's `go.mod` using `.devcontainer/setup-go.sh` during updateContentCommand. The official Go archive is checked against its published SHA-256 and installed under the remote user's home; repeat builds reuse an installed version. No sudo, extra container capability, global host install, or consumer Go SDK. The standard Go VS Code extension is enabled only in the Toolkit workspace. The script uses the official release metadata rather than a second hardcoded version; CI selects Go from the same module. The developer PATH is configured by the Toolkit Dev Container, not the Feature.

```bash
go version
make dispatcher-fmt    # format Go source
make dispatcher-check  # exact SDK, unit tests, go vet
make dispatcher-build  # architecture binaries, scanner and checksums
make validate          # all repository validation
make test              # build and real Feature integration test
```

Run these in the Toolkit Dev Container. For the real-scanner controls, install the pinned scanner into a private directory with `bash scripts/install-gitleaks.sh /absolute/private/bin`; from `src/agent-dev/dispatcher-go` run `AGENT_DISPATCHER_GITLEAKS=/absolute/private/bin/gitleaks go test -run '^TestRealGitleaks' -v ./cmd/agent-dispatcher`. Without the scanner these controls are skipped, not passed. Security CI runs them with the pinned executable. To update Go, change the exact patch version in go.mod, rerun the bootstrap (or rebuild the Dev Container), run validation, review release notes/security and open a PR. Old user-local SDK versions are not removed automatically. Generated binaries are ignored by Git and recreated by the existing release workflow; consumers receive the pinned Feature artifact, not a source build. The repository's own agent-dev lock remains on a published version until the Owner updates it after release.

## References

[^1]: [Dev Container Specification, Features](https://github.com/devcontainers/spec/blob/main/docs/specs/devcontainer-features.md)
[^2]: [Dev Containers, Authoring a Dev Container Feature](https://containers.dev/guide/author-a-feature)
[^3]: [Dev Containers Features, Node.js](https://github.com/devcontainers/features/tree/main/src/node)
[^4]: [Dev Containers Features, GitHub CLI](https://github.com/devcontainers/features/tree/main/src/github-cli)
[^5]: [Visual Studio Code, Supporting Remote Development](https://code.visualstudio.com/api/advanced-topics/remote-extensions)
[^6]: [Dev Container Specification, Lockfiles](https://github.com/devcontainers/spec/blob/main/docs/specs/devcontainer-lockfile.md)

`make dispatcher-race` runs the complete Go suite under the race detector and repeats selected concurrency and recovery tests three times in the existing Feature CI. It requires CGO and a C compiler only for validation; release binaries remain static and do not include race instrumentation. This is not a substitute for actual authenticated consumer tests or the final security audit.
