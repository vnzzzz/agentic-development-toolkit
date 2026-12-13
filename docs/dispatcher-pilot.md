# Dispatcher

[日本語](dispatcher-pilot.ja.md)

## Target architecture

**The Dispatcher is an optional development workflow for any compatible consumer repository.** When selected, the Owner can use ChatGPT as the routine interface. Manual local development, direct CLI use and CI remain supported; installing the Feature does not activate delegation. After an explicit, bounded session approval, ChatGPT coordinates implementation, validation, review and subsequent tasks without the Owner relaying prompts, starting a worker for every task, or copying ordinary technical reports.

```mermaid
flowchart TD
    O["Owner: goals, priorities, approval, intervention"] <--> C["ChatGPT: planning, implementation, delegation, review"]
    C <--> G["GitHub: issues, PRs, CI, review, task/result transport"]
    subgraph D["Trusted consumer Dev Container"]
        S["Dispatcher: session, task and workspace lifecycle"]
        A["Claude Code: implementation and validation"]
        B["Codex CLI: implementation and independent validation"]
        S <--> A
        S <--> B
    end
    G <--> S
```

This diagram describes the target, not the current implementation. GitHub is the durable coordination and evidence channel. The Dispatcher runs locally; it does not replace ChatGPT or decide project goals. Workers execute within the Owner-approved scope. Consumer-specific commands, dependencies, branch/issue choices, acceptance criteria and data permissions belong to the consumer repository or its private local policy. Toolkit must not depend on a particular consumer, language, application, or production environment. A first consumer is an integration test, not a product-specific contract. Generic tests must exercise the contract independently of that consumer.

A reusable session should admit multiple authorized tasks, prepare isolated worktrees at exact approved commits, select locally authorized worker capabilities, return ordinary technical reports and preserve state across task transitions. The acceptance test is an end-to-end development sequence (implementation, real-data validation, review and follow-up) without manual prompt or result relay, per-task worker setup or manual workspace switching. The Owner retains pause/cancel, scope changes, merge, destructive operations, production, credential/admin and protected-data approvals. Session expiry, task limits, explicit stop and ambiguous execution must prevent unapproved continuation. The initial session authorization remains explicit. The target is one low-resource container-local daemon with opt-in lifecycle launch; no new server, DB service or Docker socket. ChatGPT checks evidence on active turns; optional scheduled notification is distinct from acceptance.

## Current contract

The Go v2 implementation in Feature 1.3.0 has demonstrated bounded read-only and validation round trips. It supports one configured repository/issue and exact workspace HEAD. Bounded worktree sessions can use a fixed local commit catalog or an explicitly approved branch scope. Named execution profiles are available in bounded worktree sessions; the opt-in Codex read-only adapter and local development candidate profile below are candidates pending live validation. Do not reuse or reset journals from the retired prototype.

The executable is a single Linux process using the existing Git, Claude and GitHub App wrapper. See [Feature contract](dev-container-feature.md) for installation, build and release; [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md) for credential scope and trust boundaries. Same-UID execution and CLI permissions are not an OS sandbox. Detached descendants are not guaranteed stopped.

### Authorization and failure semantics

A private state directory on a trusted local filesystem outside the workspace holds an immutable policy, journal, lock and optional STOP latch. Exclusive flock and atomic, fsynced transitions reserve work before execution. Publication intent is persisted before POST and reconciled by exact result and bot identity. Ambiguous execution or publication blocks subsequent work; no automatic retry or reset.

Only unedited structured comments from the configured author, after the local comment ID lower bound and within policy/task expiry, are eligible. Repository, profile, exact HEAD and task identity are checked. Higher priority (0–100) wins, then FIFO. Stale, expired and invalid tasks are durably rejected before reservation; resubmission requires a fresh UUID and comment. Conflicting or replayed identities halt rather than bypass the journal. The GitHub actor alone is not Owner approval.

