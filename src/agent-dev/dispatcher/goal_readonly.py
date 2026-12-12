"""One explicitly approved, read-only Claude Goal in the existing DevContainer.

Trusted agent and workspace only; CLI permissions are not an OS sandbox.
No queue loop, shell tools, raw transcript publication, or automatic retry.
"""
import argparse
import hashlib
import json
import os
import sqlite3
import subprocess
import sys
from pathlib import Path

from inspect_task import MARKER, inspect_record, unique_object
from journal import JournalError, finish, reserve
from owner_control import directory, stopped, write_once
from process_runner import run_process
from result_publisher import gh_json, verify_publisher, PublishError
from smoke_pilot import smoke_environment, ENV_KEYS, utc_now

PROFILE = "goal-readonly"
MAX_TURNS = 6
MAX_SECONDS = 120
MAX_RESULT_BYTES = 16384


def goal_argv(executable, condition):
    return [str(executable), "--print", "--permission-mode", "dontAsk",
            "--tools", "Read", "--allowedTools", "Read", "--strict-mcp-config",
            "--max-turns", str(MAX_TURNS), "--output-format", "stream-json",
            "--verbose", "/goal " + condition]


def classify(process):
    if process.status != "EXITED":
        return process.status, None
    try:
        events = [json.loads(line, object_pairs_hook=unique_object)
                  for line in process.stdout.splitlines() if line.strip()]
        if not events or not all(isinstance(event, dict) for event in events):
            return "INVALID_RESULT", None
        results = [event for event in events if event.get("type") == "result"]
        if len(results) != 1 or events[-1] is not results[0]:
            return "INVALID_RESULT", None
        terminal = results[0]
        turns, result = terminal.get("num_turns"), terminal.get("result")
        if (terminal.get("subtype") != "success" or terminal.get("is_error") is not False
                or type(turns) is not int or not 1 <= turns <= MAX_TURNS
                or not isinstance(result, str) or not result.strip()
                or terminal.get("permission_denials")):
            return "INVALID_RESULT", None
        data = result.encode("utf-8")
        if len(data) > MAX_RESULT_BYTES:
            return "RESULT_LIMIT", None
    except (ValueError, TypeError, RecursionError):
        return "INVALID_RESULT", None
    # A successful CLI exit is not evidence of independent goal acceptance.
    return "GOAL_CLI_OK", {"num_turns": turns, "result": result}


def git_read(workspace, *args):
    return subprocess.run(["git", "-C", str(workspace), *args], check=True,
                          capture_output=True, timeout=20).stdout


