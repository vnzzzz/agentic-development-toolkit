# Dispatcher prototype (unreleased)

This is a manual, fixed-prompt pilot, not an unattended dispatcher. The Owner sets goals, priorities, scope, reviews, stop decisions and acceptance. ChatGPT coordinates delegated work; Claude/Codex execute approved tasks. Automation removes prompt/result relay, not Owner control.

## Result publication pilot

Use the same journal that recorded the successful smoke. Do not reinitialize it or run Claude again to publish a result.

The result publisher requires a dedicated GitHub App profile named `dispatcher`, separate from Claude and Codex. Configure an App installed only on the pilot queue repository, with Metadata read and Issues read/write; no Contents, Pull requests, Administration, Workflows or Actions write permissions are needed. Keep its private key outside the workspace as required by the existing authentication contract. Do not share it with an agent or reuse personal PATs.

From the queue repository, start the publisher under the existing authenticated launcher:

```bash
agent-github-auth status dispatcher
agent-github-auth dispatcher -- python3 src/agent-dev/dispatcher/result_publisher.py --help
```

Supply the original task ID, queue locator, immutable base SHA, journal path and independently confirmed numeric publisher bot user ID; `--approve-publication` is an explicit manual action. The publisher verifies the scoped installation, binds the result to the original task and checks the returned comment actor. It posts a bounded result record without raw model output. The real fixed-smoke publication and reconciliation passed on 2026-12-12 ([evidence](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7642749879)).

The exclusive publication intent file beside the journal must be retained. If the request outcome is uncertain, inspect the remote record; do not delete the intent or automatically repeat POST. A subsequent invocation may reconcile an existing exact result, but cannot retry an unresolved write. This protects a single trusted journal path, not distributed workers or copies of a journal.

## Owner permit and stop control

For a **new** fixed-smoke task, the trusted local operator may create a private control directory using `owner_control.py init --control-dir ABS --task-id ID --approval-sha256 SHA --expires-at UTC`. Pass the same directory as `--control-dir ABS` to `smoke_pilot.py run`. The permit is bound to one task and its transport-bound approval digest; expiry, missing/invalid control files and a stop marker fail closed. This is optional only for the already manually authorized fixed-smoke interface; a future real-task adapter must require an owner policy.

The Owner can issue `owner_control.py stop --control-dir ABS` from another trusted terminal. The controller checks before reservation/launch and during subprocess execution (250 ms polling target, not a guaranteed deadline). Stop after reservation is recorded as UNCERTAIN, not a successful cancellation or automatic rollback. No reset, resume or automatic retry is implemented. Retain the permit, stop marker and journal. Do not run another fixed smoke solely to demonstrate this control; synthetic integration tests cover the mechanism.

## MVP runtime and trust boundary

Run one Dispatcher process in the existing consumer DevContainer, with the existing Claude Code/Codex CLI, project workspace and authentication. Do not add containers, Docker-in-Docker, a Docker socket, a host supervisor, or a second deployment platform. The separate-container synthetic experiment passed but is outside MVP scope ([record](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643396634)).

The threat model is a trusted development operator and trusted agents operating on explicitly authorized tasks, not hostile same-UID code. Keep the dispatcher App credential and journal outside the workspace with restrictive modes; omit dispatcher credential variables from child processes. This prevents accidental inheritance, not access by the same OS user. Do not claim hard isolation or guaranteed termination of detached descendants. Stop/timeout/unknown state blocks subsequent tasks until Owner reconciliation. Use existing project guards, least privilege, explicit task/profile authorization and CLI permissions; do not bypass approval boundaries for production, merge, destructive operations, credentials/admin or sealed evaluation. Never run untrusted task authors or arbitrary remote commands.

## Read-only Goal pilot

