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
- `status` exposes journal metadata and `inspect` exposes the state described below. Neither prints task/result text. Since Feature 2.2.0, `status` validates retained policy/journal integrity without requiring the original workspace, executables or agent homes; this is historical evidence, not execution readiness.

```sh
# Alternative to foreground start for an initialized session
AGENT_GITHUB_APP_STORAGE=persistent agent-dispatcher start --state /absolute/new-state --wait 30m --detach
agent-dispatcher inspect --state /absolute/new-state
agent-dispatcher stop --state /absolute/new-state
```

`stop` sets the permanent local STOP latch. Expiry, stop and signal cancel the process group. Remote cancellation is not implemented; detached descendants are not guaranteed stopped.

## Managed supervisor (Feature 2.2.0)

Feature 2.2.0 and later include the opt-in managed supervisor. The supervisor keeps one execution process per container/UID across finite local grants in the same repository, workspace and App identity. Use the dedicated persistent volume described below. A grant is an existing bounded worktree policy with `state_storage: "persistent"`; its locally assigned ID, policy digest, route and retained journal bind execution. Set `live_status: true` to expose the grant ID in its existing status comment. The coordinator can switch among enrolled Issue/branch/profile scopes without starting another process. A single explicitly approved coordination Issue can carry tasks for multiple work items; separate PR publication scope is still required. No remote grant creation or extension.

```sh
# Initial local approval; use a fresh private root on the actual mount.
agent-dispatcher supervisor-init --state /absolute/supervisor --policy /private/first-policy.json
agent-dispatcher supervisor-start --state /absolute/supervisor --detach
agent-dispatcher supervisor-status --state /absolute/supervisor
# Explicit additional local authorization; no process restart.
agent-dispatcher grant-add --state /absolute/supervisor --policy /private/next-policy.json
```

For initial managed setup, `policy-example supervisor` prints an intentionally expired catalog template with persistent state, live status and grant-lifetime budget. Replace the placeholders with locally reviewed values before initialization.

### Reusable project setup and authorization

`setup --interactive`, `authorize --interactive`, `summary` and `workspace` require `agent-dev` 2.12.0 or later. Check the installed version with `agent-dispatcher --version` before using these examples; a version is usable only once it is published and installed.

