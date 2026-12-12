"""Manual, fixed-prompt smoke pilot. Not an unattended agent dispatcher.

Use only in a separate non-sensitive test environment, with a trusted
installed Claude CLI and its own authentication. No real-data task tools,
GitHub writes, arbitrary remote prompts, or automatic retry.
"""
import argparse
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

from claude_smoke import classify_smoke, smoke_argv
from inspect_task import MARKER, fetch_comment, inspect_record, unique_object
from journal import JournalError, finish, initialize, reserve, status
from process_runner import run_process
from owner_control import stopped

PROMPT = "Reply with exactly DISPATCH_SMOKE_OK and nothing else."
PROFILE = "smoke-no-tools"
ENV_KEYS = ("HOME", "PATH", "CLAUDE_CONFIG_DIR", "LANG", "LC_ALL", "USER", "LOGNAME")


def utc_now():
    return datetime.now(timezone.utc)


def smoke_environment(source):
    # No ambient GitHub, database, provider, or API key environment variables.
    # Files accessible to the same OS user are NOT isolated by this filter.
    return {key: source[key] for key in ENV_KEYS if key in source}


def execute_smoke(comment, *, expectations, approved_sha256, db, executable,
                  env, clock=utc_now, control_dir=None):
    report = inspect_record(comment, **expectations, profiles=[PROFILE], now=clock())
    task = json.loads(comment["body"][len(MARKER):], object_pairs_hook=unique_object)
    if (report["agent"] != "claude" or report["timeout_seconds"] > 120
            or task["prompt"] != PROMPT):
        raise ValueError("only the fixed Claude smoke task is permitted")
    if not Path(executable).is_absolute() or not Path(executable).is_file():
        raise ValueError("trusted CLI executable required")
    if not isinstance(env, dict) or set(env) - set(ENV_KEYS):
        raise ValueError("unexpected environment key")
    stop_requested = None
    if control_dir is not None:
        def stop_requested():
            return stopped(control_dir, task_id=report["task_id"],
                           approval_sha256=report["approval_sha256"], clock=clock)
        if stop_requested():
            raise JournalError("owner control denied", code="OWNER_CONTROL_REJECTED")
    # The same validated snapshot, not a later read, determines this launch.
    # Reserve before launching; failure/crash after reservation never retries.
    reserve(db, report, approved_sha256=approved_sha256, now=clock())
    with tempfile.TemporaryDirectory(prefix="agent-dispatch-smoke-") as directory:
        result = run_process(smoke_argv(executable), cwd=directory, env=env,
                             prompt=PROMPT.encode("utf-8"),
                             timeout_seconds=report["timeout_seconds"], stop_requested=stop_requested)
    outcome = classify_smoke(result)
    if outcome == "SMOKE_OK":
        state = "COMPLETED"  # local execution, separate from report delivery
    elif outcome == "START_FAILED":
        state = "FAILED"
    else:
        state = "UNCERTAIN"
    finish(db, task_id=report["task_id"], task_sha256=report["task_sha256"],
           state=state, outcome=outcome, now=clock())
    return {"task_id": report["task_id"], "approval_sha256": report["approval_sha256"],
            "state": state, "outcome": outcome}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="action", required=True)
    init = sub.add_parser("init")
    init.add_argument("--journal", type=Path, required=True)
    show = sub.add_parser("status")
    show.add_argument("--journal", type=Path, required=True)
    show.add_argument("--task-id", required=True)
    run = sub.add_parser("run")
    run.add_argument("--journal", type=Path, required=True)
    run.add_argument("--repo", required=True)
    run.add_argument("--queue-repo", required=True)
    run.add_argument("--queue-issue", required=True, type=int)
    run.add_argument("--comment-id", required=True, type=int)
    run.add_argument("--author-id", required=True, type=int)
    run.add_argument("--base-sha", required=True)
    run.add_argument("--approved-sha256", required=True)
    run.add_argument("--control-dir", type=Path,
                     help="optional local one-shot Owner permit for fixed smoke only")
    run.add_argument("--claude", type=Path, required=True)
    run.add_argument("--isolated-smoke", action="store_true", required=True,
                     help="Owner attests isolated test environment; not an isolation check")
    args = parser.parse_args(argv)
    try:
        os.umask(0o077)
        if args.action == "init":
            initialize(args.journal)
            print("SMOKE_JOURNAL_INITIALIZED")
            return 0
        if args.action == "status":
            print(json.dumps(status(args.journal, args.task_id), sort_keys=True))
            return 0
        if min(args.queue_issue, args.comment_id, args.author_id) < 1:
            raise ValueError("invalid local expectations")
        comment = fetch_comment(args.queue_repo, args.comment_id)
        result = execute_smoke(
            comment, expectations=dict(repo=args.repo, queue_repo=args.queue_repo,
                queue_issue=args.queue_issue, comment_id=args.comment_id,
                author_id=args.author_id, base_sha=args.base_sha),
            approved_sha256=args.approved_sha256, db=args.journal,
            executable=args.claude, env=smoke_environment(os.environ),
            control_dir=args.control_dir,
        )
    except JournalError as exc:
        print(exc.code, file=sys.stderr)
        return 1
    except FileNotFoundError:
        print("REQUIRED_FILE_NOT_FOUND", file=sys.stderr)
        return 1
    except FileExistsError:
        print("JOURNAL_ALREADY_EXISTS", file=sys.stderr)
        return 1
    except subprocess.SubprocessError:
        print("TRANSPORT_FAILED", file=sys.stderr)
        return 1
    except sqlite3.Error:
        print("JOURNAL_SQLITE_ERROR", file=sys.stderr)
        return 1
    except (OSError, ValueError, TypeError, RecursionError):
        print("SMOKE_REJECTED_OR_INTERRUPTED", file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0 if result["outcome"] == "SMOKE_OK" else 1


if __name__ == "__main__":
    raise SystemExit(main())