Claude Code 2.1.341 successfully ran a noninteractive README task using the Read-only tool list and stream-json output on 2026-12-12. The new `goal_readonly.py` adapter uses the tested flags, one locally selected workspace and exact Git origin/HEAD, a required task-specific Owner permit and existing journal, a six-turn/120-second ceiling, and the existing authenticated Dispatcher App for task retrieval. It compares tracked/index diffs and untracked path names before and after; ignored files and existing untracked contents are not verified. The trusted workspace's hooks still run, so this is not an adversarial sandbox. Keep the journal and control directory outside the workspace; never use this pilot for sensitive files or untrusted tasks. A bounded final result is stored in the private control directory as `result.json`; the CLI prints only status and digest. `GOAL_CLI_OK` means observed successful CLI result, not independent acceptance or proven evaluator completion. To publish the final text, the Owner must inspect the private `result.json`, confirm it contains only material authorized for the destination, and explicitly approve its exact SHA-256 using `result_publisher.py --control-dir ABS --approved-result-sha256 SHA --approve-publication` together with the original task locator and publisher arguments. The existing publisher validates the digest and task binding and reconciles duplicates without repeating a POST. This is not automatic approval of model text. The legacy fixed-smoke record remains unchanged. A stop, drift, or ambiguous result blocks further reservations; retain the journal and permit for reconciliation.

## Go Dispatcher (new v2 pilot, unreleased)

The Owner chose a clean Go implementation before production use rather than maintaining Python compatibility. The historical Python tests and live v1 records remain evidence, not a migration requirement. Never reset or reuse those journals; v2 has a new task/result marker and a new owner-created state directory. Only v2 tasks after the locally configured comment ID are eligible.

The Go executable uses the standard library only: a single Linux process, existing Git/Claude/GitHub App wrapper, no database service or SQLite dependency. A private local directory contains an immutable policy, journal, lock and optional STOP latch. An exclusive flock prevents concurrent controllers. Each state transition is persisted by same-directory write, fsync, rename and directory fsync. Reserve before launch; unknown execution blocks subsequent tasks. Record a publication intent before POST, then reconcile the exact result and bot identity by GET. An unresolved POST is never retried. State must reside on a trusted local filesystem with working flock and fsync, outside the project workspace; this is not a distributed journal. Deleting/resetting state can defeat local protections. No automatic recovery or stop reset.

The initial profile is read-only Claude Goal, bounded to six turns/120 seconds, with exact workspace origin/HEAD and tracked/index diff/untracked path checks, and filtered agent environment. An explicitly initialized local policy authorizes one repository/issue, author and publisher IDs, an expiry and a lower bound on new comment IDs. Priority 0–100 orders eligible tasks (higher first, then FIFO). The policy is an Owner decision; an authorized GitHub actor alone is not approval. By default publish only result digest and status; the Owner can explicitly enable final text publication for a non-sensitive trusted repository. This is not a secret scanner or protection against malicious same-UID code/hooks. Stop/expiry/signal cancels the process group; detached descendants are not guaranteed stopped. No automatic startup.

Build in the source directory using CGO_ENABLED=0; CI builds Linux amd64 and arm64. CLI: agent-dispatcher init --state ABS --policy POLICY.json; agent-dispatcher status --state ABS; agent-github-auth dispatcher -- agent-dispatcher run --state ABS --wait 30m; agent-dispatcher stop --state ABS. The wait flag is a bounded polling window, not a guaranteed hard shutdown deadline for a task started near its end; policy expiry is enforced independently. A run without wait handles at most one task or pending publication. Policy JSON fields: version=2, repo, issue, author_id, publisher_id, after_comment_id, workspace (absolute canonical root), claude (absolute executable), expires_at (RFC3339), publish_text (boolean). Task comment marker is agent-dispatch/v2 followed by newline and a flat JSON object with exactly version=2, task_id (UUID), repo, profile=goal-readonly, base_sha, prompt, timeout_seconds, priority, expires_at. No production or destructive task authorization.

Remaining: exact-head tests and binary build, live Go round trip, useful development profile and Codex, measured startup/idle RSS/CPU, Feature binary delivery and release. The Python prototype is temporarily retained as historical reference until the Go executable passes; do not add more Python functionality. No live v2 policy or release is authorized by this implementation.

See [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md).