| Feature | Available from |
| --- | --- |
| `setup --interactive`, `authorize --interactive`, `summary`; `workspace` listing every path; `--json` output | 2.12.0 |
| `workspace` grouped default view, with `--details` for the per-path listing ([Inspect project storage](#inspect-project-storage)) | 2.13.0 |
| `lifecycle.halt_cause`, `halt_review` and `lifecycle.transport.last_failure_at` in `supervisor-status` / `summary` ([halt cause](#observed-bounded-sessions)) | 2.13.0 |
| Resolved argv in the interactive confirmation, and naming of an eligible grant on the same Issue in `setup` / `authorize` | 2.13.0 |
| Permission-denial diagnosis in `summary` / `supervisor-status`, and `summary --details` ([Diagnose a permission denial](#diagnose-a-permission-denial)) | After 2.13.0 (not yet released) |
| `recover`: retire a permission-denied grant and recover the supervisor in one reviewed interaction ([Recover from a permission denial](#recover-from-a-permission-denial)) | After 2.13.0 (not yet released) |
| Short `[y/N]` confirmation in `setup --interactive` and `authorize --interactive`, answered the same way as `recover` | After 2.13.0 (not yet released) |
| `setup --verify-path`: candidate verification by the Dispatcher, and completion after a limited permission denial ([Verified development](#verified-development)) | After 2.16.0 (not yet released) |

None of the 2.13.0 additions changes automatic recovery, retry or the scope of authorization.

From the consumer checkout, provision the dedicated state mount (see below) and configure the Dispatcher App/key using the existing authentication guide. Provision a dedicated Claude home only if using agent profiles. The CLI uses the existing App wrapper automatically and copies no credentials. Every `setup` and `authorize` invocation, preview or approval, checks the dedicated mount, owner-private mode (0700) and checkout/App identity. Setup also checks the proposed configuration against the scanner and the App's effective repository permissions before saving it. Authorize repeats the scanner and remote GitHub preflight for the saved configuration and takes the latest existing comment as the lower bound. The Supervisor repeats scanner and App checks when it activates each grant.

For a first fixed check, replace the Issue number, coordinator’s numeric GitHub ID, branch and validation command. Review the scope and answer `Save this configuration? [y/N]`. Review the separate grant and answer `Authorize up to 4 tasks on #42 until … UTC? [y/N]`. This example allows up to four tasks over two hours. `y` or `yes`, in any case, approves. Enter, `n`, EOF or any other answer cancels and changes nothing. `recover` takes the same answer.

```sh
agent-dispatcher setup --interactive --issue 42 --author 12345 --base main \
  --command-arg=/usr/bin/make --command-arg=validate
agent-dispatcher authorize --interactive --max-tasks 4 \
  --expires-at "$(date -u -d '+2 hours' +%Y-%m-%dT%H:%M:%SZ)"
agent-dispatcher summary
```

`--interactive` requires terminal input and output. It selects `--state ROOT`, then `AGENT_DISPATCHER_STATE_ROOT`, then the default root. Confirmation repeats the checks and rejects a changed plan. The two confirmations stay separate: `setup` only saves the configuration and `authorize` only adds a grant, each after its own preview and its own answer, so one `y` never approves both. The question restates what is approved (for `authorize`, the task cap, the Issue and the expiry); the preview above it remains the full statement of the approved scope. In 2.12.0 and 2.13.0 the answers are the words `save` and `authorize`, typed in full. After 2.13.0 these words are still accepted, each only at its own command, so existing notes and habits keep working; they are no longer printed in the prompt. If `summary` suggests starting the Supervisor, review and run the suggested command. Check live status on GitHub and submit a new [task](dispatcher-pilot.md) on the approved Issue.

For scripts, omit `--interactive` and repeat each preview with the same arguments and `--approve APPROVAL_SHA` as before. Reuse the same absolute expiry. For development, replace the command arguments with `--claude-home /private/dispatcher-claude --write-path src/ --max-items 2 --publish-scope`. Omit write paths and item cap for read-only use.

The default state root is `/var/lib/agentic-dev/dispatcher-state/supervisor`; in non-interactive mode, pass `--state ROOT` to both commands for a custom root directly beneath its dedicated mount. To reuse an existing non-abandoned grant, use `setup --state ROOT --from-grant ID` and approve its preview instead of entering profiles again. Static PR bindings are not imported into reusable authorization. Advanced profile options remain available through the existing private policy workflow and import.

Setup saves only a reusable owner-private configuration beside the supervisor root. It does not enroll a grant or start a worker. To change configuration, run setup again and review the old/new values before approving. Authorize uses a fresh finite expiry/task cap and a current remote comment lower bound, preserves retained journals, and refuses an already eligible grant on the same route. Both previews bind approval to the proposed values; a changed preview requires fresh approval. The displayed configuration is local only; do not put credentials in command arguments. Verify native setup and rebuild in the consumer before adoption.

In the interactive confirmation, `agent-dev` 2.12.0 shows only profile names; review the argv in the printed plan JSON. From 2.13.0, the confirmation also lists each runnable direct command as resolved by the worker: the executable, the argv as a JSON array with one element per argument (no shell), and its `argv_sha256`, which a result for that selection reports (file-artifact slots are replaced per task, so no digest is shown for them). With named variants, each variant is listed with its full argv; the variant name only selects its suffix and is never an argument. A final line states what the Issue status publishes: with `publish_scope`, profile names, modes, limits and variant names; executables and argv are never published. If setup rejects a command, it names the profile and the fix: pass the absolute executable (for example from `command -v make`) as the first `--command-arg`, then each argument as its own `--command-arg`. Run setup again; an approval of the previous preview cannot save the corrected command.

#### Verified development

Available after 2.16.0 (not yet released). This setup lets the agent edit `src/` without a shell, and has the Dispatcher run `make validate` on every candidate before a push:

```sh
agent-dispatcher setup --interactive --issue 42 --author 12345 --base main \
  --claude-home /private/dispatcher-claude --write-path src/ --max-items 2 --publish-scope \
  --command-arg=/usr/bin/make --command-arg=validate \
  --verify-path Makefile --verify-path ci/
```

Repeat `--verify-path` for every repository file or directory that defines the check. It requires `--write-path` and `--command-arg`, and a path that overlaps a write path is refused. The confirmation shows the command, the definition paths and that the agent has no shell. Without `--verify-path` nothing changes, and the confirmation states that candidates are not verified by the Dispatcher. Existing grants keep their policy: run `setup`, then `authorize` a new grant. Dependencies are not installed; the check must work in a fresh checkout. See [the contract and its limits](dispatcher-pilot.md#verify-each-candidate-before-adoption-opt-in).

| Event | Owner operations |
| --- | --- |
| First setup and authorization | 4: `setup`, `authorize` and two `y` |
| Limited denial, verification passed or failed | 0 |
| Denial with unknown effects, no changes left | 2: `recover` and one `y` |
| Denial with unknown effects and changes left, or a verification with unknown effects | The [manual decision](#diagnose-a-permission-denial) |

These are counts of the confirmation flow, not a measurement. Guided `recover` covers only `PERMISSION_DENIED`; a verification with unknown effects is `EXECUTION_UNCERTAIN` and always needs the manual decision.

After `DEVELOPMENT_VERIFICATION_FAILED`, the change is in the local ref `refs/agent-dispatcher/candidates/<task_id>` and in `worktree-<task_id>`; `verify-<task_id>` is the checkout the command ran in, where you can rerun it yourself. The Dispatcher carries nothing over. To continue, submit a new task with a new UUID. Each verified candidate adds one checkout to disk use, which `workspace` lists.

#### Add a grant while another is active

A running Supervisor reloads its inventory before each task, so a newly enrolled grant is used without restart. Enrollment writes only the new grant and the inventory; existing grants keep their policy, journal and live status. Choose by the new grant's Issue and profiles:

| Situation | Operation | Version |
| --- | --- | --- |
| Another Issue, scope expressible with `setup` options | `setup --interactive` for that Issue, then `authorize --interactive` | 2.12.0 or later |
| Same Issue as an eligible grant | `authorize` refuses. Wait for expiry or task cap, or, if you choose to end it, revoke it manually with `grant-revoke`, then authorize; renew a retired grant with `grant-renew` | 2.12.0 or later |
| Named variants, artifacts, other advanced profiles, or before 2.12.0 | Write a private policy and use `grant-add` (direct enrollment) | `grant-add`: 2.2.0 or later. Named variants and artifacts: see below |

`grant-add` was introduced in 2.2.0, but the profile features a policy can use depend on the version. Named command variants (`command_variants`) and file artifacts are not in 2.4.0; the 2.5.0 source has both. Other versions between 2.2.0 and 2.12.0 have not been checked for this page, and no behavior is promised for them; check `agent-dispatcher --version` and that version's documentation before writing such a policy.

For another Issue, Owner actions are counted the same way for every path: commands run plus answers typed to approve.

| Path | Commands | Typed approvals | Total |
| --- | --- | --- | --- |
| Normal | 2 (`setup`, `authorize`) | 2 (`y`, `y`) | 4 |
| First `setup` rejected because the executable and an argument were one `--command-arg` | 3 (rejected `setup`, corrected `setup`, `authorize`) | 2 | 5 |

The rejection saves nothing and needs no approval. The number of approvals is two on both paths, the same as in 2.12.0; the command review added in 2.13.0 does not reduce it. After 2.13.0 each approval is the one character `y`: 2 characters in total, Enter excluded, where `save` and `authorize` were 13. `TestProjectSecondGrantWhileFirstActive` checks these counts and characters by calling the same setup, authorize and confirmation functions the CLI uses. It does not run the CLI process, a terminal, the App wrapper or remote preflight, and does not run 2.12.0. The 2.12.0 count is an inference from its documented two-step confirmation (`save`, then `authorize`), not a measurement.

Normal path:

```sh
agent-dispatcher setup --interactive --issue 43 --author 12345 --base main \
  --command-arg=/usr/bin/make --command-arg=validate
agent-dispatcher authorize --interactive --max-tasks 4 \
  --expires-at "$(date -u -d '+2 hours' +%Y-%m-%dT%H:%M:%SZ)"
```

Setup replaces the saved configuration, not the grants; to authorize the first Issue again later, run setup for it again. `authorize` refuses an eligible grant on the same Issue in 2.12.0 and later; the following guidance is added in 2.13.0. If the Issue already has an eligible grant, the setup confirmation says so before it asks. The authorize error names that grant, states that nothing was changed, and lists the options: wait for expiry or the task cap, set up another Issue, or, only if the Owner chooses to end the grant, revoke it manually. The `grant-revoke` command it shows quotes the state root as one shell argument; if the root contains control characters, the command is omitted and the grant ID and options remain. The Dispatcher never revokes a grant for you. This check is not relaxed.

With an advanced private policy:

```sh
agent-dispatcher grant-add --state ROOT --policy /private/next-policy.json
agent-dispatcher supervisor-status --state ROOT
```

`grant-add` has no preview or approval digest; running it is the approval. Before running it, review the owner-private policy file outside the workspace yourself: the same `repo`, `workspace`, `author_id` and `publisher_id` as the Supervisor, `issue`, a future `expires_at`, `max_tasks`, `after_comment_id` at least the latest existing comment on that Issue, `publish_scope`, and each profile's `argv` and `command_variants`. It refuses a different identity, a root without a free [active slot](#active-slots-and-retained-history) or STOP, and allocates a new `GRANT_ID`. It does not refuse an eligible grant on the same Issue. When two grants share one Issue, the coordinator must put the intended `grant_id` in each task: a grant admits only tasks naming its own ID and ignores the others. Task UUIDs and comment identities are deduplicated across all retained grants on the root, so a reused UUID is rejected rather than run twice. The Supervisor executes one task at a time across all grants, and an unresolved record in any grant blocks admission for all of them. Prefer one eligible grant per Issue unless the overlap is intentional.

### Automatic grants within approved totals

By default every grant needs its own Owner approval. Adding `--total-tasks` to `authorize` instead approves, once, a finite envelope on which the Supervisor issues further finite grants. Available after 2.14.0 (not yet released).

```sh
# 7 days, 20 tasks and 6 new work items in total; run setup for the Issue first.
agent-dispatcher authorize --interactive --total-tasks 20 --total-items 6 \
  --expires-at "$(date -u -d '+7 days' +%Y-%m-%dT%H:%M:%SZ)"
```

| Limit | Meaning |
| --- | --- |
| Scope | The configuration saved by `setup`: Issue, coordinator, branches, profiles, write paths and commands. Nothing in a task comment changes it |
| `--expires-at` | Absolute deadline. No grant outlives it |
| `--total-tasks` | Tasks reserved across all issued grants (1–1024) |
| `--total-items` | New work items registered across all issued grants. Required when the configuration delegates new work items |
| `--max-tasks` | Optional per-grant task cap (1–32). The default divides the total by the number of work-item refills, at most 32 |
| `--grant-duration` | Optional lifetime of each grant. By default a grant lasts until the deadline, which keeps its work items usable longest |

One approval issues at most 32 grants, including any that expire unused. Approval is refused when the totals cannot fit 32 grants at the chosen per-grant cap; expiry and work-item refills can use more than that minimum. Each unfinished grant also takes one of the root's 32 [active slots](#active-slots-and-retained-history). Grants retained from earlier work do not count against either limit.

A grant is issued at approval, and then when the latest issued grant expires, reaches its task cap or has no new work-item slot left. In the last case the earlier grant stays eligible for its existing items, so two grants can be eligible on the Issue: send new items to the newest grant and follow-ups to the grant that created the item. The coordinator reads each new grant ID from its live status comment, which is why `live_status` is required.

**Accounting.** Nothing keeps a running counter: usage comes from the retained journals. Each unit is *used* (reserved task, registered item), *held* by a grant that can still spend it, or *unissued*. Only unissued budget is allocated. A grant that reaches its task cap or expires returns what it did not spend; an expired grant is first closed permanently, so an earlier clock cannot make the same budget spendable twice. Each issuance is recorded before enrollment, under the inventory lock, and an interrupted one is completed with the same grant ID. If the very first grant of a new state root was interrupted, run `authorize` again. An unregistered `grant-<id>` directory still requires Owner review; an interruption no longer leaves one ([details](#active-slots-and-retained-history)).

**What continues is not transferred.** A new grant has its own `agent/<grant-id>/` namespace. It cannot advance PRs or branches of an ended grant; use `grant-renew --continue-pr` (below) if that work must continue, which is a separate approval outside these totals. Choose a per-grant cap large enough to finish the work items a grant starts.

**Stop and pause.** `summary` shows the state, deadline, used/held/unissued budget, why the last grant was issued, and what needs the Owner.

| State | Cause and next step |
| --- | --- |
| `OWNER_STOPPED` | `agent-dispatcher auto-stop --state ROOT`. Issued grants stay usable until their own limits; the command lists them with `grant-revoke` |
| `GRANT_REVOKED` | An issued grant was revoked or abandoned, including by `recover`. Review, then authorize again |
| `DEADLINE_REACHED`, `TASK_BUDGET_EXHAUSTED`, `WORK_ITEM_BUDGET_EXHAUSTED` | Authorize again for more |
| `APPROVAL_GRANT_LIMIT_REACHED` | This approval issued its 32 grants, or it was given by 2.15.0 and the root retains 32 grants. Authorize again for more |
| `ACTIVE_GRANT_LIMIT_REACHED` | All 32 active slots are in use. Issuance continues when a grant ends |
| `GRANT_CAPACITY_REACHED` | The root retains 8000 grants. History is not removed, so no more can be added to it |
| `SUPERVISOR_STOPPED`, `UNRESOLVED_HISTORY` | Paused. Follow [storage and recovery](#state-storage-and-recovery); nothing is cleared automatically |
| `CONFIGURATION_CHANGED` | Paused while the saved configuration is not the approved one. Restore it, or authorize again |
| `MANUAL_GRANT_ACTIVE` | Waits while a separately authorized grant on the Issue is eligible |

One state root holds one envelope. Authorizing a new one replaces it and discards its unissued budget; the preview says so. Grants already issued stay usable until their own limits, are not counted in the new totals, and revoking them does not stop the new envelope; the preview lists them. It still requires that no grant on the Issue is eligible. A manual `authorize` without `--total-tasks` is not counted in the totals.

**Owner actions.** Manual operation takes one `authorize` command and one `y` per grant: seven daily grants are 14 actions. The envelope takes 2 for the same period, however many grants are issued. These are counts of the confirmation flow, not a timing measurement.

**Compatibility.** The envelope is `auto.json` in the state root. Grant policies, journals and the inventory keep their formats. A version without automatic grants ignores the file: issued grants remain ordinary grants and nothing further is issued. Approvals given after 2.15.0 record their grant limit as `max_grants`, which 2.15.0 rejects as invalid; see [older versions](#active-slots-and-retained-history). Run `auto-stop` before a downgrade if it must not resume after upgrading again. After an upgrade, restart a running Supervisor before relying on issuance. Like the rest of the private state, the file is protected from other users, not from processes running as the same user.

### Optional startup and reattachment

To start the existing managed Supervisor automatically after Dev Container start or attachment, opt in once in the consumer's `devcontainer.json` container environment:

```json
"containerEnv": {
  "AGENT_DISPATCHER_AUTOSTART": "1",
  "AGENT_GITHUB_APP_STORAGE": "persistent"
}
```

Use the dedicated owner-private state mount and configured Dispatcher App described in this guide. The default root is `/var/lib/agentic-dev/dispatcher-state/supervisor`; for a custom root set `AGENT_DISPATCHER_STATE_ROOT` to the same absolute path used for setup/authorization. The Feature's `postStartCommand` and `postAttachCommand` call the built-in `supervisor-autostart` as the non-root remote user; without opt-in they do nothing. A separate consumer start hook is unnecessary. Opt-in does not create a grant or change its permissions. A successful `authorize` confirmation (interactive or with `--approve`) on the same root also requests startup; a running Supervisor accepts subsequent locally approved grants without restart. Without opt-in, start it explicitly with `agent-dispatcher supervisor-start --state ROOT --detach`, where `ROOT` is the same absolute root used for setup/authorization (the default root above unless customized).

The hook checks the mount, checkout and retained state, and uses the existing bounded detached startup/lock/handshake. Reattachment while the root is locked does not launch a second process. Clean EXITED state can restart without a new grant; expired or revoked grants remain retired. Missing mount, credential or other prerequisites are advisory startup diagnostics, not an IDE attachment failure. From Feature 2.11.1, an opted-in hook can recover stale ACTIVE after an interrupted container run only when the existing container and root locks are acquired, retained history is resolved and there is no owner STOP. It records the previous lifecycle in the existing recovery audit, then requests ordinary authenticated startup without changing grants or replaying work. STOP, STARTING/HALTED, unresolved history and lock conflicts still require explicit investigation; manual startup is unchanged. These are standard start/attach hooks, not a shutdown hook or host daemon. Native stop/rebuild behavior must be verified before claiming unattended normal restart.

For routine renewal of a resolved, retired grant without existing PR publication bindings (including a grant delegating new dynamic work items), use the local preview-and-approve operation. No policy copy, restart or remote access is required:

```sh
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16
# Review the scope, expiry, cap and approval_sha256 from the preview.
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16 --approve APPROVAL_SHA
```

The preview binds the entire proposed policy and source journal to the supervisor; it prints no command arguments, agent homes or credentials. Only the expiry, task cap and comment lower bound change. The default lower bound is the greatest locally retained comment identity on that route; an explicit `--after-comment-id` may raise it. The original grant must be expired, exhausted or explicitly revoked, with no unresolved effects. Approval rechecks the plan under the inventory lock, refuses identical policy enrollment and allocates a new grant ID. The old grant and history remain immutable. For dynamic work-item delegation, the preview also shows the delegated base, profiles, item cap and source namespace. The new grant retains these limits (the task cap must accommodate the item cap), starts with empty work-item registrations, and uses the new `GRANT_ID` in `agent/<grant-id>/<initial-task-uuid>`. Old branches, PR bindings, task UUIDs and journal entries are not transferred. Continuing an existing PR requires explicit selection and approval, as described below; other scope changes require separate authorization. Renewal needs a free active slot; the retired source does not take one. No automatic renewal, and no removal of retained history.

For a resolved, retired grant with existing work in progress, explicitly select the PRs to continue:

```sh
agent-dispatcher grant-renew --state ROOT --grant OLD_ID --expires-at RFC3339 --max-tasks 16 --continue-pr 123 --continue-pr 124
# Review the selected PRs, exact branches/base/profiles/HEADs and approval digest.
# Repeat the same command with --approve APPROVAL_SHA.
```

The selected PRs must be immutable approved existing bindings or durably bound bootstrap work items. The existing Dispatcher App verifies open same-repository PR and branch identity and exact current HEAD; where a published advance exists, its latest retained HEAD must match. Unbound bootstrap items are not imported. For a static PR with no published advance, the observed HEAD is included in approval. Selected bindings become exact static catalog entries in the new grant, with their original profiles and base. Unselected work items do not carry write authorization; the old namespace is not delegated. New dynamic items use the fresh namespace, within the combined catalog limits. The old journal stays unchanged. An eligible grant already authorizing a selected PR or branch prevents renewal. Remote verification runs outside the inventory lock; local retirement, history and candidate are checked again before enrollment. Preview and approval repeat the verification; changed proof requires fresh approval. This is not an atomic remote transaction; normal task admission and push leases still apply. No Supervisor restart or policy file editing is required.

For easier coordination, a new bounded persistent policy with `live_status: true` may explicitly set `publish_scope: true`. Its status comment then describes the approved HEAD/branch catalog, profile names/modes/effective timeout bounds, grant-budget mode and immutable PR publication scope in structured metadata, with a readable summary. Review these values as public-to-the-issue before authorizing. The new projection is scanned before status mutation on activation; command arguments, paths, credentials and prompts are not included. Existing grants remain unchanged; the default is off, independent of `publish_text`. Do not downgrade to an older executable after publishing scope-bearing comments on its route. The snapshot is advisory; exact local admission checks still decide each task.

Run `agent-dispatcher summary` to see the next action, then each relevant grant’s remaining task budget, profiles and expiry. Filled cells show tasks **left**. The fraction is exact, including when a large budget is scaled to ten cells. Other grants are counted by state. Recovery commands include the selected root and require separate action. This local snapshot does not poll GitHub or prove liveness.

Select the root with `--state ROOT`, then `AGENT_DISPATCHER_STATE_ROOT`, otherwise the standard root. Use `--plain` or `NO_COLOR=1` for plain text. Pipes and `TERM=dumb` also get plain text. `--details` adds the start commit and preservation steps after a permission denial. `summary --json` returns the same full JSON as `supervisor-status --state ROOT`, whose output is unchanged.

Local `supervisor-status` also includes per-grant `authorization_state`, `remaining_tasks`, and root `eligible_grants` and `next_action`. These distinguish expiry, revocation, exhausted budget, in-flight/unresolved evidence, STOP and connectivity wait without requiring inspection of policy bodies. A held/unavailable lock or ACTIVE snapshot does not prove liveness. A next action is guidance, not approval; review unresolved evidence before any recovery, never replay or reset it.

For local recovery, `supervisor-status` includes `recovery_advice` alongside `next_action`. It identifies the affected grant, exact journal digest and applicable command arguments, without dumping task/result text. A locked or unavailable root does not receive recovery commands. For an idle root with resolved history, explicitly run `agent-dispatcher supervisor-recover --state ROOT --detach` after reviewing the status to recover and request normal startup in one operation. The same explicit STOP recovery authority applies as for `supervisor-recover`; startup failure is reported separately and does not undo the recovery. For uncertain POST/push/status intents, the existing `supervisor-reconcile` performs readback through the configured App automatically; a known READY result requires separate explicit `supervisor-publish` while the grant is eligible. Unknown execution is not automatically abandoned or retried. A task stopped by a permission denial has the reason `REVIEW_PERMISSION_DENIAL` ([diagnosis](#diagnose-a-permission-denial)). Its only command is the reviewed `recover`, listed only when [guided recovery](#recover-from-a-permission-denial) would proceed; no revoke, abandon or recovery command is offered on its own. The journal digest is provided for the existing revoke/abandon decision if needed. Advice is a snapshot, not proof of liveness or permission; each command repeats its existing checks.

With `publish_scope: true`, live status also shows up to five recent admission rejections, newest comment first. Only the bound author's routable, durably rejected instructions are included: comment ID, valid task UUID if available, and fixed reason code. Newly disclosed projections are scanned before updating the existing status; no per-rejection comment is created. A rejected instruction has no reservation or launch. Do not edit or reuse it; correct the contract and submit a new UUID/comment only if still authorized and healthy. Unroutable envelopes, unrelated authors and integrity conflicts are not classified as ordinary correctable rejections. Old journals remain readable; do not downgrade after recording new reason codes or publishing the new projection.

A grant's expiry/revocation/exhaustion stops admission under that grant, not the supervisor. With no eligible grant, it checks local enrollment only. The finite grant count, task caps and deadlines bound authorization; they are not OS CPU/RSS/disk quotas.

`grant-revoke --state ROOT --grant ID` permanently stops that grant; `supervisor-stop --state ROOT` stops the supervisor and all admission. `supervisor-status` exposes authorization gates, lifecycle, lock and history metadata, not task text. An unresolved record blocks new admission across the root. In an explicitly authenticated App session in the configured workspace, `supervisor-reconcile --state ROOT --grant ID` reads back an existing status creation, result POST or PR advance intent only (the original worker, scanner and agent home are not required; the configured workspace and repository-scoped App read access are); `supervisor-publish` is a separate explicit action for an existing READY record under a still-active grant. Neither launches a worker or repeats a push. If readback cannot establish the outcome, preserve the evidence: after revocation and Owner review, `grant-abandon --state ROOT --grant ID --journal-sha256 HASH` records retirement of the exact journal with unknown effects, never erasing the task identities. `supervisor-recover --state ROOT` requires exclusive locks and no unacknowledged unresolved records; records prior lifecycle before clearing the root STOP latch and does not start a process.

The inventory, policies and journals are retained together. Missing, unregistered or inconsistent grant state blocks execution. One root has 32 active slots and keeps finished grants as history beyond them; it does not automatically archive/delete journals or worktrees. Do not replace the root to bypass replay or uncertainty. Retained historical state is evidence, not renewed authorization.

### Active slots and retained history

Applies after 2.15.0. Up to 2.15.0, one root holds 32 grants in total, finished ones included.

| Limit | Value | Counts |
| --- | --- | --- |
| Active slots | 32 | Grants that can still run, and grants with unresolved work |
| Retained grants | 8000 | Every grant ever enrolled. `inventory.json` is at most 1 MiB |

A grant frees its slot when it reaches its task cap, is revoked, expires, or is abandoned after review. Unresolved work keeps its slot, even after expiry or revocation, until the Owner resolves it. Nothing is moved or deleted: replay protection, budgets, unresolved history and artifact references still cover every retained grant. Disk use therefore grows with history; check it with `agent-dispatcher workspace`.

`summary` always shows both counts. `supervisor-status` has `active_grants`, `grant_slots_remaining` and `grant_capacity` (32) for the slots, and `retained_grants` and `retained_grant_capacity` for history. `grant_slots_remaining` counts free active slots only, so it no longer falls as history grows. `enrollable_grants` is how many grants can actually be added now: the free slots, but never more than the history can still take. With 7999 retained grants and no active one, 32 slots are free and 1 grant can be added; with 8000, none. `summary` adds a line when the history is the lower limit. The `authorize` and `grant-renew` previews show both values. They describe capacity only; STOP, unresolved work or damaged state can still prevent enrollment.

**Expiry is permanent.** The Supervisor, and every enrollment, writes a STOP marker into an expired grant before its slot or budget is used again. A clock that goes back does not revive it. The reverse also holds: if the clock is wrongly set forward, grants that expired by it stay ended after it is corrected. Authorize again.

**Refusal and interruption.** Capacity is checked before anything is written, for `grant-add`, `authorize`, `grant-renew` and automatic issuance. A new grant is built as `enroll-<id>`, recorded in the inventory, and then renamed to `grant-<id>`. Before the inventory write it does not exist: a leftover `enroll-<id>` grants nothing and blocks nothing. After it, the next command that reads the state under the lock finishes the rename. If a command reports `enrollment not confirmed`, the grant it names exists or may exist: check `summary` before repeating it.

**Failed `authorize --total-tasks`.** The error states which case applies. If the first grant certainly does not exist, the earlier automatic approval stays in force; without one, automatic grants stay off. If the grant is registered, or the inventory cannot be read back, the new approval stays in force and the earlier one does not return. The new approval has recorded the grant ID, so the grant counts against its totals and only that ID is ever completed. Nothing is issued while the inventory is unreadable. Check `summary`; use `auto-stop` to end further issuance and `grant-revoke` to end the grant. Once the grant is registered and eligible, repeating `authorize` is refused.

**Damaged state.** Missing or inconsistent state still blocks execution and enrollment. `summary` and `supervisor-status` now report it beside the intact grants, as `state_issues` with a fixed reason and the grant ID, with the next action `REVIEW_STATE_INTEGRITY`. `grant-revoke` and `supervisor-stop` keep working; neither needs the other grants to be intact. An unreadable `inventory.json` still prevents status, but not these two. Restore damaged files from your own backup; do not delete or edit history to clear the message.

**Lock contention.** Commands wait up to five seconds for the inventory lock. The Supervisor does not halt on contention: it admits nothing and tries again every second, and still reacts to STOP. If the lock stays held, `summary` shows `CHECK_INVENTORY_LOCK`; find the local dispatcher command that holds it. `supervisor-stop` does not need the lock. `grant-revoke` does.

**Repeated reads.** A running Supervisor keeps verified finished grants in memory, without results or profiles. It reads a grant in full at every start, while the grant is active, and whenever its directory, policy, journal, STOP or abandonment file changes in identity, owner, mode, size or time. Other commands always verify everything. Status and startup time therefore still grow with history. No timing has been measured for this change; the opt-in test `TestGrantHistoryScale` (`AGENT_DISPATCHER_SCALE=1`) reports it for 32 to 1024 grants.

**Migration.** None is needed; existing roots are read as they are. Restart a running Supervisor after the upgrade. An approval given by 2.15.0 keeps its original bound, 32 retained grants in total, and is not widened. Authorize again to continue past it.

**Older versions.** Versions up to 2.15.0 reject a root with more than 32 retained grants or an inventory over 64 KiB (`invalid supervisor inventory`), and 2.15.0 also rejects an approval with `max_grants`. They then neither run nor show status, but `supervisor-stop` still works. The history is not damaged. Use the newer version on that root again; do not remove grants, edit `inventory.json` or start a new root to make an older version run. Before a downgrade that must keep working, stop the Supervisor and check that `retained_grants` is at most 32 and that no `auto.json` with `max_grants` is present.

## State storage and recovery

Use the storage mode actually configured for the dedicated App; the example assumes persistent storage.

State must be on a trusted private filesystem outside the workspace. Persist it across rebuild only through an explicitly chosen storage location. Set the local policy `state_storage` to `volatile` (container-local, preserve before rebuild) or `persistent` (operator-provisioned dedicated mount); omission is legacy/unknown. This declaration is not a mount or rebuild proof. Do not place state in agent credential volumes. If persistence is wanted, explicitly mount a separate consumer-owned volume at a private state parent, prepare it with the remote UID and mode 0700, and choose a new state path below it; no automatic volume, migration, deletion or restart. Check the actual mount and verify retained journal after rebuild before claiming persistence.

For example, a consumer can add the following entry to its existing `mounts` array (not to the Toolkit Feature defaults):

```json
{"source":"agentic-dev-dispatcher-state-${devcontainerId}","target":"/var/lib/agentic-dev/dispatcher-state","type":"volume"}
```

After provisioning the mount, the operator verifies its ownership and mode (`0700`, remote UID), uses a fresh child path for `--state`, and sets `state_storage: "persistent"` in the private policy. The App storage mode is an independent choice. Verify the mount from the host; a path under `/var/lib/agentic-dev` alone is not evidence of persistence. Never mount over existing journals or move them implicitly.

### Inspect project storage

Run `agent-dispatcher workspace` with the same supervisor root as `summary` (optional `--state ROOT`, `--details`, `--plain` or `--json`). It uses the registered Git anchor and local supervisor history. It never requests cleanup or contacts Docker or GitHub. The execution lock is a momentary observation. Git locks protect registrations. Journal states distinguish retained publications from unresolved or abandoned work. None proves that deletion is safe.

Sizes are exclusive logical bytes per regular file path within the checkout and supervisor directory, excluding Git metadata, symlinks and unrecognized nested mounts. Task worktrees, stdout and file outputs, and top-level `.cache`, `.pytest_cache`, `.ruff_cache` and `.mypy_cache` directories are measured separately. Output presence does not verify a digest. Other Git registrations are listed without scanning (— / null). A concurrent change can invalidate the snapshot. Sibling setup files and host caches are outside these totals.

The default view starts with the checkout and state locations, sizes and rebuild conditions, plus the checkout's own Git status (a `locked` or `prunable` checkout stays visible), then groups managed worktrees, artifacts, caches and registration-only Git entries. Each group shows its count, the known bytes (summed as integers, then shown in KiB, MiB, …) and how many sizes are unknown; a known `0 B` is never merged with unknown. Usage, Git status and rebuild conditions are counted per value, so unresolved, abandoned, Git `locked` / `prunable` and rebuild warnings remain distinct, and the line count does not grow with the number of paths. `--details` lists every path with exact bytes (— when unmeasured) and its states. Both views honor `--plain`, `NO_COLOR` and redirection. `--json` output is unchanged by `--details` and contains no styling or guidance.

In 2.12.0, `workspace` always lists every path and has no `--details`. The grouped default view and `--details`, which keeps that per-path listing, are added in 2.13.0. `--json` output is the same in both versions.

A persistent declaration is intent. Check each path separately. `verify-remount` means a separate mount must be reused, `volatile` indicates memory storage, `at-risk` indicates the container root filesystem, and `unknown` lacks evidence. Linked checkouts also need the original Git metadata at compatible paths.

### Diagnose a permission denial

This section applies to denials that block admission. In a profile with [candidate verification](dispatcher-pilot.md#verify-each-candidate-before-adoption-opt-in), a denial whose effects are shown to be limited is completed with a result instead, and needs no diagnosis or recovery.

When the terminal event of the Claude Code CLI lists denied tool requests, the task is recorded as `UNCERTAIN` / `PERMISSION_DENIED`, even if the CLI exited with code 0. A nonzero exit is still classified as `CLAUDE_CLI_EXIT` and carries no denial evidence. A denial is neither a validation result nor proof that nothing ran before it. As for any unresolved record, admission stays blocked until the Owner resolves the history. On an idle root, `agent-dispatcher summary` shows the diagnosis beside the existing Owner decision, and `--details` adds the preservation steps. `summary --json` and `supervisor-status` carry the same fixed fields as `recovery_advice[].permission_denial` with the reason `REVIEW_PERMISSION_DENIAL`; `--details` does not change JSON.

**Denied requests.** The journal records the total and a count per fixed class: `READ` (Read, Glob, Grep), `EDIT` (Edit, Write and similar), `SHELL` (Bash), `WEB`, `MCP` and `UNKNOWN`. Classification uses the exact tool name; anything else is `UNKNOWN` and is never guessed from its input. The reason for a denial is neither recorded nor inferred. A declined Codex command stops stream parsing at the first denial, so it is recorded as a lower bound (`partial`). The journal also keeps the commit the task worktree started from. Tool names, tool input, commands, paths, diffs, file names and credentials are neither stored nor shown, and nothing is added to the GitHub status or result. Only a task completed under candidate verification publishes its counts per class and start commit in the result.

**Task worktree.** The worktree is inspected read-only whenever a snapshot is taken, and never while the lock is held. Git runs without optional locks: nothing is created, refreshed or removed. Only counts are shown, never file names or contents.

| State | Meaning |
| --- | --- |
| `CHANGES_RETAINED` | HEAD has commits the start commit lacks (`commits`), HEAD lacks commits of the start commit (`behind`), or staged, unstaged, untracked or unmerged (`unmerged`, from a conflicting merge, cherry-pick or rebase) files are present. A file changed both in the index and in the worktree counts in both; an unmerged path counts only as unmerged. |
| `NO_CHANGES` | `commits`, `behind`, `staged`, `unstaged`, `untracked` and `unmerged` are all known and zero. Ignored files are counted separately and are not changes. |
| `UNVERIFIABLE` | The directory is not a real checkout (a symlink, an empty directory, unreadable Git metadata, a timeout), or a count is unknown and no known count is non-zero. An unknown count is `null` in JSON and `?` in text, never `0`. This is never reported as unchanged. |
| `WORKSPACE_MISSING` | The expected worktree directory does not exist. |

A journal written before this evidence existed shows the tool classes as not recorded and the commit count as unknown, because the start commit is never inferred. Staged, unstaged and untracked counts are still shown.

**Preserve unverified changes.** When changes are retained, `summary --details` prints one `&&`-chained shell command made of existing Git and tar commands for the Owner to run. The Dispatcher never runs it, and it modifies neither the worktree, its index nor any ref. It creates a private (`0700`) temporary directory and writes only the artifacts for layers that hold something, and the display lists them:

- `index.patch`: the start commit to the index (`git diff --cached --binary`), so commits of HEAD and staged changes.
- `worktree.patch`: the index to the worktree (`git diff --binary`), so unstaged changes.
- `untracked.list` and `untracked.tar`: untracked files that are not ignored.
- `commits.bundle`: the commits of HEAD that the start commit lacks (`git bundle create START..HEAD`).

The index and the worktree are separate layers because one diff against the start commit loses a file staged with one content and edited back in the worktree (`MM`). The commands also fix the patch format (`--no-color`, `a/` and `b/` prefixes, `--unified=3`, `--no-renames`, `--no-ext-diff`, `--no-textconv`), so Git settings such as `diff.noprefix`, `color.diff=always` or `diff.context=0` do not change what `git apply` can restore. To restore, check out the start commit in a clean worktree, run `git apply --index index.patch`, then `git apply worktree.patch` (skip a zero-size patch), and extract `untracked.tar`; `git bundle verify` checks the bundle. The chain stops at the first failure, including `mktemp`, exits nonzero and prints `preserved in DIR` only after every step succeeded. A failed run can leave a partial directory in `TMPDIR`; do not use it. Use a durable location instead of `TMPDIR` if the container may be rebuilt.

`commits` counts the commits of HEAD that the start commit lacks, and only those are bundled. If HEAD sits behind the start commit (`behind` is positive), the display says that HEAD lacks those start commits and prints the HEAD id; a HEAD that only moved back has nothing to bundle, so no bundle is offered, and a diverged history bundles only HEAD's own commits. The patches still describe the index and worktree contents relative to the start commit. Without a usable start commit (an older record, or a commit this repository cannot relate to HEAD) the commit counts are unknown, the patches compare with `HEAD`, and commits made by the task cannot be told apart or bundled. Ignored files, `.git` and nested repositories are never preserved. If the index has unmerged paths, `summary` shows `unmerged`, states that manual review is required and prints no preservation command: a patch cannot represent a conflict, and the Dispatcher neither resolves it nor backs it up. Inspect and copy the worktree yourself before any cleanup. The files are not secret-scanned and are unverified, so review them before sharing.

The diagnosis resolves nothing. It is not success, and it never reruns or retries the task, stages, commits or pushes, widens permissions, updates a grant or carries anything over to another grant. Admission stays blocked, and the existing Owner decisions, including `grant-abandon` after revocation and the reviewed [`recover`](#recover-from-a-permission-denial), apply unchanged. To continue the work, review the preserved changes and submit a new task under a new authorization.

This diagnosis is not in the published 2.13.0. It reads journals written by earlier versions. An earlier executable's strict reader can reject a journal containing the new `permission_denial` record field. Do not delete or edit history to work around this; use the newer version on that root.

### Recover from a permission denial

After the diagnosis, one grant can be retired and the supervisor recovered in a single local interaction, so that other authorized work resumes:

```sh
agent-dispatcher recover [--state ROOT]
```

`ROOT` defaults to `AGENT_DISPATCHER_STATE_ROOT`, as for `summary`. The command is a reviewed shortcut for `grant-revoke`, `grant-abandon` and `supervisor-recover`. It adds no authority and no recovery rule of its own: each step is the existing operation with its existing checks.

**When it applies.** `summary` lists `recover` (and `recovery_advice[].commands` carries it) only when `recover` would proceed. All of these must hold: the root is idle and has no Owner STOP; exactly one grant has unresolved history; that grant's only unresolved item is a task recorded at the `EXECUTE` stage as `UNCERTAIN` / `PERMISSION_DENIED` (no unresolved status or publication intent, no `READY` result); retiring that task as unknown leaves the retained history consistent; and the task worktree is `NO_CHANGES`. A missing worktree (`WORKSPACE_MISSING`) does not qualify: it cannot show that nothing was left in it. Otherwise `recover` prints why, changes nothing and exits nonzero. When the worktree is `CHANGES_RETAINED` (including unmerged paths), it prints the diagnosis and stops at the preservation guidance (`summary --details`). When it is `WORKSPACE_MISSING` or `UNVERIFIABLE`, it prints the diagnosis and stops at the instruction to check the worktree yourself and not to recreate it. `summary` lists no `recover` in any of these cases. The manual steps below remain the route for every case `recover` does not cover.

**What the Owner reviews.** The target grant, Issue and task; the denied request classes and the worktree counts from the diagnosis; that the effects of the task are unknown; the unused tasks of the grant that are forfeited because the grant is revoked for good; the other eligible grants that would resume, with Issue, tasks left and expiry (or that none would, so the supervisor is not started); and the ordered steps. The prompt is `Proceed? [y/N]`. Only `y` or `yes` approves; Enter, end of input or any other answer cancels without changing anything. Terminal input and output are required, so piped input cannot approve. No grant ID or journal digest is typed: they are bound internally to what was reviewed.

**What it does.** After approval it takes the container, root and grant locks that `grant-abandon` and `supervisor-recover` use, re-reads the state and repeats the same decision. This is the one place the worktree is inspected while the locks are held, under the same 30-second bound. It proceeds only if what the Owner reviewed is unchanged: the journal and denial evidence, the worktree counts and HEAD, the lifecycle and the grants that would resume. A difference, an Owner STOP, a held lock, a second unresolved grant or a run that was overtaken by another `recover` cancels with `nothing was changed`. It then runs, in order: revoke the grant (`grant-revoke`), retire its task as unknown (`grant-abandon`), recover the supervisor (`supervisor-recover`), and, only when another grant is eligible, request the detached startup (`supervisor-start --detach`, which is also what `supervisor-recover --detach` requests). The steps share one hold of the locks instead of running as separate commands because explicit `supervisor-recover` clears an Owner STOP. Guided recovery never does: it refuses a STOP, and it reads the STOP again immediately before each step that changes state (revoke, retire, recover and start). A STOP that appears after the review stops that step and every step after it, and stays in place; the steps already completed are reported, not undone. A STOP set while a step is running lets that step end, and the next one does not begin. Its `recovery-*.json` audit record carries `"guided": true` beside the previous lifecycle.

**What stays.** The journal is not rewritten, and its task identities and the worktree are kept as they were. The denied task is retired as unknown (`ABANDONED_UNKNOWN`), never ignored, and it is never rerun: its identity stays reserved, so the same task posted again, even to another grant, is still refused. Nothing is retried, authorized, renewed, widened or carried over to another grant, and abandonment happens only after an explicit `y`.

**If a step fails.** The command prints the steps that completed, the step that failed and the next command, and exits nonzero. It never rolls back or retries. After a failed revoke or retire, run `recover` again; a grant that is already revoked is accepted. When a step did not run because an Owner STOP appeared, the report adds that the STOP was kept. When the start was requested, returned an error and a STOP is present, the report instead says the start was attempted and its success is not confirmed; it does not attribute the error to the STOP. `recover` then refuses while the STOP is set, so review why it was set and finish with the existing commands for what is left (`grant-revoke`, `grant-abandon`, then `supervisor-recover`). `supervisor-recover` is the only one of them that clears the STOP; when only the recovery or the start is left, `supervisor-recover --state ROOT --detach` does both. After a failed recovery, review `summary`, then run `supervisor-recover --state ROOT --detach`, which also clears an Owner STOP. After a failed start, run `supervisor-start --state ROOT --detach`; the recovery stays done.

**Operations.** Both routes start from `summary`.

| | Manual route | `recover` |
| --- | --- | --- |
| Commands after the diagnosis | 3 changing commands: `grant-revoke`, `grant-abandon`, `supervisor-recover --detach` | 1 command |
| Values copied by hand | 2: the grant ID and the journal digest (from `summary --json`) | 0 |
| Confirmation | none per command | 1 answer, after seeing target, effects and what resumes |
| Locks and checks | taken separately by each command | one hold; the review is checked again under it |
| Owner STOP | cleared by `supervisor-recover` | never cleared |

This is not in the published 2.13.0. It adds no journal or policy field. The only new durable detail is the `guided` flag in the recovery audit, so an older executable reads the resulting root as it reads one recovered by hand.

### Restart and reconciliation

Detached start requires a positive polling window (maximum 24h); expiry and task cap still apply. A previously stopped, expired, exhausted or unresolved session cannot be detached-started. Reconciliation of pending/uncertain work remains a foreground Owner-review operation; do not reset journals. A clean idle session may be started again explicitly while the same immutable policy remains valid. A prior STARTING, ACTIVE or HALTED snapshot (including an abrupt container exit with a stale snapshot) is not proof of clean shutdown; detached restart is refused. Inspect and reconcile explicitly in foreground when appropriate, then establish a fresh bounded policy for another detached session. Do not edit or reset retained lifecycle evidence.

## Detached startup and exclusion

This section covers detached startup of a legacy bounded session (`start --detach`). Detached startup uses a separate Linux session and requires successful preflight (exclusive lock, valid policy, no unresolved work, scoped App identity and optional live status) plus acknowledgement from the initiating process before admitting work. Failed or ambiguous startup never authorizes a task; owned subprocess cleanup is attempted, but descendant termination is not guaranteed. A detached bounded session remains limited by its policy expiry, polling window and task cap; it does not become a resident supervisor and adds no systemd, cron, PID-based cancellation, Docker socket or automatic restart. The opt-in [managed supervisor](#managed-supervisor-feature-220) is a separate, explicitly initialized mechanism; it installs no service manager, and its start/attach hooks act only after [explicit opt-in](#optional-startup-and-reattachment).

In addition to the state lock, a fixed private `/tmp/agent-dispatcher-<effective-uid>/lock` excludes concurrent Dispatcher runs across different state directories for the same UID in the same container filesystem. Never delete this lock during execution. Separate UIDs or separate `/tmp` mounts are outside this exclusion; the consumer must use a single unprivileged dispatcher identity. Use a container init that reaps orphaned processes.

## Inspect and terminal evidence

`inspect` exposes the last detached lifecycle metadata (STARTING/ACTIVE/EXITED/HALTED) and state/container lock probes, policy/journal counts, declared storage (persistence unverified), cumulative launch intents, observed adapter returns, command exit counts, execution deadline failures and measured adapter wall time.

Unknown launch/exit evidence is separate; legacy records remain unknown. Terminal detached metadata includes Linux Dispatcher-process-only CPU time and peak RSS when available, not worker tree resources. `remaining_worker_processes` is null (unverified); an idle lock and terminal snapshot are not proof of absence of escaped descendants. `policy_active` describes the STOP/expiry gate, not readiness to admit another task; inspect `task_limit_reached`, lifecycle and locks separately. This metadata is not proof of current process liveness, especially after abrupt container exit.

No raw stdout/stderr log is retained; wrapper output is discarded in detached mode and journal remains the durable execution evidence. Failed preflight has a generic startup error; use foreground start for diagnosis. The explicit startup handshake confirms preflight/acknowledgement, not indefinite liveness. Do not retry an ambiguous acknowledgement blindly; inspect first. The current STOP latch is permanent for a session and is checked by the running worker. No PID-based signal command is exposed.

Unclean exit or unresolved effects require explicit recovery, including with opt-in lifecycle startup. Full worker-tree resource measurement and remote cancellation are not implemented. Verify the installed Feature and actual state mount in the consumer before adoption.

## Observed bounded sessions

Set `live_status: true` only for a bounded worktree session (the catalog example enables it). The private journal binds a random session ID and the one mutable bot-authored `agent-dispatch-status/v2` comment. Creation is reserved before POST; lost responses are reconciled by GET, never a second POST. The status comment is separate from immutable task/results and renders a phase icon, progress table, links and next action with hidden metadata. It contains phase, session/policy identity, heartbeat, last successful queue poll, candidate count at that poll (not validated queue size), active task/SHA where available, counts and last published result comment; no prompt, command or report content. Transitions update the same comment; heartbeat every five minutes while running, including long tasks. The last successful poll may be old while a task runs. Treat a heartbeat older than ten minutes as stale/unknown, never proof of liveness or success. STOP/expiry may send one final metadata-only status update; no new task authority. Status failures block further admission (see the narrow managed read-recovery case below); an interrupted reservation remains uncertain, a completed result already saved locally remains recoverable under the existing journal rules. A crash may leave stale status. Before editing, verify the bound comment; conflicting/missing or ambiguous creation stops rather than recreating it. No remote cancellation; bounded sessions are never started automatically.

Idle polls reconcile immutable task/result history before admitting work. Polling backs off to limit idle load. In the managed supervisor, an explicitly classified pre-reservation GET deadline or an IDLE/already PUBLISHED status pre-PATCH GET deadline pauses admission and retries reads with exponential backoff capped at five minutes, using the same process, locks and retained grants. Local `supervisor-status` exposes `lifecycle.read_recovery` while waiting; remote status may become stale. A fresh queue snapshot, retained history and bound status identity must pass before work can resume. STOP, expiry, revocation and local integrity checks remain authoritative. If a retiring grant's final status GET times out before any PATCH and without an earlier unresolved status failure, leave its remote status stale, record failed final telemetry locally, and keep other grants eligible; do not retry the final write. Other poll failures retain bounded retry or halt; legacy sessions retain their three-failure limit. Unknown mutation/worker effects, malformed responses and identity conflicts are not automatically recovered. No retry of uncertain execution or result POST. Measure actual API token churn and idle/active resource use before continuous consumer adoption.

Each GET wrapper call has one retry after one second for `DEADLINE`, `CLI_EXIT` or `PROCESS_UNCERTAIN`. Only a classified GET `DEADLINE` enters the extended read recovery above. A GET `CLI_EXIT`, including exit code 1, establishes neither an HTTP status nor a transient outage: after that single retry, a failed queue poll or task re-read counts toward the existing limit of three consecutive failures (shared with local inventory read failures), and a failed IDLE status GET before an update halts at once.

From 2.13.0, when the managed supervisor halts, local `supervisor-status` (and `summary --json`) records `lifecycle.halt_cause` in fixed codes only: the `stage` that ended the run (for example `POLL`, `TASK_FETCH`, `STATUS_READ` before a status PATCH, `STATUS_WRITE`, `STATUS_IDENTITY`, `INVENTORY`, `HISTORY`, `TASK`, `STARTUP`; later source revisions add `ADMISSION` for publication admission before reservation and `CYCLE` for any other grant-cycle failure, and a version that does not know them rejects that lifecycle record), a `reason` (a transport reason such as `CLI_EXIT` or `DEADLINE`, or a fixed code such as `FAILED`), and, where known, `method`, `exit_code` and the live-status `status_phase`. The cause comes from the error that ended the run. A failure already recovered by a retry, or final status telemetry during shutdown, never replaces it. `UNCLASSIFIED` with `UNKNOWN` marks an error that could not be attributed. A HALTED lifecycle recorded by an earlier version has no `halt_cause`; do not infer its cause from older history or from `last_failure`. The latest transport failure is kept separately as `lifecycle.transport.last_failure` (also in 2.12.0) with `last_failure_at` (added in 2.13.0); it may have been retried successfully. `halt_review` is a fixed check code (for example `CHECK_GITHUB_READ`, `CHECK_LIVE_STATUS`, `CHECK_LOCAL_STATE`, `CAUSE_NOT_RECORDED`), and `summary` shows the cause, the check and the last remote failure beside the existing next action. No stderr, URL, argument, credential or task text is recorded, and nothing is added to GitHub comments. A clean exit records no cause. `supervisor-recover` keeps the previous cause in its recovery audit and removes it from the current lifecycle. The cause is diagnostic only; retry, authorization, STOP, expiry, reservation, execution, publication and automatic recovery are unchanged.

Existing history stays readable and is kept as is. After 2.13.0 records these diagnostics, an earlier version's strict reader can reject the lifecycle. Do not delete or edit history to work around this; use 2.13.0 or later on that root.

Task deadlines also apply to status updates, including time spent waiting for another update.
