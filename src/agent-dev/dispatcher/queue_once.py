"""Discover one locally approved Goal from the GitHub issue queue.

Run explicitly in the existing trusted DevContainer. Bounded waiting only,
one launch at most, no automatic retries or unreviewed text publication.
"""
import argparse
import json
import os
import signal
import sqlite3
import subprocess
import sys
import time
from pathlib import Path
from uuid import UUID

from goal_readonly import PROFILE, execute_goal, git_read
from inspect_task import MARKER, inspect_record, unique_object, valid_repo
from journal import JournalError, reservations
from owner_control import ControlError, directory, stopped
from result_publisher import (MARKER as RESULT_MARKER, PublishError, gh_json,
                              read_comments, verify_publisher)
from smoke_pilot import smoke_environment, utc_now


def task_uuid(body):
    if not isinstance(body, str) or len(body) > 32000 or not body.startswith(MARKER):
        return None
    try:
        value = json.loads(body[len(MARKER):], object_pairs_hook=unique_object)
        task = value.get("task_id") if isinstance(value, dict) else None
        if isinstance(task, str) and str(UUID(task)) == task:
            return task
    except (ValueError, TypeError, RecursionError):
        pass
    return None


def select(comments, rows, *, state_dir, repo, queue_repo, queue_issue,
           author_id, publisher_id, base_sha, now):
    """Only exact local permits may authorize execution, not a GitHub actor."""
    if any(row["state"] in ("RESERVED", "UNCERTAIN") for row in rows):
        raise JournalError("unresolved reservation", code="QUEUE_BLOCKED")
    known_tasks = {row["task_id"] for row in rows}
    known_comments = {row["comment_id"] for row in rows if row["queue_repo"] == queue_repo}
    candidates = []
    remote_results = set()
    for comment in comments:
        if not isinstance(comment, dict):
            raise PublishError("invalid queue comment")
        user = comment.get("user")
        body = comment.get("body")
        if not isinstance(user, dict) or not isinstance(body, str):
            continue
        if user.get("id") == publisher_id and body.startswith(RESULT_MARKER):
            record = json.loads(body[len(RESULT_MARKER):], object_pairs_hook=unique_object)
            if not isinstance(record, dict) or not isinstance(record.get("task_id"), str):
                raise PublishError("invalid publisher record")
            remote_results.add(record["task_id"])
        if user.get("id") != author_id:
            continue
        task = task_uuid(body)
        if task is None or task in known_tasks or comment.get("id") in known_comments:
            continue
        permit = state_dir / task
        if not os.path.lexists(permit):
            continue
        locator = comment.get("id")
        if type(locator) is not int or locator < 1:
            raise ValueError("invalid candidate locator")
        expectations = dict(repo=repo, queue_repo=queue_repo, queue_issue=queue_issue,
                            comment_id=locator, author_id=author_id, base_sha=base_sha)
        report = inspect_record(comment, **expectations, profiles=[PROFILE], now=now)
        if stopped(permit, task_id=task, approval_sha256=report["approval_sha256"],
                   clock=lambda: now):
            raise ControlError("candidate permit rejected")
        candidates.append((locator, report, expectations, permit))
    if any(report["task_id"] in remote_results for _, report, _, _ in candidates):
        raise JournalError("result exists without local reservation", code="QUEUE_BLOCKED")
    if len({report["task_id"] for _, report, _, _ in candidates}) != len(candidates):
        raise JournalError("duplicate eligible task", code="QUEUE_BLOCKED")
    # FIFO for approved tasks only; Owner controls eligibility via local permits.
    return min(candidates, key=lambda item: item[0]) if candidates else None


