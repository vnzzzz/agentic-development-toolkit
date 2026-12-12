"""Explicit fixed-smoke result publisher; trusted control plane only.

Never invoke from the worker. No raw output, automatic POST retry, or
arbitrary destinations. A durable intent makes ambiguous writes read-only
on subsequent calls. The owner must protect the journal and intent directory.
"""
import argparse
import hashlib
import json
import os
import sqlite3
import subprocess
import sys
from datetime import datetime
from pathlib import Path

from inspect_task import inspect_record, unique_object, valid_repo
from journal import JournalError, status

MARKER = "agent-dispatch-result/v1\n"
GH_WRAPPER = "/usr/local/lib/agent-dev/auth-bin/gh"
CREDENTIAL_VARS = ("GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN",
                   "GITHUB_ENTERPRISE_TOKEN")
FIELDS = ("task_id", "repo", "queue_repo", "comment_id", "task_sha256",
          "approval_sha256", "state", "outcome", "reserved_at", "finished_at")


class PublishError(RuntimeError):
    pass


def gh_json(*args, body=None):
    result = subprocess.run(
        [GH_WRAPPER, "api", "--hostname", "github.com", *args],
        input=body, text=True, capture_output=True, timeout=45, check=True,
    )
    return json.loads(result.stdout, object_pairs_hook=unique_object)


def require_app_session(publisher_id, queue_repo, *, env=None):
    """Check the local contract of an owner-started agent-github-auth session.

    These variables are not proof of authorization against a same-UID worker.
    Run the publisher only in the trusted control plane, never as agent code.
    """
    env = os.environ if env is None else env
    if (not valid_repo(queue_repo) or type(publisher_id) is not int
            or publisher_id < 1 or any(env.get(k) for k in CREDENTIAL_VARS)):
        raise PublishError("invalid publisher session or ambient credential")
    if (env.get("AGENT_GITHUB_PROFILE") != "dispatcher"
            or env.get("AGENT_GITHUB_REPOSITORY") != queue_repo
            or env.get("AGENT_GITHUB_BOT_ID") != str(publisher_id)
            or not env.get("AGENT_GITHUB_BOT_LOGIN", "").endswith("[bot]")):
        raise PublishError("dedicated dispatcher App session required")


def verify_publisher(publisher_id, queue_repo):
    # Installation tokens cannot call /user. The trusted existing launcher
    # derives bot ID from authenticated App metadata; the installation token
    # independently proves repository scope. The POST actor is checked again.
    require_app_session(publisher_id, queue_repo)
    scope = gh_json("--method", "GET", "installation/repositories?per_page=100")
    if (not isinstance(scope, dict) or scope.get("total_count") != 1
            or not isinstance(scope.get("repositories"), list)
            or len(scope["repositories"]) != 1
            or not isinstance(scope["repositories"][0], dict)
            or scope["repositories"][0].get("full_name") != queue_repo):
        raise PublishError("publisher installation scope mismatch")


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
    repo, issue = report["queue_repo"], report["queue_issue"]
    verify_identity(publisher_id, repo)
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
        require_app_session(args.publisher_id, args.queue_repo)
        if args.comment_id < 1 or args.queue_issue < 1 or args.author_id < 1:
            raise PublishError("invalid comment locator")
        comment = gh_json("--method", "GET",
                          f"repos/{args.queue_repo}/issues/comments/{args.comment_id}")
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
