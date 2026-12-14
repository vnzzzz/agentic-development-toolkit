# Dispatcher operations and lifecycle

[日本語](dispatcher-lifecycle.ja.md)

The Dispatcher is one optional workflow, not a required development environment or a host management service. Installing the Feature does not start it. Normal foreground use, manual CLI and CI are unchanged. The consumer owns its private policy and project-specific commands. See [Dispatcher contract](dispatcher-pilot.md) for authorization, task/result, and state semantics.

## Prepare and start

The fixed-command example and synthetic preflight require Feature 2.1.0 or later. Check the installed executable and its matching source revision; the reference is not a publication claim. A fixed-command-only session requires the dedicated GitHub App and pinned scanner, but no agent login or private agent home. If running an agent, provision and audit its dedicated configuration and authentication (see [authentication](github-agent-identity.md) and [policy contract](dispatcher-pilot.md#local-policy-and-execution-conditions)).

```sh
# Run in a new private directory outside the workspace; do not overwrite a policy.
umask 077
set -C
agent-dispatcher --version
agent-dispatcher policy-example command > policy.json
# Replace the deliberately expired placeholders with approved local values.
# For agent validation, use policy-example goal-validation instead.
agent-dispatcher check-policy --state /absolute/new-state --policy policy.json
agent-dispatcher init --state /absolute/new-state --policy policy.json
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m
agent-dispatcher inspect --state /absolute/new-state
```

- `check-policy` performs static validation and a bounded synthetic scanner preflight. It creates no state and does not audit credentials or effective CLI settings. `init` performs static validation only.
- `start` launches in the configured workspace through the existing App wrapper, repeating scanner preflight before task admission. Startup itself does not fetch or create a worktree.
- Foreground is the default. For a bounded worktree session with explicitly approved finite task count and expiry, choose `--detach`. The wait flag limits polling, not execution of a task started near its end; policy expiry applies independently. Without wait, run handles at most one task or pending publication.
- `status` exposes journal metadata and `inspect` exposes the state described below. Neither prints task/result text.

```sh
# Alternative to foreground start for an initialized session
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m --detach
agent-dispatcher inspect --state /absolute/new-state
agent-dispatcher stop --state /absolute/new-state
```

`stop` sets the permanent local STOP latch. Expiry, stop and signal cancel the process group. Remote cancellation is not implemented; detached descendants are not guaranteed stopped.

## State storage and recovery

Use the storage mode actually configured for the dedicated App; the example assumes persistent storage.

State must be on a trusted private filesystem outside the workspace. Persist it across rebuild only through an explicitly chosen storage location. Set the local policy `state_storage` to `volatile` (container-local, preserve before rebuild) or `persistent` (operator-provisioned dedicated mount); omission is legacy/unknown. This declaration is not a mount or rebuild proof. Do not place state in agent credential volumes. If persistence is wanted, explicitly mount a separate consumer-owned volume at a private state parent, prepare it with the remote UID and mode 0700, and choose a new state path below it; no automatic volume, migration, deletion or restart. Check the actual mount and verify retained journal after rebuild before claiming persistence.

### Restart and reconciliation

Detached start requires a positive polling window (maximum 24h); expiry and task cap still apply. A previously stopped, expired, exhausted or unresolved session cannot be detached-started. Reconciliation of pending/uncertain work remains a foreground Owner-review operation; do not reset journals. A clean idle session may be started again explicitly while the same immutable policy remains valid. A prior STARTING, ACTIVE or HALTED snapshot (including an abrupt container exit with a stale snapshot) is not proof of clean shutdown; detached restart is refused. Inspect and reconcile explicitly in foreground when appropriate, then establish a fresh bounded policy for another detached session. Do not edit or reset retained lifecycle evidence.

For example, a consumer can add the following entry to its existing `mounts` array (not to the Toolkit Feature defaults):

```json
{"source":"agentic-dev-dispatcher-state-${devcontainerId}","target":"/var/lib/agentic-dev/dispatcher-state","type":"volume"}
```

After provisioning the mount, the operator verifies its ownership and mode (`0700`, remote UID), uses a fresh child path for `--state`, and sets `state_storage: "persistent"` in the private policy. The App storage mode is an independent choice. Verify the mount from the host; a path under `/var/lib/agentic-dev` alone is not evidence of persistence. Never mount over existing journals or move them implicitly.

## Detached startup and exclusion

The launcher starts the existing App wrapper in a separate Linux session with no terminal handles. The child acquires the existing exclusive journal lock, loads policy, checks outstanding work and verifies App repository scope, initializes optional live status, then signals readiness over an inherited pipe. The initiating process acknowledges before task admission; EOF, timeout or failed authentication does not authorize tasks. The acknowledgement pipe is watched during preflight; a failed launch cancels owned subprocesses, with bounded graceful cleanup before any forced launch-group termination. Forced cleanup is uncertain, not proof all descendants exited. The launcher is not a long-running supervisor. No systemd, cron, daemon PID file, Docker socket, new service or automatic restart.

In addition to the state lock, a fixed private `/tmp/agent-dispatcher-<effective-uid>/lock` excludes concurrent Dispatcher runs across different state directories for the same UID in the same container filesystem. Never delete this lock during execution. Separate UIDs or separate `/tmp` mounts are outside this exclusion; the consumer must use a single unprivileged dispatcher identity. Use a container init that reaps orphaned processes.

## Inspect and terminal evidence

`inspect` exposes the last detached lifecycle metadata (STARTING/ACTIVE/EXITED/HALTED) and state/container lock probes, policy/journal counts, declared storage (persistence unverified), cumulative launch intents, observed adapter returns, command exit counts, execution deadline failures and measured adapter wall time.

Unknown launch/exit evidence is separate; legacy records remain unknown. Terminal detached metadata includes Linux Dispatcher-process-only CPU time and peak RSS when available, not worker tree resources. `remaining_worker_processes` is null (unverified); an idle lock and terminal snapshot are not proof of absence of escaped descendants. `policy_active` describes the STOP/expiry gate, not readiness to admit another task; inspect `task_limit_reached`, lifecycle and locks separately. This metadata is not proof of current process liveness, especially after abrupt container exit.

No raw stdout/stderr log is retained; wrapper output is discarded in detached mode and journal remains the durable execution evidence. Failed preflight has a generic startup error; use foreground start for diagnosis. The explicit startup handshake confirms preflight/acknowledgement, not indefinite liveness. Do not retry an ambiguous acknowledgement blindly; inspect first. The current STOP latch is permanent for a session and is checked by the running worker. No PID-based signal command is exposed.

No Dev Container lifecycle hook or automatic startup/resumption is enabled. Full worker-tree resource measurement and remote cancellation are not implemented. Verify the installed Feature and actual state mount in the consumer before adoption.

## Observed bounded sessions

Set `live_status: true` only for a bounded worktree session (the catalog example enables it). The private journal binds a random session ID and the one mutable bot-authored `agent-dispatch-status/v2` comment. Creation is reserved before POST; lost responses are reconciled by GET, never a second POST. The status comment is separate from immutable task/results and renders a phase icon, progress table, links and next action with hidden metadata. It contains phase, session/policy identity, heartbeat, last successful queue poll, candidate count at that poll (not validated queue size), active task/SHA where available, counts and last published result comment; no prompt, command or report content. Transitions update the same comment; heartbeat every five minutes while running, including long tasks. The last successful poll may be old while a task runs. Treat a heartbeat older than ten minutes as stale/unknown, never proof of liveness or success. STOP/expiry may send one final metadata-only status update; no new task authority. Status failure halts further admission; an interrupted reservation remains uncertain, a completed result already saved locally remains recoverable under the existing journal rules. A crash may leave stale status. Before editing, verify the bound comment; conflicting/missing or ambiguous creation stops rather than recreating it. No remote cancellation or automatic detached startup yet.

Idle polls still reconcile full comment snapshots, including immutable published task and result evidence, but run Git workspace inspection only when unseen candidate task comments exist. Adaptive idle delay 30–35s, 60–65s, then 120s; reset after work. Only a pre-reservation read failure is retried, with bounded delay and halt on the third consecutive failure. No retry of uncertain execution or result POST. Actual API token churn and idle/active resource usage must be measured in the consumer before continuous adoption.

Status writers are serialized with a cancellation-aware gate; metadata access never waits for network I/O. A task deadline applies while waiting for the status writer as well as during status requests.