The task marker is `agent-dispatch/v2` followed by a newline and a flat JSON object with exactly `version` (2), `task_id` (UUID), `repo`, `profile`, `base_sha`, `prompt`, `timeout_seconds`, `priority` and `expires_at`. The final result and digest are retained privately; the default remote result contains only the digest and status. Enable `publish_text` explicitly for ordinary technical reports in trusted repositories. Never publish secrets or protected data; this is not a secret scanner.

### Profiles

| Profile | Behavior | Local bounds |
|---|---|---|
| `goal-readonly` (default) | Claude Goal, Read tool | 120 seconds, 6 turns |
| `goal-validation` | Normal bounded print, Read/Glob/Grep and Bash with locally authored literal allow rules | `max_seconds` 1–14400, `max_turns` 1–200, `validation_commands` 1–32 |

Both check exact origin/HEAD and tracked/index changes/untracked paths, not ignored scratch or contents of pre-existing untracked files. Validation has no Edit/Write tools; execute approved commands separately, without shell wrappers or redirects. Effective CLI user/project/managed settings and hooks still need review. Read-only cannot specify validation commands or extend its bounds. A permission denial is recorded as `UNCERTAIN` / `PERMISSION_DENIED`, not proof of no prior side effects. No result publication or automatic retry.

## Operator workflow

The following workflow includes the operator commands introduced after 1.3.0; use `agent-dispatcher --version` to check the installed executable. The installed policy example is version-matched and intentionally contains expired placeholders.

```sh
agent-dispatcher policy-example goal-validation > policy.json
# Edit placeholders: repo, issue, actor IDs, comment lower bound,
# canonical workspace, executable, expiry, and locally allowed commands.
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```

Check is non-mutating; it does not audit credentials or effective CLI settings. Start executes the existing App wrapper in the configured workspace in the foreground; it does not fetch or create a worktree. On 1.3.0, author the policy manually and use `agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m` from the configured workspace instead. Required policy fields: `version` (2), `repo`, `issue`, `author_id`, `publisher_id`, `after_comment_id`, `workspace` (absolute canonical root), `claude` (absolute executable), `expires_at` (RFC3339), `publish_text` (boolean); optional profile and bounds above.

Optional `max_tasks` (1–1000, zero/omitted retains previous behavior) limits durable reservations across restarts. Polling exits when the cap is published; unresolved work still blocks or reconciles. The wait flag limits polling, not the execution of a task started near its end; policy expiry applies independently. Without wait, run handles at most one task or pending publication.

Use `status --state ABS` for journal metadata and `inspect --state ABS` for lock, expiry, cap and counts; neither prints task/result text. Lock unavailable does not prove a PID is running. `stop --state ABS` sets the permanent STOP latch; expiry/stop/signal cancels the process group. Preserve state and evidence; never reset it to recover from ambiguous work.

### Bounded worktree sessions

Set optional `approved_heads` to 1–32 distinct exact local commit SHAs and `max_tasks` to 1–32. The existing workspace becomes the repository anchor; only catalog commits are eligible, rather than its current HEAD. Each reserved task gets a new detached worktree under its private state directory. Preparation shares the task deadline; the worker receives that workspace. Git checkout hooks and lazy fetch are disabled, but trusted checkout filters/config and same-UID access still apply. No remote fetch, force, reset, reuse or automatic cleanup. Missing commits, existing target paths or ambiguous preparation halt with the reservation and artifacts retained. The local catalog is immutable and uses the existing single profile/command policy; future SHAs require a new approved session in this mode.

Alternatively set `approved_branches` (1–32 exact branch names or slash-terminated namespace prefixes, mutually exclusive with `approved_heads`) and a finite `max_tasks` of 1–32. Tasks in this mode add exactly one string field, `branch`, to the existing v2 envelope. The requested branch must be in local scope and its GitHub ref must match the requested exact SHA. After durable reservation the Dispatcher fetches only that branch from the fixed repository using the existing App Git wrapper (Contents: read required), into a new retained task ref, and verifies its SHA before checkout. No tags, pruning, configured refspec mapping, FETCH_HEAD write, URL rewrite or redirects; a moving branch or failed acquisition stops with evidence retained. Trusted local Git config/filters remain required. No arbitrary refspec/remote URL or credential expansion; no worker Git access granted by this mode. This is still not the complete target architecture.

