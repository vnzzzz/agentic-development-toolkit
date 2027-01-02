# Claude CLI worker pilot

[日本語](worker.ja.md)

A trusted host reads GitHub Issues, runs Claude Code in a dedicated Dev Container image and verifies a fresh copy of the candidate in a separate container. The host alone publishes. One pass exits after processing the available requests. There is no daemon, Dispatcher enrollment or migration.

## Set up once

Use a trusted test repository with main as its default branch. Follow the [security boundary](../SECURITY.md#host-worker-pilot). Require PRs, independent checks and Owner acceptance. Audit automation triggered by pushes, PRs and comments before enabling writes. Never run both workers for one request.

1. On a non-root macOS or Linux host install Python 3.10+, Git, gh, Gitleaks v8 with the stdin command, and local Docker. Use a trusted absolute PATH. Set DOCKER_HOST to the local Unix socket if required. The worker uses a clean Docker configuration.
2. Prebuild a dedicated, credential-free Dev Container image with Claude Code, dependencies and an independent test command. Pin its local image ID. The image must support the host numeric UID, a read-only root and a source directory at /work without Git metadata. Keep the verification entry point and its checks outside the allowed change scope. Repository lifecycle scripts and Feature mounts are not run by the host.
3. Use a dedicated internal Docker network with only a trusted HTTPS proxy permitting required Claude traffic. Deny access to host services, metadata, production and other projects. Docker's internal flag alone does not enforce this policy. Do not place credentials in the proxy URL.
4. Use a private directory (mode 0700) outside checkouts for one repository on one machine. Put config.json there. Replace the example values, including the UTC lower bound for new requests, numeric author ID and actual image ID.

```json
{
  "repo": "example/project",
  "author": 123,
  "since": "2027-01-02T12:00:00Z",
  "bot": "example-worker[bot]",
  "image": "sha256:<64 lowercase hex characters>",
  "network": "worker-internal",
  "proxy": "http://egress:3128",
  "paths": ["src", "tests"],
  "verify": ["/opt/check"],
  "checks": ["unit"]
}
```

The host supplies WORKER_GITHUB_TOKEN, a short-lived, single-repository installation token, and CLAUDE_CODE_OAUTH_TOKEN from the official Claude setup-token flow. Supply fresh values from a trusted launcher when needed. Never put them in the policy or checkout. Use Contents and Issues read access for local trials. Publishing also needs Contents, Pull requests and Issues write and Checks read. Give no administration, workflow-edit or main bypass permissions.

## Request work

Record decisions and acceptance criteria on the Issue. Start one task with a new, standalone comment by the configured account. Include all implementation instructions in this comment. Other discussion is not included in the prompt.

```text
/implement
Fix the empty-input case and add a regression test.
```

From the Toolkit checkout run a pass on the host. The first form spends Claude usage and saves verified work locally. GitHub writes require the second form, which also publishes previously verified work under the same policy.

```sh
python3 -B scripts/worker.py "$WORKER_DIR"
python3 -B scripts/worker.py "$WORKER_DIR" --publish
```

After a controlled trial, an OS timer can invoke the chosen form. The lock excludes overlapping passes. Use one request per Issue. A changed request or policy cannot replace an existing task. Close the Issue to prevent future publication or create STOP in the private directory to stop all tasks. A stop cannot undo an operation already sent.

## Results and recovery

- A separate offline checkout runs the verification command. Failure output goes back to the same Claude session. Only regular UTF-8 files under the configured paths are eligible. Dot paths are excluded. Gitleaks scans changed content. Review the output scope carefully.
- The host writes to worker/issue-N. A later pass can fix matching failed GitHub Actions check runs on the exact PR head. The CLI gets check names, not raw CI logs. The overall limit is three Claude invocations per Issue, up to 30 minutes per container. The worker never merges.
- No progress heartbeat is required. The PR records success of local verification. Held tasks get one best-effort notice in publishing mode, after processing the queue. The host log reports local status. An exit code alone does not establish success.
- Keep the per-Issue directory containing work, session, trusted Git data and task.json private. A later pass reconciles uncertain push, PR and notification results without repeating them. For an interrupted run, inspect remaining containers, uncommitted files, remote ref and PR before continuing manually. Do not discard state or blindly resubmit. A lost host volume needs separate backup.
- Run make worker-check for offline tests and make worker-container-check for the Docker boundary test. They do not exercise a real Claude account, production access or GitHub mutation. Verify these boundaries on synthetic work before adopting the worker.
