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

## Containment design gate

Prefer the smallest enforceable deployment boundary rather than another credential framework. The existing DevContainer remote user often has sudo or controls the workspace; merely adding a second UID to such a container is insufficient. The controller must have an immutable code path, private key/journal/permit storage, and a trusted execution supervisor outside worker control. The worker must not have access to those paths, controller process memory, privileged host mounts, Docker socket, sudo/root escape, or human credentials. Its own CLI/model and repository access are explicitly scoped. Use a separate container or a restricted same-container UID only after verifying these properties; choose the topology after examining the actual consumer environment. Test denial with dummy assets before any real credentials or task. Stop must cover the entire execution boundary, including detached descendants; the current process-group stop alone is insufficient. Do not give a worker a Docker socket or elevate its permissions to implement cancellation.

## Synthetic containment probe

The first isolation experiment is a controller-side Docker test, not an agent launcher. It uses a locally available trusted Debian-based image resolved to its exact image ID, starts only fixed synthetic commands, with no bind mounts, no network, a read-only root filesystem, non-root UID, no capabilities, no-new-privileges, default seccomp and bounded resources. It checks the effective worker settings and container-level termination of a detached session. It never mounts a project, uses a model, or reads real credentials. Existing feature-ci executes this test on its Docker runner; no new workflow is needed.

For manual reproduction, run only from an authorized Docker controller environment (not the Researchi worker) with the image already available:

```bash
bash test/agent-dev/dispatcher/containment_probe.sh mcr.microsoft.com/devcontainers/base:bookworm
```

Only the two disposable containers created by the test are removed. An ambiguous creation is reported by its unique name for operator inspection. Successful synthetic testing does not validate the consumer's actual container runtime, network-enabled worker, credential injection, project workspace or a production supervisor.

## Remaining gates

The existing App session variables and filesystem permissions are not a security boundary against a same-UID worker. In particular, no agent may share the publisher's key, journal or ability to modify controller code. Before arbitrary tasks or unattended operation, demonstrate separate worker/control identities and enforceable access restrictions, cancellation and approval policy. Python is currently a manual pilot prerequisite (full Python 3.11+ standard library); Feature installation and release are separate work.

See [GitHub App authentication](github-agent-identity.md) and [Security](../SECURITY.md). No automatic startup or release is authorized by this prototype.