def workspace_state(workspace, report):
    workspace = Path(workspace)
    if not workspace.is_absolute() or workspace.resolve(strict=True) != workspace:
        raise ValueError("absolute trusted workspace required")
    root = Path(os.fsdecode(git_read(workspace, "rev-parse", "--show-toplevel").rstrip(b"\n")))
    if root != workspace:
        raise ValueError("workspace must be repository root")
    origin = git_read(workspace, "remote", "get-url", "origin").decode().strip()
    repo = report["repo"]
    allowed = {prefix + repo + suffix for prefix in
               ("https://github.com/", "git@github.com:", "ssh://git@github.com/")
               for suffix in ("", ".git")}
    if origin not in allowed:
        raise ValueError("workspace origin mismatch")
    head = git_read(workspace, "rev-parse", "HEAD").decode().strip()
    if head != report["base_sha"]:
        raise ValueError("workspace base mismatch")
    # Compare tracked changes and untracked path names before/after. This does
    # not measure ignored files or existing untracked contents.
    status = git_read(workspace, "status", "--porcelain=v1", "-z", "--untracked-files=all")
    diff = git_read(workspace, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
    staged = git_read(workspace, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
    return tuple(hashlib.sha256(data).hexdigest() for data in (status, diff, staged))


def execute_goal(comment, *, expectations, approved_sha256, db, executable,
                 workspace, env, control_dir, clock=utc_now, queue_stopped=lambda: False):
    report = inspect_record(comment, **expectations, profiles=[PROFILE], now=clock())
    task = json.loads(comment["body"][len(MARKER):], object_pairs_hook=unique_object)
    condition = task["prompt"]
    if (report["agent"] != "claude" or report["timeout_seconds"] > MAX_SECONDS
            or len(condition) > 4000 or "\x00" in condition or condition.lstrip().startswith("/")):
        raise ValueError("invalid read-only Goal task")
    if not Path(executable).is_absolute() or not Path(executable).is_file():
        raise ValueError("trusted CLI executable required")
    if not isinstance(env, dict) or set(env) - set(ENV_KEYS):
        raise ValueError("unexpected environment key")
    control_dir = directory(control_dir)
    root = Path(workspace).resolve(strict=True)
    if control_dir.is_relative_to(root) or Path(db).resolve(strict=True).is_relative_to(root):
        raise ValueError("journal and control directory must be outside workspace")

    def stop_requested():
        return queue_stopped() or stopped(control_dir, task_id=report["task_id"],
                       approval_sha256=report["approval_sha256"], clock=clock)

    if stop_requested():
        raise JournalError("owner control denied", code="OWNER_CONTROL_REJECTED")
    if os.path.lexists(control_dir / "result.json"):
        raise JournalError("result already exists")
    before = workspace_state(workspace, report)
    reserve(db, report, approved_sha256=approved_sha256, now=clock())
    process = run_process(goal_argv(executable, condition), cwd=workspace, env=env,
                          prompt=b"", timeout_seconds=report["timeout_seconds"],
                          output_limit=4 * 1024 * 1024, stop_requested=stop_requested)
    outcome, result = classify(process)
    if stop_requested():
        outcome, result = "OWNER_STOP", None
    if outcome == "GOAL_CLI_OK":
        try:
            unchanged = workspace_state(workspace, report) == before
        except (OSError, subprocess.SubprocessError, ValueError):
            unchanged = False
        if not unchanged:
            outcome, result = "WORKSPACE_DRIFT", None
    if stop_requested():
        outcome, result = "OWNER_STOP", None
    summary = {"task_id": report["task_id"], "approval_sha256": report["approval_sha256"],
               "outcome": outcome}
    if result is not None:
        payload = json.dumps({"version": 1, "task_id": report["task_id"],
                              "task_sha256": report["task_sha256"],
                              "approval_sha256": report["approval_sha256"], **result},
                             sort_keys=True, ensure_ascii=True).encode("utf-8")
        # Final text only, private local storage; no stream or text sent to GitHub.
        write_once(control_dir / "result.json", payload)
        summary["result_sha256"] = hashlib.sha256(payload).hexdigest()
        summary["num_turns"] = result["num_turns"]
    state = ("COMPLETED" if outcome == "GOAL_CLI_OK" else
             "FAILED" if outcome == "START_FAILED" else "UNCERTAIN")
    finish(db, task_id=report["task_id"], task_sha256=report["task_sha256"],
           state=state, outcome=outcome, now=clock())
    return {**summary, "state": state}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("journal", "workspace", "control-dir", "claude"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("repo", "queue-repo", "base-sha", "approved-sha256"):
        parser.add_argument("--" + name, required=True)
    for name in ("queue-issue", "comment-id", "author-id", "publisher-id"):
        parser.add_argument("--" + name, type=int, required=True)
    args = parser.parse_args()
    try:
        os.umask(0o077)
        if min(args.queue_issue, args.comment_id, args.author_id, args.publisher_id) < 1:
            raise ValueError("invalid local expectations")
        verify_publisher(args.publisher_id, args.queue_repo)
        comment = gh_json("--method", "GET",
                          f"repos/{args.queue_repo}/issues/comments/{args.comment_id}")
        summary = execute_goal(comment, expectations=dict(repo=args.repo,
            queue_repo=args.queue_repo, queue_issue=args.queue_issue,
            comment_id=args.comment_id, author_id=args.author_id, base_sha=args.base_sha),
            approved_sha256=args.approved_sha256, db=args.journal, executable=args.claude,
            workspace=args.workspace, env=smoke_environment(os.environ),
            control_dir=args.control_dir)
        print(json.dumps(summary, sort_keys=True))
        return 0 if summary["outcome"] == "GOAL_CLI_OK" else 1
    except JournalError as exc:
        print(exc.code, file=sys.stderr)
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError,
            RecursionError, sqlite3.Error, PublishError, RuntimeError):
        print("GOAL_REJECTED_OR_UNCERTAIN", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
