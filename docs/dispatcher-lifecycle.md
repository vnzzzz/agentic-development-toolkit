# Optional detached Dispatcher lifecycle

[日本語](dispatcher-lifecycle.ja.md)

The Dispatcher is one optional workflow, not a required development environment or a host management service. Installing the Feature does not start it. Normal foreground use, manual CLI and CI are unchanged. The consumer owns its private policy and project-specific commands. See [Dispatcher contract](dispatcher-pilot.md) for authorization, task/result, and state semantics.

After initializing a bounded worktree session with an explicitly approved finite task count and expiry, choose foreground or detached start:

```sh
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/private/session --wait 8h --detach
agent-dispatcher inspect --state /absolute/private/session
agent-dispatcher stop --state /absolute/private/session
```

Use the storage mode actually configured for the dedicated App; the example assumes persistent storage. State must be on a trusted private filesystem outside the workspace; persist it across rebuild only through an explicitly chosen storage location. Detached start requires a positive polling window (maximum 24h); expiry and task cap still apply. A previously stopped, expired, exhausted or unresolved session cannot be detached-started. Reconciliation of pending/uncertain work remains a foreground Owner-review operation; do not reset journals. A clean idle session may be started again explicitly while the same immutable policy remains valid. A prior STARTING, ACTIVE or HALTED snapshot (including an abrupt container exit with a stale snapshot) is not proof of clean shutdown; detached restart is refused. Inspect and reconcile explicitly in foreground when appropriate, then establish a fresh bounded policy for another detached session. Do not edit or reset retained lifecycle evidence.

The launcher starts the existing App wrapper in a separate Linux session with no terminal handles. The child acquires the existing exclusive journal lock, loads policy, checks outstanding work and verifies App repository scope, initializes optional live status, then signals readiness over an inherited pipe. The initiating process acknowledges before task admission; EOF, timeout or failed authentication does not authorize tasks. The acknowledgement pipe is watched during preflight; a failed launch cancels owned subprocesses, with bounded graceful cleanup before any forced launch-group termination. Forced cleanup is uncertain, not proof all descendants exited. The launcher is not a long-running supervisor. No systemd, cron, daemon PID file, Docker socket, new service or automatic restart. In addition to the state lock, a fixed private `/tmp/agent-dispatcher-<effective-uid>/lock` excludes concurrent Dispatcher runs across different state directories for the same UID in the same container filesystem. Never delete this lock during execution. Separate UIDs or separate `/tmp` mounts are outside this exclusion; the consumer must use a single unprivileged dispatcher identity. Use a container init that reaps orphaned processes.

`inspect` exposes the last detached lifecycle metadata (STARTING/ACTIVE/EXITED/HALTED) and existing lock/policy/journal counts. This metadata is not proof of current process liveness, especially after abrupt container exit. No raw stdout/stderr log is retained; wrapper output is discarded in detached mode and journal remains the durable execution evidence. Failed preflight has a generic startup error; use foreground start for diagnosis. The explicit startup handshake confirms preflight/acknowledgement, not indefinite liveness. Do not retry an ambiguous acknowledgement blindly; inspect first. The current STOP latch is permanent for a session and is checked by the running worker. No PID-based signal command is exposed.

This change does not enable a Dev Container lifecycle hook. Automatic startup/resumption, live authenticated consumer validation, resource measurements and remote cancellation remain separate work. Same-UID execution is not an OS sandbox; detached worker descendants are not guaranteed contained.
