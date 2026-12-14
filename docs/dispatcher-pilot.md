# Dispatcher

[日本語](dispatcher-pilot.ja.md)

## Purpose and scope

Follow the [governing development purpose](development-purpose.md). The Dispatcher is an optional, low-resource, container-local task transport and execution mechanism, not the project coordinator or exclusive Owner interface. Consumer commands, dependencies, acceptance criteria and data permissions belong to the consumer repository or private local policy; no consumer-specific dependency or new server, database service or Docker socket is required. See [acceptance](dispatcher-acceptance.md) for end-to-end evidence and [lifecycle](dispatcher-lifecycle.md) for session operation.

## Current contract

The Go Dispatcher demonstrated bounded read-only and validation round trips in earlier pilots; Feature 2.0.0 includes the released worker, scoped transport and outbound scanning contract. It supports one configured repository/issue and exact workspace HEAD. Bounded worktree sessions can use a fixed local commit catalog or an explicitly approved branch scope. Named execution profiles are available in bounded worktree sessions; Claude development and same-PR publication have live pilot evidence; new Codex development and collaboration settings require fresh live validation. Do not reuse or reset journals from the retired prototype.

The executable is a single Linux process using the existing Git, Claude and GitHub App wrapper. See [Feature contract](dev-container-feature.md) for installation, build and release; [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md) for credential scope and trust boundaries. Same-UID execution and CLI permissions are not an OS sandbox. Detached descendants are not guaranteed stopped. With Codex 0.177.4, the Toolkit DevContainer workspace-write sandbox passed a basic probe: workspace writes succeeded, writes outside the workspace and under `.git` were denied, and network access was denied. This is evidence for that version and environment only, not a guarantee for other environments or effective Codex configurations.

### Authorization and failure semantics

A private state directory on a trusted local filesystem outside the workspace holds an immutable policy, journal, lock and optional STOP latch. Exclusive flock and atomic, fsynced transitions reserve work before execution. Publication intent is persisted before POST and reconciled by exact result and bot identity. Ambiguous execution or publication blocks subsequent work; no automatic retry or reset.

Only unedited structured comments from the configured author, after the local comment ID lower bound and within policy/task expiry, are eligible. Repository, profile, exact HEAD and task identity are checked. Higher priority (0–100) wins, then FIFO. Stale, expired and invalid tasks are durably rejected before reservation; resubmission requires a fresh UUID and comment. Conflicting or replayed identities halt rather than bypass the journal. The GitHub actor alone is not Owner approval.

The canonical task is human-readable Markdown. Begin with exactly one HTML comment: `<!-- agent-dispatch-task/v3`, a single-line flat JSON object, `-->`, then a blank line and the visible instruction. Metadata contains `version` (3), `task_id`, `repo`, `profile`, `base_sha`, `timeout_seconds`, `priority`, `expires_at` (plus `branch` only for branch scope). The visible body is the sole agent prompt. Hidden prompts, extra delimiters and legacy wire formats are not accepted. Hash the entire comment, including the Markdown; author, local authorization, expiry and exact SHA checks remain. Ordinary comments do not trigger execution. Start fresh journal v3 sessions; preserve retired sessions as evidence, never resume them.

```markdown
<!-- agent-dispatch-task/v3
{"version":3,"task_id":"6b90c027-ea3c-4b82-96d7-121220260010","repo":"OWNER/REPO","profile":"goal-readonly","base_sha":"0000000000000000000000000000000000000000","timeout_seconds":60,"priority":50,"expires_at":"2000-01-01T00:00:00Z"}
-->

## 🔍 Review the current implementation

**Goal:** Verify the implementation against its documented contract.

**Scope:** Read the implementation and tests; no edits.

**Acceptance:** Report findings, exact evidence, and remaining gaps.
```

(The example is deliberately expired; substitute actual values.)

### Profiles

| Profile | Behavior | Local bounds |
|---|---|---|
| `goal-readonly` (default) | Claude Goal, Read tool | 120 seconds |
| `goal-validation` | Normal bounded print, Read/Glob/Grep and Bash with locally authored literal allow rules | `max_seconds` 1–14400, `validation_commands` 1–32 |