### Local execution catalog

In a bounded worktree session, optional `profiles` maps 1–32 local names to an explicit `mode` (`goal-readonly`, `goal-validation`, or `command`), with the existing per-mode bounds. Do not combine with top-level `profile`, `max_seconds`, `max_turns` or `validation_commands`. The existing task `profile` field selects an exact name; `inspect` lists names, not command arguments. `command` requires `max_seconds` and a locally trusted absolute executable plus fixed `argv` (including executable); the only accepted task prompt is `run`. No remote argument substitution or shell interpretation by the Dispatcher. The local operator must trust the executable and checked-out code it invokes. A normal exit, including nonzero, is `COMMAND_EXITED` with explicit `exit_code` (not a success verdict); timeouts, signals, output overflow and worktree drift remain uncertain. The bounded result records argv and stdout digests, byte count and last 1024 stdout bytes; stderr is not captured. Full stdout is not retained. `publish_text` remains explicit and must only be enabled for commands producing safe technical output. Optional `source_path` binds PYTHONPATH to a canonical directory in the actual task worktree, without inheriting or modifying ambient PYTHONPATH. Dependency installation is not automatic: authorize the exact project-local command (for example a locked environment invocation). No arbitrary environment map, additional credential access, write profile or sandbox is introduced.

### Observed bounded sessions

Set `live_status: true` only for a bounded worktree session (the catalog example enables it). The private journal binds a random session ID and the one mutable bot-authored `agent-dispatch-status/v1` comment. Creation is reserved before POST; lost responses are reconciled by GET, never a second POST. The status comment is separate from immutable task/results. It contains phase, session/policy identity, heartbeat, last successful queue poll, candidate count at that poll (not validated queue size), active task/SHA where available, counts and last published result comment; no prompt, command or report content. Transitions update the same comment; heartbeat every five minutes while running, including long tasks. The last successful poll may be old while a task runs. Treat a heartbeat older than ten minutes as stale/unknown, never proof of liveness or success. STOP/expiry may send one final metadata-only status update; no new task authority. Status failure halts further admission; an interrupted reservation remains uncertain, a completed result already saved locally remains recoverable under the existing journal rules. A crash may leave stale status. Before editing, verify the bound comment; conflicting/missing or ambiguous creation stops rather than recreating it. No remote cancellation or automatic detached startup yet.

Idle polls still reconcile full comment snapshots, including immutable published task and result evidence, but run Git workspace inspection only when unseen candidate task comments exist. Adaptive idle delay 30–35s, 60–65s, then 120s; reset after work. Only a pre-reservation read failure is retried, with bounded delay and halt on the third consecutive failure. No retry of uncertain execution or result POST. Actual API token churn and idle/active resource usage must be measured in the consumer before continuous adoption.

Status writers are serialized with a cancellation-aware gate; metadata access never waits for network I/O. A task deadline applies while waiting for the status writer as well as during status requests.

### Execution evidence and acceptance

New results include `base_sha` (the admitted input commit), `policy_sha256` (the immutable local policy digest), and `branch` when branch-scoped. These extend v2 result metadata without changing the task schema or existing retained results. Older results can still be verified by their original task comment and digest; missing metadata must not be fabricated. A result is evidence of execution, not a quality acceptance decision. See [Acceptance and rework](dispatcher-acceptance.md) for the coordinator contract.

### Optional Codex read-only profile

