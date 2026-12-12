"""Explicit fixed-smoke result publisher; trusted control plane only.

Never invoke from the worker. No raw output, automatic POST retry, or
arbitrary destinations. A durable intent makes ambiguous writes read-only
on subsequent calls. The owner must protect the journal and intent directory.
"""
import argparse
import hashlib
import json
import os
import re
import sqlite3
import subprocess
import sys
from datetime import datetime
from pathlib import Path

from inspect_task import fetch_comment, inspect_record, unique_object
from journal import JournalError, status

MARKER = "agent-dispatch-result/v1\n"
FIELDS = ("task_id", "repo", "queue_repo", "comment_id", "task_sha256",
          "approval_sha256", "state", "outcome", "reserved_at", "finished_at")


class PublishError(RuntimeError):
    pass


def gh_json(*args, body=None):
    result = subprocess.run(
        ["gh", "api", "--hostname", "github.com", *args],
        input=body, text=True, capture_output=True, timeout=45, check=True,
    )
    return json.loads(result.stdout, object_pairs_hook=unique_object)


def verify_publisher(publisher_id):
    # The initial manual pilot supports an explicitly supplied user PAT only.
    # GitHub App installation identity requires a separate trusted adapter.
    if not os.environ.get("GH_TOKEN"):
        raise PublishError("explicit publisher credential required")
    actor = gh_json("--method", "GET", "user")
    if not isinstance(actor, dict) or actor.get("id") != publisher_id:
        raise PublishError("publisher credential identity mismatch")


def read_comments(repo, issue):
    pages = gh_json("--method", "GET", "--paginate", "--slurp",
                    f"repos/{repo}/issues/{issue}/comments?per_page=100")
    if not isinstance(pages, list) or not all(isinstance(p, list) for p in pages):
        raise PublishError("invalid comment list")
    return [c for page in pages for c in page]


def post_comment(repo, issue, body):
    return gh_json("--method", "POST", f"repos/{repo}/issues/{issue}/comments",
                   "--input", "-", body=json.dumps({"body": body}))


def encode_result(row, report):
    if (row["state"], row["outcome"]) != ("COMPLETED", "SMOKE_OK"):
        raise PublishError("only completed fixed smoke results are supported")
    for key in ("task_id", "repo", "queue_repo", "comment_id", "task_sha256",
                "approval_sha256"):
        if row[key] != report[key]:
            raise PublishError("journal and task disagree")
    return MARKER + json.dumps({"version": 1, **{k: row[k] for k in FIELDS}},
                               sort_keys=True, separators=(",", ":"), ensure_ascii=True)


def matching_comment(comments, *, body, task_id, publisher_id, issue_url):
    found = []
    for comment in comments:
        if not isinstance(comment, dict):
            raise PublishError("invalid comment")
        candidate = comment.get("body")
        if not isinstance(candidate, str) or not candidate.startswith(MARKER):
            continue
        # Only the independently configured publisher identity is trusted.
        user = comment.get("user")
        if not isinstance(user, dict) or user.get("id") != publisher_id:
            continue
        try:
            record = json.loads(candidate[len(MARKER):], object_pairs_hook=unique_object)
        except (ValueError, RecursionError) as exc:
            raise PublishError("malformed publisher record") from exc
        if not isinstance(record, dict):
            raise PublishError("invalid publisher record")
        if record.get("task_id") != task_id:
            continue
        if (candidate != body or comment.get("issue_url") != issue_url
                or comment.get("created_at") != comment.get("updated_at")
                or not comment.get("created_at")
                or type(comment.get("id")) is not int or comment["id"] < 1):
            raise PublishError("conflicting publisher record")
        found.append(comment["id"])
    if len(found) > 1:
        raise PublishError("duplicate publisher records")
    return found[0] if found else None


def publish(row, report, *, journal, publisher_id, list_comments=read_comments,
            create_comment=post_comment, verify_identity=verify_publisher):
    if type(publisher_id) is not int or publisher_id < 1:
        raise PublishError("invalid publisher identity")
    body = encode_result(row, report)
    verify_identity(publisher_id)
    repo, issue = report["queue_repo"], report["queue_issue"]
    issue_url = f"https://api.github.com/repos/{repo}/issues/{issue}"
    intent = Path(journal).resolve(strict=True).with_name(
        Path(journal).name + "." + row["task_id"] + ".publish-intent")
    payload = json.dumps({"version": 1, "publisher_id": publisher_id,
                          "issue_url": issue_url,
                          "body_sha256": hashlib.sha256(body.encode()).hexdigest()},
                         sort_keys=True).encode()
    def lookup():
        return matching_comment(list_comments(repo, issue), body=body,
                                task_id=row["task_id"], publisher_id=publisher_id,
                                issue_url=issue_url)
    def result(comment_id):
        return {"task_id": row["task_id"], "publication": "PUBLISHED",
                "comment_id": comment_id}
    if intent.exists() and intent.read_bytes() != payload:
        raise PublishError("publication intent mismatch")
    existing = lookup()
    if existing is not None:
        return result(existing)
    try:
        fd = os.open(intent, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    except FileExistsError:
        # Never retry an ambiguous POST, even if the remote read finds nothing.
        raise PublishError("unresolved publication intent; owner reconciliation required")
    with os.fdopen(fd, "wb") as stream:
        stream.write(payload)
        stream.flush()
        os.fsync(stream.fileno())
    dir_fd = os.open(intent.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(dir_fd)
    finally:
        os.close(dir_fd)
    # Recheck after claiming; a prior external publisher may have completed.
    existing = lookup()
    if existing is not None:
        return result(existing)
    try:
        response = create_comment(repo, issue, body)
        posted = matching_comment([response], body=body, task_id=row["task_id"],
                                  publisher_id=publisher_id, issue_url=issue_url)
        if posted is None:
            raise PublishError("unexpected POST response")
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, PublishError):
        # A write may have succeeded despite a transport failure. Read only.
        existing = lookup()
        if existing is None:
            raise PublishError("publication uncertain; owner reconciliation required")
        return result(existing)
    existing = lookup()
    if existing != posted:
        raise PublishError("publication not independently confirmed")
    return result(existing)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--journal", type=Path, required=True)
    parser.add_argument("--task-id", required=True)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--queue-repo", required=True)
    parser.add_argument("--queue-issue", type=int, required=True)
    parser.add_argument("--comment-id", type=int, required=True)
    parser.add_argument("--author-id", type=int, required=True)
    parser.add_argument("--base-sha", required=True)
    parser.add_argument("--publisher-id", type=int, required=True)
    parser.add_argument("--approve-publication", action="store_true", required=True)
    args = parser.parse_args()
    try:
        os.umask(0o077)
        row = status(args.journal, args.task_id)
        comment = fetch_comment(args.queue_repo, args.comment_id)
        report = inspect_record(
            comment, repo=args.repo, queue_repo=args.queue_repo,
            queue_issue=args.queue_issue, comment_id=args.comment_id,
            author_id=args.author_id, base_sha=args.base_sha,
            profiles=["smoke-no-tools"], now=datetime.fromisoformat(row["reserved_at"]),
        )
        print(json.dumps(publish(row, report, journal=args.journal,
                                 publisher_id=args.publisher_id), sort_keys=True))
        return 0
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, KeyError,
            RecursionError, sqlite3.Error, JournalError, PublishError):
        print("publication rejected or uncertain; do not reset intent or retry POST",
              file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