Both check exact origin/HEAD and tracked/index changes/untracked paths, not ignored scratch or contents of pre-existing untracked files. Validation has no Edit/Write tools; execute approved validation commands separately, without shell wrappers or redirects. If Bash is exposed, Claude Code also auto-approves its built-in read-only commands even in `dontAsk` mode; `--allowedTools` is not an exclusive shell-command allowlist. Prefer Read/Glob/Grep and restrict native read-only inspection to the task worktree as agent guidance, not OS enforcement. See [Claude Code read-only commands](https://code.claude.com/docs/en/permissions#read-only-commands). Trusted settings and code invoked by validation commands remain part of the boundary. For a fixed command without agent-selected shell calls, use the `command` profile. Effective CLI user/project/managed settings and hooks still need review. Read-only cannot specify validation commands; explicit local time bounds are supported; turns are recorded as evidence, not capped by Dispatcher. A permission denial is recorded as `UNCERTAIN` / `PERMISSION_DENIED`, not proof of no prior side effects. No result publication or automatic retry.

## Operator workflow

The following workflow uses the released Feature 2.0.0 operator commands; use `agent-dispatcher --version` to check the installed executable. The installed policy example is version-matched and intentionally contains expired placeholders.

```sh
agent-dispatcher policy-example goal-validation > policy.json
# Edit placeholders: repo, issue, actor IDs, comment lower bound,
# canonical workspace, executable, expiry, and locally allowed commands.
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```

`check-policy` checks static policy and runs a bounded scanner preflight on synthetic data without creating state or auditing credentials or effective CLI settings. `start` repeats the scanner preflight before task admission. `init` performs static validation only. Use `policy-example command` for an exact-head fixed-command session with no agent login or private agent home; edit the intentionally expired placeholders. `start` runs through the existing App wrapper in the configured workspace and does not fetch or create a worktree. By default it runs in the foreground. `start --detach` is an explicit detached start for a bounded worktree session; it performs a readiness handshake and records detached lifecycle metadata for `status`/`inspect`. `stop` sets the local permanent STOP latch; remote cancellation is not implemented, and detached descendants are not guaranteed stopped. Required policy fields: `version` (2), `repo`, `issue`, `author_id`, `publisher_id`, `after_comment_id`, `workspace` (absolute canonical root), `claude` (absolute executable), `expires_at` (RFC3339), `publish_text` (boolean), `claude_config_dir` (canonical private 0700 directory outside the workspace); optional profile and bounds above. `secret_scanner` is optional and defaults to the bundled absolute executable (see [Worker isolation and outbound secret scan](#worker-isolation-and-outbound-secret-scan)). A validated, nonempty bounded catalog containing only `command` profiles may omit both `claude` and `claude_config_dir`; if either is supplied, both must satisfy the usual checks. Mixed catalogs and legacy policies retain both requirements. The dedicated App identity, scanner, worktree and journal gates are unchanged.

Optional `max_tasks` (1–1000, zero/omitted retains previous behavior) limits durable reservations across restarts. Polling exits when the cap is published; unresolved work still blocks or reconciles. The wait flag limits polling, not the execution of a task started near its end; policy expiry applies independently. Without wait, run handles at most one task or pending publication.

Use `status --state ABS` for journal metadata and `inspect --state ABS` for lock, expiry, cap and counts; neither prints task/result text. Lock unavailable does not prove a PID is running. `stop --state ABS` sets the permanent STOP latch; expiry/stop/signal cancels the process group. Preserve state and evidence; never reset it to recover from ambiguous work.

### Bounded worktree sessions

Set optional `approved_heads` to 1–32 distinct exact local commit SHAs and `max_tasks` to 1–32. The existing workspace becomes the repository anchor; only catalog commits are eligible, rather than its current HEAD. Each reserved task gets a new detached worktree under its private state directory. Preparation shares the task deadline; the worker receives that workspace. Git checkout hooks and lazy fetch are disabled, but trusted checkout filters/config and same-UID access still apply. No remote fetch, force, reset, reuse or automatic cleanup. Missing commits, existing target paths or ambiguous preparation halt with the reservation and artifacts retained. The local catalog is immutable and uses the existing single profile/command policy; future SHAs require a new approved session in this mode.

Alternatively set `approved_branches` (1–32 exact branch names or slash-terminated namespace prefixes, mutually exclusive with `approved_heads`) and a finite `max_tasks` of 1–32. Tasks in this mode add exactly one string field, `branch`, to the Markdown envelope. The requested branch must be in local scope and its GitHub ref must match the requested exact SHA. After durable reservation the Dispatcher fetches only that branch from the fixed repository using the existing App Git wrapper (Contents: read required), into a new retained task ref, and verifies its SHA before checkout. No tags, pruning, configured refspec mapping, FETCH_HEAD write, URL rewrite or redirects; a moving branch or failed acquisition stops with evidence retained. Trusted local Git config/filters remain required. No arbitrary refspec/remote URL or credential expansion; no worker Git access granted by this mode. This is still not the complete target architecture.

### Task comment reactions

For a formally admitted task, the Dispatcher App adds `eyes` (durable reservation), `rocket` (launch is about to be attempted), and `hooray` (verified result published, not acceptance). A nonzero command result or an admitted task that stops with an unresolved failure receives `confused` instead of a success reaction when the session is still authorized. Reactions accumulate as advisory history, may be missing, and never authorize or replay work. Ordinary or unadmitted comments receive none. Each reaction is a best-effort POST with a five-second bound, no retry, no new journal fields, no permission expansion, and no writes during explicit GET-only reconciliation or after STOP/session expiry. Failures are logged without raw response; the journal, live status and result remain authoritative. Reaction latency still counts against absolute deadlines. Use a visible task heading for development goals; keep the exact fixed command prompt unchanged.

### Local execution catalog

In a bounded worktree session, optional `profiles` maps 1–32 local names to an explicit `mode` (`goal-readonly`, `goal-validation`, `goal-development`, or `command`), with mode-specific fields and bounds. Do not combine the catalog with top-level `profile`, `max_seconds`, `validation_commands`, `model` or `effort`. The existing task `profile` field selects an exact name; `inspect` lists names, not command arguments. `command` requires `max_seconds` and a locally trusted absolute executable plus fixed `argv` (including executable); the visible body must be the fixed validation form below. No remote argument substitution or shell interpretation by the Dispatcher. The local operator must trust the executable and checked-out code it invokes. A normal exit, including nonzero, is `COMMAND_EXITED` with explicit `exit_code` (not a success verdict); timeouts, signals, output overflow and worktree drift remain uncertain. The bounded result records argv and stdout digests, byte count and last 1024 stdout bytes; stderr is not captured. Full stdout is not retained. `publish_text` remains explicit and must only be enabled for commands producing safe technical output. Optional `source_path` binds PYTHONPATH to a canonical directory in the actual task worktree, without inheriting or modifying ambient PYTHONPATH. Dependency installation is not automatic: authorize the exact project-local command (for example a locked environment invocation). Fixed commands receive neither ambient `CLAUDE_CONFIG_DIR` nor `CODEX_HOME`. This removes a configuration dependency, not the trust in locally approved commands or same-UID filesystem access. No arbitrary environment map or additional credential access is introduced.

```markdown
## ▶️ Run validation

**Profile:** `PROFILE`

**Input:** `EXACT_SHA`

Execute the locally authorized fixed command. No remote arguments.
```

For `collaboration_language: "ja"`, use this exact request:

```markdown
## ▶️ 検証を実行

**プロファイル:** `PROFILE`

**入力:** `EXACT_SHA`

ローカルで許可された固定コマンドを実行する。リモート引数は指定しない。
```


### Observed bounded sessions

Set `live_status: true` only for a bounded worktree session (the catalog example enables it). The private journal binds a random session ID and the one mutable bot-authored `agent-dispatch-status/v2` comment. Creation is reserved before POST; lost responses are reconciled by GET, never a second POST. The status comment is separate from immutable task/results and renders a phase icon, progress table, links and next action with hidden metadata. It contains phase, session/policy identity, heartbeat, last successful queue poll, candidate count at that poll (not validated queue size), active task/SHA where available, counts and last published result comment; no prompt, command or report content. Transitions update the same comment; heartbeat every five minutes while running, including long tasks. The last successful poll may be old while a task runs. Treat a heartbeat older than ten minutes as stale/unknown, never proof of liveness or success. STOP/expiry may send one final metadata-only status update; no new task authority. Status failure halts further admission; an interrupted reservation remains uncertain, a completed result already saved locally remains recoverable under the existing journal rules. A crash may leave stale status. Before editing, verify the bound comment; conflicting/missing or ambiguous creation stops rather than recreating it. No remote cancellation or automatic detached startup yet.

Idle polls still reconcile full comment snapshots, including immutable published task and result evidence, but run Git workspace inspection only when unseen candidate task comments exist. Adaptive idle delay 30–35s, 60–65s, then 120s; reset after work. Only a pre-reservation read failure is retried, with bounded delay and halt on the third consecutive failure. No retry of uncertain execution or result POST. Actual API token churn and idle/active resource usage must be measured in the consumer before continuous adoption.

Status writers are serialized with a cancellation-aware gate; metadata access never waits for network I/O. A task deadline applies while waiting for the status writer as well as during status requests.

### Worker isolation and outbound secret scan

**Claude worker (S05).** Each Claude launch uses only native CLI mechanisms; there is no configuration merge engine and no blanket `--bare` (it would also drop the trusted repository's instructions and skills):

| Control | Mechanism | Kind |
|---|---|---|
| Dedicated configuration and credentials | `CLAUDE_CONFIG_DIR` is set to local `claude_config_dir`, replacing the ambient value; operator logs in once there, nothing is copied | Enforced by launch; contents are operator trust |
| Settings sources | `--setting-sources user,project` (no `local`); CLAUDE.md and skills of the trusted checkout stay available | Enforced by launch |
| Hooks and project MCP | `--settings` inline `disableAllHooks: true`, `enableAllProjectMcpServers: false` (subject to managed settings) | Enforced by launch |
| MCP connectors | `--mcp-config '{"mcpServers":{}}'` with `--strict-mcp-config`; inline `disableClaudeAiConnectors: true` | Enforced by launch |
| Tools | `--tools` allowlist, `--allowedTools`, `--permission-mode dontAsk` | Enforced by CLI |
| Effective result | The CLI `system`/`init` event must report `mcp_servers: []`, a plugin array containing only CLI-reported builtin entries, and only the requested tools, exactly once; otherwise execution is uncertain with reason `CLAUDE_CONFIG_UNEXPECTED` | Observed per run, version-specific |

Do not install external plugins into the dedicated home. The init check requires each reported plugin to have a nonempty unique name, `path: "builtin"`, and `source` equal to `name + "@builtin"`. This uses the observed Claude Code 2.1.346 representation, not a fixed list of builtin names. The check runs after the CLI returns and prevents publication on unexpected evidence; it does not prevent plugin execution or prove that external plugins cannot spoof the reported markers. CLI plugin precedence is not independently proven here. Managed (policy-tier) settings, anything installed into `claude_config_dir`, and trusted project instructions remain operator trust. A CLI version that reports additional built-in tools or omits `tools`/`mcp_servers`/`plugins` fails closed until the contract is deliberately updated. Codex is unchanged: dedicated `CODEX_HOME`, `--sandbox workspace-write`, `approval_policy="never"`, no network; its own MCP/hook/plugin configuration inside `CODEX_HOME` is operator trust. Observed against Claude Code 2.1.346: the flags and setting keys above exist in the binary. A prior real print probe reported four builtins with both markers and zero MCP servers, but did not use the new settings flags. A real worker using the strict MCP/settings flags completed and published an approved candidate in PR #72. Its retained records did not include raw init or terminal events; a successful adapter gate is not an independent transcript. The explicit cloud-connector setting was added after that run; live confirmation of the final flags is still required.

**Outbound secret scan (S06).** Detection is delegated to Gitleaks with its embedded default rules; the Dispatcher contains no detection patterns. The pinned version is the constant `gitleaksVersion`; the Feature bundles the fixed upstream Linux release binary at `/usr/local/lib/agent-dev/gitleaks` (architecture-specific archive SHA-256 verified at build, bundle checksum and version verified at install). Omit `secret_scanner` to use that fixed path; no consumer-side setup is needed. An explicitly provisioned absolute trusted scanner of the same version remains supported, without fallback to PATH or to the bundle if the override fails. Source-development and security CI can use `bash scripts/install-gitleaks.sh /absolute/private/bin`, which verifies the same upstream archive. The scanner runs `gitleaks dir` on a private temporary directory with neutral file names, an empty working directory, a minimal environment (no `GITLEAKS_*`), no `--config`, `--exit-code 2` (findings) distinct from Gitleaks errors (exit 1), `--redact` and `--ignore-gitleaks-allow`. Repository `.gitleaks.toml`, baselines, ignore files, path allowlists and inline `gitleaks:allow` therefore cannot suppress findings. Before each scan its version must equal the pinned one and it must flag a freshly generated runtime canary, so a missing, mismatched, rule-less or blind scanner fails closed.

Inspected, immediately before the first corresponding remote mutation: (1) the exact result/comment body that will be POSTed (re-inspected in `publish` before the POST, including recovery), and (2) when the task also pushes a candidate, the commit object, changed path list and every new or changed blob of that single-commit delta (`base..candidate`, bound to the pushed SHA). Both are scanned before the first push, because the push precedes the result POST. Not inspected: history, deleted content, the local DB/CAS/PDF store, credential paths, fixed-vocabulary status comments and reactions.

Optional real-scanner tests (`TestRealGitleaksCanary`, `TestRealGitleaksCoupledPublication`) are skipped unless `AGENT_DISPATCHER_GITLEAKS` names the pinned executable, e.g. `AGENT_DISPATCHER_GITLEAKS=/absolute/private/bin/gitleaks go test -run 'TestRealGitleaks' -v ./cmd/agent-dispatcher` from `src/agent-dev/dispatcher-go`. A skip is a residual gap, not a pass. The coupled test drives `runCycle`/`execute` with the real scanner against a local fake PR remote and generated canaries (never logged or committed): a clean candidate and report must push once and POST once; a canary only in the candidate blob, or only in the report, must prevent both, keep the candidate ref, record the fixed `SECRET_SCAN_FINDING` and leave the canary out of the journal. It never contacts GitHub and does not cover rule coverage beyond the generated canary.

Limits: each input is at most 2 MiB (16 MiB and 131 inputs in total); content that is not valid UTF-8 text, contains NUL, exceeds a limit, or is a symlink/submodule/non-regular entry is uninspectable and blocks (no binary or oversize bypass; such candidates need Owner review). Scanner failure, timeout, output overflow or incomplete execution blocks. A block is durable (`UNCERTAIN`, `SECRET_SCAN_BLOCKED`, stage `SECRET_SCAN`, reason `SECRET_SCAN_FINDING|UNAVAILABLE|UNINSPECTABLE`), no comment and no push occur, the report body is not stored in the journal, the local candidate ref is preserved, and the task is never replayed. Scanner output, matches and file names are neither captured nor printed. There is no auto-redaction, allowlist or bypass. The scan reduces accidental exposure; it does not prove absence of secrets.

### Execution evidence and acceptance

Results use one hidden `agent-dispatch-result/v3` metadata object plus visible Markdown: execution outcome, profile, input SHA, exit/turn count, candidate/PR, original task link and next action. Execution is not acceptance. Default disclosure is digest and execution evidence only; explicit `publish_text` enables technical Markdown reports. The raw local report digest (`result_sha256`) differs from the visible body digest (`display_sha256`). Raw HTML, mentions and image syntax are neutralized; oversized visible text is truncated. Never publish secrets/protected data; the bounded outbound scan below reduces accidental exposure but is not proof of absence. No report text is duplicated in metadata. Preserve immutable full-comment binding and exact readback. See [Acceptance and rework](dispatcher-acceptance.md).

### Collaboration language and implementation agent

Set local `collaboration_language` to `ja` or `en` (omitted defaults to English). Other values are rejected. Visible status, result and fixed command templates follow this setting; agent prompts request the same collaboration/report language, preserving identifiers, source, logs and original evidence. Model compliance is not guaranteed. Ordinary discussion, progress, reports and GitHub `@codex review` requests do not invoke a local worker. Only an authorized exact leading task envelope is eligible.

Named development profiles select `agent: "claude"` (default) or `agent: "codex"`. Optional literal local `model` and `effort` settings are not remote arguments; the installed CLI determines supported pairs. Omission uses CLI defaults. Results identify requested settings, not independently verified actual model selection. Fixed command profiles cannot specify these settings. Partial policy example:

```json
{
  "collaboration_language": "ja",
  "profiles": {
    "develop-claude": {
      "mode": "goal-development", "agent": "claude",
      "model": "sonnet", "effort": "medium",
      "max_seconds": 900, "write_paths": ["src/"]
    },
    "develop-codex": {
      "mode": "goal-development", "agent": "codex",
      "model": "YOUR_APPROVED_CODEX_MODEL", "effort": "high",
      "max_seconds": 900, "write_paths": ["src/"],
      "codex_executable": "/absolute/codex",
      "codex_home": "/private/codex-home"
    }
  }
}
```

Codex development requires bounded time, explicit write paths, a trusted absolute executable and canonical private (0700) CODEX_HOME outside the anchor. No validation_commands, argv or source_path. Provision and audit authentication, settings, rules, plugins, hooks and MCP separately; no credentials are copied. The adapter invokes `codex exec --json --sandbox workspace-write --ephemeral -c 'approval_policy="never"' -c sandbox_workspace_write.network_access=false` with optional literal model/effort flags and task prompt on stdin. No sandbox bypass or fallback. Unknown/external tool events and permission denial fail closed; completion requires successful workspace operation evidence and a complete terminal stream. Candidate capture independently verifies actual delta and scope. A successful operation alone is not a successful edit or quality acceptance. Local Codex implements; independent review uses GitHub Codex on the exact published PR head. Toolkit explicitly opts out of outer Docker seccomp in its own DevContainer to permit bubblewrap, not in the distributed Feature. See [Security](../SECURITY.md#authoring-boundary) for the trade-off. Real sandbox operation with this configuration still requires verification; retain the internal sandbox and fail closed if it cannot start.

### Local development profile (opt-in)

A bounded named catalog can explicitly select `mode: "goal-development"`. Claude allows `max_seconds` (1–14400), `write_paths` (1–64 exact relative file paths or slash-terminated directory prefixes), and optional locally authored literal `validation_commands` (0–32); `agent` may be omitted or set to `claude`, with optional `model` and `effort`. Codex allows `max_seconds` (1–14400), `write_paths` (1–64), optional `model` and `effort`, and requires `agent: "codex"`, `codex_executable` and private `codex_home`; it does not allow `validation_commands`, `argv` or `source_path`. Top-level `model` and `effort`, like the other legacy profile fields, cannot be combined with a named catalog. Claude uses the existing print/permission contract plus Edit/Write; Codex uses the separate bounds above. Scope is a post-execution export check, not a preventive filesystem sandbox; the operator must audit effective configuration and trusted commands, Git filters and code. No legacy top-level development mode. Never use protected data or production authority. The worker must leave the task worktree detached at the admitted SHA, with its actual index unchanged, and must not commit, push or change refs.

After successful CLI completion the Dispatcher checks observed tracked/untracked changes against local scope (ignored untracked files are not exported), restricts capture to regular files (128 files, 2 MiB per file, 16 MiB aggregate, bounded diff), stages only those paths using a separate temporary index, verifies the actual staged delta, writes a candidate commit with the exact input as its sole parent, and retains it at `refs/agent-dispatcher/candidates/<task_id>` by create-only update-ref and readback. Fixed local candidate identity is not the Owner or GitHub App identity. The original HEAD/index and anchor workspace are not deliberately changed by capture. Local objects/worktree/ref are retained, including on uncertainty; do not reset or replay. Trusted Git configuration and same-UID execution mean this is not proof no other side effects occurred. See [git commit-tree](https://git-scm.com/docs/git-commit-tree) and [git read-tree](https://git-scm.com/docs/git-read-tree).

`DEVELOPMENT_READY` includes candidate SHA/tree/ref/diff digest/file count in the result, not raw source or a remote output SHA. `DEVELOPMENT_NO_CHANGE` has no candidate. Neither means acceptance. A failed capture is uncertain and blocks subsequent work. Default capture is local-only, with no PR creation, patch transmission or new GitHub permissions. Only explicitly authorized `pr_publication` below permits bounded push of the exact candidate; otherwise use explicit Owner-controlled local review/transfer. Actual agent/edit permission, candidate integrity and resource usage require consumer validation before release.

Candidate capture rejects nonordinary index flags and intent-to-add, checks actual staged blob types and sizes after clean filters, and rejects existing symbolic candidate refs with non-dereferencing retention. The candidate namespace must not have concurrent external ref writers; this is not isolation from malicious same-UID processes.

### Continue an existing PR (opt-in)

One issue/work item normally has one PR and one remote working branch; multiple task UUIDs and local worktrees/candidate refs are internal evidence, not remote branches. The coordinator creates or reuses the branch and PR once. Local `pr_publication` explicitly binds `pr`, `branch`, `base`, and an allowlist of named development `profiles` in an approved branch session. Example: `{ "pr": 101, "branch": "feat/work", "base": "main", "profiles": ["develop-claude", "develop-codex"] }`. Other development tasks are rejected in this session; validation tasks retain their ordinary approved input scope. No default publication, no remote branch or PR creation by Dispatcher. The Owner approves the bounded session once, not each advance.

Before work and before mutation, verify the existing open same-repository PR, exact head/base refs, default-branch exclusion and server-side head SHA. The candidate raw commit must have the old SHA as its sole parent. Persist `ADVANCING` intent with old/new SHA before a single authenticated push of the exact candidate SHA to the bound branch. Git's explicit `--force-with-lease=<ref>:<old>` supplies the old-SHA precondition; the independently verified sole-parent relation restricts the operation to fast-forward, not history rewriting. Refuse configured push options and URL rewrites other than the two exact SSH-only mappings injected by the existing App wrapper (neither matches the fixed HTTPS publication URL); disable hooks, tags, recursive submodules, redirects. On success or lost response, read back the exact PR/ref; confirm only the intended new SHA, then publish result with `pr_advance`. Unknown/conflicting/old outcome blocks; recovery performs GET only, never another push. No fallback branch, no automatic merge. PR state and ref CAS are not a single atomic transaction; repository rulesets and exclusive trusted coordination are still required, including no concurrent close/retarget/merge. App Contents write, Issues write, Pull requests write and Metadata read, trusted Git configuration and actual authenticated end-to-end proof are required before opt-in. No permission changes are made by installation. The existing PR is reviewed at each exact new head; independent changes require a separate explicit work item. See [Git push](https://git-scm.com/docs/git-push).

### New work without an existing PR (opt-in)

The coordinator creates exactly one ordinary working branch at the intended input SHA, then the Owner authorizes the same bounded session once with `pr_publication.pr: 0` and `bootstrap_head` equal to that exact starting SHA (plus branch, base and profiles as above). No PR, dummy commit or task-specific branch is needed at setup. Before the first substantive candidate advance, verify the branch still has the starting SHA and has no open PR. Use the same durable expected-old push path; the bootstrap result has `pr_advance.pr: 0`. The coordinator verifies the published SHA and creates the one actual PR against the approved base. Subsequent development waits before reservation if no PR exists; at the first published SHA, discover exactly one open same-repository PR for the branch, verify its exact head/base and durably bind its number (`bound_pr`) in the private journal. The immutable policy is unchanged. All further advances use that one PR number; no rediscovery or replacement PR on closure, drift or ambiguity. A no-change task does not consume the one initial advance, but does consume the normal task cap. Unknown push still blocks and is never retried. This is not automatic PR creation by Dispatcher. The coordinator handles initial branch and PR operations through its existing GitHub access; repository write/read permissions and live validation remain explicit prerequisites.

### Preparation budget and failure diagnostics

By default the existing task timeout still includes preparation and execution. A bounded worktree policy may explicitly set `preparation_seconds` (1–300; omitted/0 preserves the old behavior). That separate budget covers PREPARING/RUNNING status updates, branch acquisition and checkout; only after successful preparation does the original execution timeout start. Both remain capped by absolute task and session expiry and STOP; publication and acceptance rules are unchanged. On an uncertain execution, the private journal retains a fixed stage/reason and elapsed milliseconds (no stderr, raw config, or arbitrary error text). This is observed failure attribution, not proof of the root cause. Terminal metadata has a separate 90-second deadline (45-second per-attempt API bound); after a transport-only status failure, one terminal-only update may recheck and update the same bound comment, never clear the sticky admission failure. An observed identity conflict is not overwritten. Remote unavailability can still leave stale status; local evidence remains authoritative. Never reset or replay an uncertain session.

### Transport reliability and reconciliation

API calls have a 45-second per-attempt bound. Only GET may retry once after a timeout, CLI nonzero exit, or uncertain process; malformed responses and identity conflicts fail closed. No POST, PATCH or push is blindly repeated. The result publication phase has an independent 240-second bound, still limited by session expiry and STOP; after a single durable POST intent, up to three GET readbacks may establish exact result identity. No observed result is not proof of non-delivery. Exact pending task and previous published history are checked. A lost status PATCH response can be accepted only by exact GET readback; final telemetry has a separate 90-second bound. Detached lifecycle includes bounded aggregate wrapper call counts/elapsed time/last safe failure and final status confirmation; journal includes fixed publication failure stages. Counts are wrapper invocations, not measured token mint/revoke or HTTP request counts. CLI_EXIT does not establish an HTTP status or auth cause. Crash may leave stale lifecycle/metrics; no raw stderr is retained. Explicit owner recovery under the existing App wrapper (`agent-github-auth dispatcher -- /absolute/candidate reconcile --state /absolute/private-state`) uses GET only for an existing PUBLISHING intent, never admits a task or repeats a write, and updates the journal only when exact evidence is found while policy remains active. Detached HALTED state remains historical. For longer Claude read-only tasks, max_seconds (1–14400) may be locally set; omission preserves 120 seconds, with no new tools or validation commands. All agent tasks are bounded by time, session expiry, output and authorization, not a Dispatcher turn budget.

### Publication permission preflight

Authenticated startup requires the matching scoped auth helper and a successful Issues write / Pull requests write / Metadata read probe even without PR publication. Opt-in PR publication startup and final push preflight instead require a scoped probe with Contents write, Pull requests write, Metadata read and Issues write. The installed `agent-github-auth permissions dispatcher publication-check` (or `api-comment`) verifies the exact requested permission set, revokes the token before output and returns only the selected projection. No broader fallback; a rejected mint can only establish that the probe failed, not which permission was missing. See [Security](../SECURITY.md) for the fixed transport scopes. The candidate binary and all installed helper files must come from the same candidate/release. `check-policy` remains offline and checks static policy plus a bounded synthetic scanner preflight. Public-repository GET/fetch success is not permission proof. A rejected or uncertain push retains a fixed diagnostic class (preflight, config, CLI exit or process uncertainty); no stderr, token or asserted HTTP cause, no automatic replay. Exact new-SHA readback still establishes success; old-SHA readback alone does not prove the push never happened.
