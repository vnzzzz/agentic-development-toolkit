# Dispatcher (Go v2, opt-in)

The Owner chose a clean Go implementation before production use. The superseded Python implementation and its 56-test and live round-trip evidence are available at [8492bdf](https://github.com/vnzzzz/agentic-development-toolkit/tree/8492bdf833b456efd7226141bbfc2b9b8fe4f3b0) and [the live acceptance record](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643835406). It is not part of the current runtime or a migration requirement. Never reset or reuse those journals; v2 has a new task/result marker and a new owner-created state directory. Only v2 tasks after the locally configured comment ID are eligible.

The Go executable uses the standard library only: a single Linux process, existing Git/Claude/GitHub App wrapper, no database service or SQLite dependency. A private local directory contains an immutable policy, journal, lock and optional STOP latch. An exclusive flock prevents concurrent controllers. Each state transition is persisted by same-directory write, fsync, rename and directory fsync. Reserve before launch; unknown execution blocks subsequent tasks. Record a publication intent before POST, then reconcile the exact result and bot identity by GET. An unresolved POST is never retried. State must reside on a trusted local filesystem with working flock and fsync, outside the project workspace; this is not a distributed journal. Deleting/resetting state can defeat local protections. No automatic recovery or stop reset.

Before reservation, stale-HEAD, expired and invalid task bodies from the authorized author are durably rejected by comment ID, body digest, parsed task UUID (if available) and a fixed reason. Status exposes those metadata-only rejections; a fresh UUID and new comment are required to resubmit. No result is posted for rejected work. Normal later tasks remain eligible. Transport identity inconsistencies, changed rejected comments, duplicate UUIDs, conflicting publisher results, reserved/uncertain execution and unresolved publication still halt fail-closed. Do not reset state to bypass these conditions.

The default `goal-readonly` profile is read-only Claude Goal, bounded to six turns/120 seconds, with exact workspace origin/HEAD and tracked/index diff/untracked path checks, and filtered agent environment. An explicitly initialized local policy authorizes one repository/issue, author and publisher IDs, an expiry and a lower bound on new comment IDs. Priority 0–100 orders eligible tasks (higher first, then FIFO). The policy is an Owner decision; an authorized GitHub actor alone is not approval. The final bounded result is retained in the private journal; status never prints text. By default publish only result digest and status; the Owner can explicitly enable final text publication for a non-sensitive trusted repository. This is not a secret scanner or protection against malicious same-UID code/hooks. Stop/expiry/signal cancels the process group; detached descendants are not guaranteed stopped. No automatic startup.

Run `make dispatcher-build` in a source checkout with the Go version pinned in `go.mod`. CI and the existing manual Feature release workflow build stripped, CGO-disabled Linux amd64/arm64 executables and include them plus SHA-256 checksums in the Feature payload. Consumer installation selects the architecture and verifies the packaged files; no Go/Python runtime is needed by Dispatcher. CLI: agent-dispatcher init --state ABS --policy POLICY.json; agent-dispatcher status --state ABS; agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m; agent-dispatcher stop --state ABS. The wait flag is a bounded polling window, not a guaranteed hard shutdown deadline for a task started near its end; policy expiry is enforced independently. A run without wait handles at most one task or pending publication. Policy JSON fields: version=2, repo, issue, author_id, publisher_id, after_comment_id, workspace (absolute canonical root), claude (absolute executable), expires_at (RFC3339), publish_text (boolean). Task comment marker is agent-dispatch/v2 followed by newline and a flat JSON object with exactly version=2, task_id (UUID), repo, profile=goal-readonly, base_sha, prompt, timeout_seconds, priority, expires_at. No production or destructive task authorization.

## Validation profile

An explicitly initialized policy can select `profile: "goal-validation"`, `max_seconds` (1–14400), `max_turns` (1–200) and `validation_commands` (1–32 locally authored literal commands). The remote task must select that exact profile and a timeout within the local bound. Claude receives Read/Glob/Grep/Bash and the literal `Bash(command)` allow rules with `dontAsk`; project/user/managed permissions and hooks can still affect execution. These flags are not an independent allowlist or sandbox. Use only trusted workspaces with audited effective settings; do not authorize broad shell, credential access, production operations or protected evaluation. No Edit/Write tools, and tracked/index/untracked-path invariance is checked; ignored scratch artifacts and pre-existing untracked contents are not covered. Validation uses a normal bounded print prompt, not the `/goal` prefix. The adapter supplies locally authorized command guidance: issue requested literal commands separately without wrappers or redirects. This does not widen CLI permissions. A reported permission denial is recorded as `UNCERTAIN` with diagnostic outcome `PERMISSION_DENIED`, without publication or automatic retry; a denial does not prove earlier tools had no side effects. Other ambiguous execution remains `EXECUTION_UNCERTAIN`. The local policy authorizes commands, not arbitrary remote CLI flags. The default read-only profile cannot specify validation commands or extended bounds. Bounded read-only and validation round trips have been exercised in Researchi with Feature 1.3.0.

Remaining: reusable locally approved session/task catalogs, Codex and full development profile. No unattended operation or automatic release is authorized. No compatibility layer with the retired prototype.

See [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md).

## Operator workflow (next release)

The installed executable exposes version-matched JSON examples without a source checkout:
```sh
agent-dispatcher policy-example goal-validation > policy.json
# Edit the intentionally expired placeholders, IDs, workspace, and commands.
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```
The check is local and non-mutating, not a credential or full workspace audit.
Start is an explicit foreground exec of the existing App wrapper from the configured
workspace; it does not fetch, create a worktree, or bypass credential checks.
Optional `max_tasks` (1–1000, zero/omitted preserves the old behavior) limits durable
reservations across restarts. Once the limit is published, polling exits with
TASK_LIMIT_REACHED; the policy cannot execute more tasks even if started again.
Unresolved execution/publication still blocks or reconciles under existing rules.
The example sets one task and disables text publication; opt in to normal technical
report text only for a trusted private repo. Inspect shows lock/expiry/cap and record
counts, not task/result content; lock unavailable is not proof of an active PID.
No auto-start, policy mutation, or state reset.
