# Dispatcher acceptance and rework

[日本語](dispatcher-acceptance.ja.md)

This is a coordinator contract for any consumer repository using the optional Dispatcher workflow. It does not add a second queue, remote execution capability, mandatory review service, or automatic approval. GitHub issue/PR/CI and immutable task/result comments are the evidence channel; the local policy and journal remain the execution authority. ChatGPT may perform these checks during active turns. Installing the Feature does not activate this workflow.

## Separate execution from acceptance

`PUBLISHED` / `COMPLETED` means an invocation produced a confirmed result, not that a development goal passed. `COMMAND_EXITED` includes nonzero exit codes. `GOAL_CLI_OK` is CLI completion, not independently verified test success. A stale heartbeat is unknown liveness; never infer success from an absent report.

Before dispatch, record the goal, scope and non-goals, exact input commit, profile, required checks, acceptance criteria and approval constraints on the consumer issue/PR. Keep raw or sensitive data local; do not put secrets in task prompts or comments. Use the [canonical Markdown task form](dispatcher-pilot.md). A fixed command uses its exact generated validation heading/body; criteria belong in the surrounding issue/PR, not remote command arguments.

## Verify before deciding

1. Re-read the exact task comment and result comment from the configured repository/issue. Check unedited authorship, expected author/publisher IDs, UUID, original comment ID, task body SHA-256, repository/profile, input commit, branch if applicable, and policy digest when available. Verify the exact visible Markdown digest `display_sha256` and immutable full comment. `result_sha256` binds the raw local report, not its sanitized/truncated display. Do not claim independent verification of unseen raw text.
2. Check live status and journal-derived counts; distinguish known execution failure from uncertainty. An unresolved reservation or publication, conflicting identity, missing/edited evidence or stale status with unknown outcome is BLOCKED, not automatic rework. Do not reset journals or retry ambiguous effects. A permission denial, the diagnosis of its retained changes and its retirement with `recover` are unverified work, not acceptance evidence. A completed result that reports denied requests is judged by its candidate and verification; the agent's report is withheld, so check whether the task's goal was met despite the denial.
3. Check the actual exit code, exact commit and PR diff (where applicable), actual CI run/head and required check results, test scope and data coverage. A zero exit alone cannot prove all acceptance criteria. This includes `PASSED` in a result with [candidate verification](dispatcher-pilot.md#verify-each-candidate-before-adoption-opt-in): review the diff for changed tests or other files the check reads. `DEVELOPMENT_VERIFICATION_FAILED` is a known failure and normally leads to REWORK; no output commit was published. For development output, independently identify its output commit; `base_sha` is only the admitted input. No moving branch name is proof of the tested commit.
4. Record a coordinator decision in the same issue/PR with links to the original task, result and independent evidence. State gaps and next action. Owner approvals for merge, production, protected data, credentials/admin and destructive actions are unchanged.

## Decision record

Use the existing issue/PR, not a new tracking service. A concise ordinary comment (not a dispatcher task envelope) is sufficient. Recommended fields:

| Field | Meaning |
| --- | --- |
| Decision | ACCEPT / REWORK / BLOCKED |
| Task | UUID and immutable task comment link |
| Result | immutable result comment link and result SHA-256, or explicit missing/uncertain |
| Input | exact base SHA and branch if applicable |
| Output | exact reviewed/tested output SHA if applicable |
| Evidence | exact CI/job, PR diff, validation report, actual exit |
| Discrepancy | unmet criterion or unresolved uncertainty |
| Next action | follow-up task, human approval or investigation |

- ACCEPT: evidence meets the recorded criteria. It is not a merge authorization.
- REWORK: a known outcome or independently verified discrepancy needs correction. Record the reason and predecessor, then submit a fresh task UUID at the newly verified exact commit with the existing policy/profile/expiry constraints. Never edit the old task or result, reuse a UUID, reset a journal, or force push to simulate rollback. Link the new task in the decision comment thread or issue. The worker receives only the existing authorized task schema.
- BLOCKED: evidence missing/conflicting, execution/publication uncertain, or Owner approval required. No automated retry or privilege expansion. Preserve the existing evidence and investigate.

A completed result does not automatically schedule another task. Queue admission still follows the existing bounded local policy, not these advisory comments. In ordinary use the coordinator dispatches subsequent tasks only after its acceptance/rework decision; the Dispatcher does not enforce that ordering for an already authorized queue. No new remote marker is interpreted as authority.

## Integration acceptance

Before general adoption, verify two independently identified exact input commits using the same locally approved validation command: a known failing outcome, then a fresh UUID for the corrected commit and a successful outcome. Check immutable task/result binding, exit and result digests, decision evidence, restart/replay prevention, finite cap and stop behavior. 

The Toolkit provider verifies its release with runtime-independent integration fixtures and representative tests in an actual Dev Container using the published Feature and authenticated App transport. Use repeatable fault injection for exceptional paths; a live failure in a downstream project is not a prerequisite for provider acceptance. Measure ordinary operator actions and resource behavior, distinguishing wrapper attempts from underlying HTTP requests or token operations. Record untested conditions and measurement limits in the owning issue.

Each consumer separately verifies its project-specific configuration, profiles and data-dependent checks. Consumer adoption is not a gate for closing a sufficiently tested provider issue; report generalizable defects back to the provider without exposing private project evidence.

### Measure Dispatcher overhead

- Run `make test` in the Toolkit development environment. The `revoked-grants` line measures the installed Supervisor with two revoked grants. Readiness includes launch and detection (100 ms polling plus probe time). CPU and peak RSS cover the short process lifetime, including shutdown, excluding children. This is a startup sample, not a steady idle rate.
- For steady idle, compare equal windows with no eligible grant and with one authorized, empty queue. Record grant count, duration, architecture and version. Sample the same Supervisor PID with `ps -p PID -o etimes,time,rss` at both ends. CPU time has whole-second resolution and RSS is a snapshot. Container statistics include unrelated processes. Use lifecycle transport totals only after a normal exit of an isolated run. They count wrapper attempts, not bytes or HTTP requests. Leave shared Supervisors running.
- For an authorized task, match the task and result by ID and input SHA. Compare GitHub comment creation times with the local record’s `execution.wall_ms` (adapter including workspace checks). The difference includes polling, preparation and publication. Do not attribute it to a single stage. Record `workspace --json` logical bytes separately from disk allocation, and CI step durations separately from local runs.
