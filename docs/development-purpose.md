# Development purpose and principles

[日本語](development-purpose.ja.md)

**Purpose: enable Owner-led, conversation-first development with ChatGPT as a development partner, GitHub as the durable source of truth, and local agents as collaborators.** This is the governing product objective, not a requirement to use one particular implementation.

- **Owner sovereignty.** The Owner sets goals, priorities and decisions, and can directly design, inspect or change code, documents and local data, or work with Claude/Codex. ChatGPT is the usual interface, not an exclusive gateway.
- **Development partnership.** ChatGPT understands the project, discusses and designs with the Owner, implements when practical, delegates when useful, reviews evidence, and drives coherent work through acceptance. Routine authorized work should not require manual prompt/result relay, per-task setup or repeated approval.
- **GitHub as SSOT.** Versioned code and documentation define the durable project state; Issues, PRs and CI record decisions, work and evidence. Chat history is not the sole record. Agent collaboration through GitHub is human-readable by default, with strict machine metadata subordinate to the visible technical content.
- **Agent integration.** Keep task authorization, cancellation and evidence independent of the agent interface. Use the existing CLI for local work and GitHub for asynchronous handoffs. A connected account, session or tool approval alone cannot authorize a delegated task. Before adding an adapter or replacing the Dispatcher, compare the same task and revision on both paths. Record Owner interventions, elapsed time, cost and what happens after cancellation or interruption. Adopt the simpler path that preserves the agreed controls.
- **Fluid participation.** Before continuing, reconcile actual GitHub state, exact commits and available local evidence with the plan. Preserve Owner edits and uncommitted work; never silently overwrite, infer unseen local changes, or treat old instructions as current authority.
- **Invisible infrastructure.** Dispatcher, CLI, policy and journals are supporting mechanisms. Keep manual development usable, delegation opt-in and locally bounded, and setup, status, recovery and routine operation simple. Avoid extra services, queues, branches, issues or notifications without demonstrated benefit.
- **Security and quality.** Autonomy stays inside explicit authorization; retain Owner approval gates, least privilege, reliable evidence and independent verification. A completed invocation is not acceptance.

## Design and acceptance test

Judge changes by whether they make the complete development journey easier, not merely whether a protocol or feature works. The Owner can discuss a goal with ChatGPT, optionally participate directly, and return to delegation without tedious handoffs. Agents reconcile state, implement, validate, review and revise through a coherent Issue/PR, with readable progress, evidence, blockers and next actions. Uncertain effects are preserved, not retried blindly. The Owner is asked only for meaningful decisions, permissions or unavailable evidence.

Keep documentation concise: one authoritative location per contract, links instead of repeated rules, and current actionable information instead of accumulated history. Read supporting documents only as needed.

Implementation details: [Dispatcher](dispatcher-pilot.md), [acceptance](dispatcher-acceptance.md), [security](../SECURITY.md).
