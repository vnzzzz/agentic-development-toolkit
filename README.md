# Agentic Development Toolkit

[日本語](README.ja.md)

The Toolkit enables Owner-led, conversation-first development with ChatGPT, GitHub and local agents. See the [governing development purpose and principles](docs/development-purpose.md). The `agent-dev` Dev Container Feature provides the shared development environment.

`agent-dev` installs and configures Claude Code / Codex CLI, GitHub CLI, [vnzzzz/agent-skills](https://github.com/vnzzzz/agent-skills), GitHub App authentication commands, and related tooling in a shared Dev Container setup. Project-specific runtimes, dependencies, and service configuration remain in each consumer project.

## Use in a project

Add `agent-dev` to `features` in `.devcontainer/devcontainer.json`.

```json
{
  "image": "mcr.microsoft.com/devcontainers/base:bookworm",
  "features": {
    "ghcr.io/vnzzzz/agentic-development-toolkit/agent-dev:2": {}
  },
  "remoteUser": "vscode"
}
```

To pin the Feature version and digest, also commit `.devcontainer-lock.json`. See [Shared Dev Container Feature](docs/dev-container-feature.md) for the installed components and versioning policy.

## Separate GitHub identities by agent

GitHub writes from Claude Code or Codex can use dedicated GitHub Apps instead of a personal account. `agent-github-auth` aligns the GitHub actor and the Git commit Author / Committer with the same App bot.

See [GitHub App authentication for agents](docs/github-agent-identity.md) for configuration, permissions, credentials, and Ruleset guidance.

## Optional delegated development

The [Claude CLI worker pilot](docs/worker.md) runs on a trusted host with a dedicated Dev Container image. It is opt-in and independent of the Feature and Dispatcher.

The Dispatcher is an optional workflow for bounded, locally authorized agent tasks. Installing the Feature does not enable delegation or start a daemon. For routine managed use, start with [reusable project setup and authorization](docs/dispatcher-lifecycle.md#reusable-project-setup-and-authorization) and optional automatic startup. The [operations guide](docs/dispatcher-lifecycle.md) also covers manual sessions and recovery; see the [Dispatcher reference](docs/dispatcher-pilot.md) for policy and task/result formats.

## Documentation

- Installed components, versioning policy, updates, and releases: [docs/dev-container-feature.md](docs/dev-container-feature.md)
- Separate GitHub identities for agents with GitHub Apps: [docs/github-agent-identity.md](docs/github-agent-identity.md)
- Credentials and security boundaries: [SECURITY.md](SECURITY.md)
- Rules for changing this repository: [AGENTS.md](AGENTS.md)