def run_once(*, state_dir, db, workspace, executable, repo, queue_repo, queue_issue,
             author_id, publisher_id, env, wait_seconds=0, interrupted=lambda: False,
             clock=utc_now, list_comments=read_comments, fetch=gh_json,
             verify=verify_publisher, launch=execute_goal):
    state_dir = directory(state_dir)
    workspace = Path(workspace).resolve(strict=True)
    if state_dir.is_relative_to(workspace) or Path(db).resolve(strict=True).is_relative_to(workspace):
        raise ValueError("queue state must be outside workspace")
    if not valid_repo(repo) or not valid_repo(queue_repo):
        raise ValueError("invalid repository")
    if not 0 <= wait_seconds <= 3600:
        raise ValueError("invalid wait bound")

    def queue_stopped():
        return interrupted() or os.path.lexists(state_dir / "STOP")

    deadline = time.monotonic() + wait_seconds
    verify(publisher_id, queue_repo)
    while True:
        if queue_stopped():
            return {"queue": "STOPPED"}
        rows = reservations(db)
        if any(row["state"] in ("RESERVED", "UNCERTAIN") for row in rows):
            raise JournalError("unresolved reservation", code="QUEUE_BLOCKED")
        base_sha = git_read(workspace, "rev-parse", "HEAD").decode().strip()
        candidate = select(list_comments(queue_repo, queue_issue), rows,
                           state_dir=state_dir, repo=repo, queue_repo=queue_repo,
                           queue_issue=queue_issue, author_id=author_id,
                           publisher_id=publisher_id, base_sha=base_sha, now=clock())
        if queue_stopped():
            return {"queue": "STOPPED"}
        if candidate:
            locator, report, expectations, permit = candidate
            # Re-fetch the exact task; execute_goal revalidates its bound permit.
            comment = fetch("--method", "GET",
                            f"repos/{queue_repo}/issues/comments/{locator}")
            if queue_stopped():
                return {"queue": "STOPPED"}
            summary = launch(comment, expectations=expectations,
                             approved_sha256=report["approval_sha256"], db=db,
                             executable=executable, workspace=workspace, env=env,
                             control_dir=permit, clock=clock, queue_stopped=queue_stopped)
            return {"queue": ("AWAITING_REVIEW" if summary["outcome"] == "GOAL_CLI_OK"
                              else "HALTED"), **summary}
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return {"queue": "NO_APPROVED_TASK"}
        # Bound idle waits, check stop without hammering the GitHub API.
        until = time.monotonic() + min(15, remaining)
        while time.monotonic() < until:
            if queue_stopped():
                return {"queue": "STOPPED"}
            time.sleep(min(0.25, max(0, until - time.monotonic())))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("state-dir", "journal", "workspace", "claude"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("repo", "queue-repo"):
        parser.add_argument("--" + name, required=True)
    for name in ("queue-issue", "author-id", "publisher-id"):
        parser.add_argument("--" + name, type=int, required=True)
    parser.add_argument("--wait-seconds", type=int, default=0)
    args = parser.parse_args()
    interrupted = False

    def request_stop(*_):
        nonlocal interrupted
        interrupted = True

    signal.signal(signal.SIGINT, request_stop)
    signal.signal(signal.SIGTERM, request_stop)
    try:
        os.umask(0o077)
        if min(args.queue_issue, args.author_id, args.publisher_id) < 1:
            raise ValueError("invalid local identity")
        result = run_once(state_dir=args.state_dir, db=args.journal,
                          workspace=args.workspace, executable=args.claude, repo=args.repo,
                          queue_repo=args.queue_repo, queue_issue=args.queue_issue,
                          author_id=args.author_id, publisher_id=args.publisher_id,
                          env=smoke_environment(os.environ), wait_seconds=args.wait_seconds,
                          interrupted=lambda: interrupted)
        print(json.dumps(result, sort_keys=True))
        return 1 if result["queue"] == "HALTED" else 0
    except JournalError as exc:
        print(exc.code, file=sys.stderr)
    except (ControlError, PublishError, OSError, ValueError, TypeError, KeyError,
            RecursionError, sqlite3.Error, subprocess.SubprocessError):
        print("QUEUE_REJECTED_OR_UNCERTAIN", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