In a bounded named catalog, `mode: "codex-readonly"` requires `max_seconds` (1–14400), a trusted absolute `codex_executable`, and a canonical private (0700) `codex_home` outside the anchor workspace. No argv, source_path, validation_commands or max_turns. The operator must provision authentication and audit the dedicated home's effective user/project/managed configuration, rules, plugins, hooks and MCP before opt-in; do not reuse an unaudited ordinary interactive home. No credentials are copied or provisioned by Dispatcher. The adapter invokes `codex exec --json --sandbox read-only --ephemeral -c 'approval_policy="never"' -` with the bounded task prompt via stdin, explicit CODEX_HOME, and existing minimal agent environment (without CLAUDE_CONFIG_DIR or ambient GitHub/API tokens). The CLI configuration may still affect effective behavior; this is not an independent sandbox, and read-only command sandboxing is not a proof of no external tool side effects. No bypass flags, auto approval, or write mode. See [official CLI reference](https://developers.openai.com/codex/cli/reference) and [upstream JSONL event types](https://github.com/openai/codex/blob/main/codex-rs/exec/src/exec_events.rs).

Only a complete single-turn JSONL stream with bounded final message, no errors/declined commands/unsupported external or write items, normal zero CLI exit and unchanged exact workspace is accepted as `CODEX_CLI_OK`; this is not a quality acceptance or proof that every command passed. A malformed/unknown event, timeout, signal, drift or ambiguous outcome stops under existing journal rules. Transcript checks are post-execution evidence, not preventative isolation. Unit fixtures and installed CLI help check are not an authenticated model/sandbox test; actual configuration and sandbox enforcement must be validated in a trusted consumer before adoption. No local development/write adapter or automatic commit/push is introduced.

### Local development candidate profile (opt-in)

A bounded named catalog can explicitly select `mode: "goal-development"` with `max_seconds` (1–14400), `max_turns` (1–200), `write_paths` (1–64 exact relative file paths or slash-terminated directory prefixes), and optional locally authored literal `validation_commands` (0–32). It uses the existing Claude print/permission contract plus Edit/Write. Scope is a post-execution export check, not a preventive filesystem sandbox; the operator must audit effective configuration and trusted commands, Git filters and code. No legacy top-level development mode. Never use protected data or production authority. The worker must leave the task worktree detached at the admitted SHA, with its actual index unchanged, and must not commit, push or change refs.

