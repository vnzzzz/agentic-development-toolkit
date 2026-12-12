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

## Runtime migration (proposed Go target)

The Python prototype at 8492bdf passed 56 tests and the live manual Goal round trip. Preserve it as the temporary reference; do not add further product functionality to Python while porting. The target is a single CGO-disabled Go executable in the existing DevContainer, built for Linux amd64 and arm64 in CI, with no consumer Python/Go toolchain requirement. Reuse the existing GitHub App wrapper, Git and agent CLIs; do not create another auth system or service. Evaluate a pinned CGO-free SQLite driver against the existing journal schema, locking, duplicate prevention and recovery before selecting it. Do not reinterpret old state or silently initialize a replacement journal. Retain v1 task/approval/result wire contracts and real pilot evidence. First Go slice ports the flat canonical digest with golden tests from the real Goal task; it is not yet a runnable dispatcher. Port the inspector, journal, bounded agent process, publication and queue in cohesive slices, with equivalent negative tests and one final live round trip. Remove the Python implementation from the release path once parity is established; no dual-runtime product. Measure cold startup, idle RSS/CPU, binary size and build/install impact on the same runner; network/model execution dominates end-to-end latency. No release or automatic enablement before acceptance.

## Remaining gates

The manual Goal round trip passed ([evidence](https://github.com/vnzzzz/agentic-development-toolkit/issues/50#issuecomment-7643835406)). The bounded `queue_once.py` entry point discovers locally approved tasks in a single issue using the existing App, selects the lowest eligible comment ID (FIFO), re-fetches it, and runs at most one Goal. Use one persistent journal, an owner-controlled 0700 state directory outside the workspace and permit directories named by task UUID (created with `owner_control.py init`). The state directory STOP latch stops polling/active execution. `--wait-seconds` is optional, up to 3600 seconds, and polling is every 15 seconds while idle. The CLI accepts the local state-dir, journal, workspace, Claude executable, repository/queue/issue and author/publisher IDs; it does not create permits or a journal. A completed run returns AWAITING_REVIEW; final text still uses the reviewed publisher. Existing unresolved reservations or a remote result without matching local reservation block execution. No auto-start or unreviewed publishing. Verify this entry point and then design explicit reusable Owner policy and automatic report publication. Automatic queue consumption requires a separately enabled Owner policy (scope, priority, pause/stop and acceptance); no automatic startup by default. Python remains a manual pilot prerequisite (full Python 3.11+ standard library); Feature integration and release are separate work.

See [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md).