After successful CLI completion the Dispatcher checks observed tracked/untracked changes against local scope (ignored untracked files are not exported), restricts capture to regular files (128 files, 2 MiB per file, 16 MiB aggregate, bounded diff), stages only those paths using a separate temporary index, verifies the actual staged delta, writes a candidate commit with the exact input as its sole parent, and retains it at `refs/agent-dispatcher/candidates/<task_id>` by create-only update-ref and readback. Fixed local candidate identity is not the Owner or GitHub App identity. The original HEAD/index and anchor workspace are not deliberately changed by capture. Local objects/worktree/ref are retained, including on uncertainty; do not reset or replay. Trusted Git configuration and same-UID execution mean this is not proof no other side effects occurred. See [git commit-tree](https://git-scm.com/docs/git-commit-tree) and [git read-tree](https://git-scm.com/docs/git-read-tree).

`DEVELOPMENT_READY` includes candidate SHA/tree/ref/diff digest/file count in the result, not raw source or a remote output SHA. `DEVELOPMENT_NO_CHANGE` has no candidate. Neither means acceptance. A failed capture is uncertain and blocks subsequent work. No automatic push, PR creation, patch transmission or new GitHub permissions. The coordinator cannot independently inspect the local-only candidate through GitHub until a separately authorized publication step exists; use an explicit Owner-controlled local review/transfer meanwhile. Actual agent/edit permission, candidate integrity and resource usage require consumer validation before release.

Candidate capture rejects nonordinary index flags and intent-to-add, checks actual staged blob types and sizes after clean filters, and rejects existing symbolic candidate refs with non-dereferencing retention. The candidate namespace must not have concurrent external ref writers; this is not isolation from malicious same-UID processes.

### Continue an existing PR (opt-in)

One issue/work item normally has one PR and one remote working branch; multiple task UUIDs and local worktrees/candidate refs are internal evidence, not remote branches. The coordinator creates or reuses the branch and PR once. Local `pr_publication` explicitly binds `pr`, `branch`, `base`, and a named development `profile` in an approved branch session. Example: `{ "pr": 101, "branch": "feat/work", "base": "main", "profile": "develop" }`. Other development tasks are rejected in this session; validation tasks retain their ordinary approved input scope. No default publication, no remote branch or PR creation by Dispatcher. The Owner approves the bounded session once, not each advance.

Before work and before mutation, verify the existing open same-repository PR, exact head/base refs, default-branch exclusion and server-side head SHA. The candidate raw commit must have the old SHA as its sole parent. Persist `ADVANCING` intent with old/new SHA before a single authenticated push of the exact candidate SHA to the bound branch. Git's explicit `--force-with-lease=<ref>:<old>` supplies the old-SHA precondition; the independently verified sole-parent relation restricts the operation to fast-forward, not history rewriting. Refuse configured push options and URL rewrites other than the two exact SSH-only mappings injected by the existing App wrapper (neither matches the fixed HTTPS publication URL); disable hooks, tags, recursive submodules, redirects. On success or lost response, read back the exact PR/ref; confirm only the intended new SHA, then publish result with `pr_advance`. Unknown/conflicting/old outcome blocks; recovery performs GET only, never another push. No fallback branch, no automatic merge. PR state and ref CAS are not a single atomic transaction; repository rulesets and exclusive trusted coordination are still required, including no concurrent close/retarget/merge. App Contents write and PR read, trusted Git configuration and actual authenticated end-to-end proof are required before opt-in. No permission changes are made by installation. The existing PR is reviewed at each exact new head; independent changes require a separate explicit work item. See [Git push](https://git-scm.com/docs/git-push).

### New work without an existing PR (opt-in)

The coordinator creates exactly one ordinary working branch at the intended input SHA, then the Owner authorizes the same bounded session once with `pr_publication.pr: 0` and `bootstrap_head` equal to that exact starting SHA (plus branch, base and profile as above). No PR, dummy commit or task-specific branch is needed at setup. Before the first substantive candidate advance, verify the branch still has the starting SHA and has no open PR. Use the same durable expected-old push path; the bootstrap result has `pr_advance.pr: 0`. The coordinator verifies the published SHA and creates the one actual PR against the approved base. Subsequent development waits before reservation if no PR exists; at the first published SHA, discover exactly one open same-repository PR for the branch, verify its exact head/base and durably bind its number (`bound_pr`) in the private journal. The immutable policy is unchanged. All further advances use that one PR number; no rediscovery or replacement PR on closure, drift or ambiguity. A no-change task does not consume the one initial advance, but does consume the normal task cap. Unknown push still blocks and is never retried. This is not automatic PR creation by Dispatcher. The coordinator handles initial branch and PR operations through its existing GitHub access; repository write/read permissions and live validation remain explicit prerequisites.

### Preparation budget and failure diagnostics

By default the existing task timeout still includes preparation and execution. A bounded worktree policy may explicitly set `preparation_seconds` (1–300; omitted/0 preserves the old behavior). That separate budget covers PREPARING/RUNNING status updates, branch acquisition and checkout; only after successful preparation does the original execution timeout start. Both remain capped by absolute task and session expiry and STOP; publication and acceptance rules are unchanged. On an uncertain execution, the private journal retains a fixed stage/reason and elapsed milliseconds (no stderr, raw config, or arbitrary error text). This is observed failure attribution, not proof of the root cause. Terminal metadata has a separate 45-second deadline; after a transport-only status failure, one terminal-only update may recheck and update the same bound comment, never clear the sticky admission failure. An observed identity conflict is not overwritten. Remote unavailability can still leave stale status; local evidence remains authoritative. Never reset or replay an uncertain session.
