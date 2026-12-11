"""Read-only prototype for inspecting an explicit GitHub dispatch record.

This is not an approval mechanism, queue consumer, or execution sandbox.
It never starts an agent, writes GitHub state, or prints a task prompt.
"""
import argparse
import hashlib
import json
import re
import subprocess
import sys
from datetime import datetime, timezone
from uuid import UUID

MARKER = "agent-dispatch/v1\n"
FIELDS = {
    "version", "task_id", "repo", "issue", "base_sha", "agent", "profile",
    "expires_at", "timeout_seconds", "prompt",
}
REPO_PATTERN = r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+"
SHA_PATTERN = r"[0-9a-f]{40}"


def valid_repo(repo):
    return (isinstance(repo, str) and re.fullmatch(REPO_PATTERN, repo)
            and all(part not in (".", "..") for part in repo.split("/")))


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key")
        result[key] = value
    return result


def canonical_digest(value):
    canonical = json.dumps(value, sort_keys=True, ensure_ascii=True, separators=(",", ":"))
    return hashlib.sha256(canonical.encode("ascii")).hexdigest()


def inspect_record(comment, *, repo, queue_issue, comment_id, author_id,
                   base_sha, profiles, now, queue_repo=None):
    """Validate a snapshot against locally supplied expectations; do not approve."""
    queue_repo = repo if queue_repo is None else queue_repo
    if (not valid_repo(repo) or not valid_repo(queue_repo)
            or not re.fullmatch(SHA_PATTERN, base_sha)):
        raise ValueError("invalid local repository or base SHA")
    if type(comment.get("id")) is not int or comment["id"] != comment_id:
        raise ValueError("unexpected comment ID")
    if comment.get("issue_url") != f"https://api.github.com/repos/{queue_repo}/issues/{queue_issue}":
        raise ValueError("wrong queue")
    user = comment.get("user")
    if not isinstance(user, dict) or type(user.get("id")) is not int or user["id"] != author_id:
        raise ValueError("unexpected comment author")
    created = comment.get("created_at")
    if not isinstance(created, str) or not created or created != comment.get("updated_at"):
        raise ValueError("edited or missing comment timestamp")
    body = comment.get("body")
    if not isinstance(body, str) or len(body) > 32000 or not body.startswith(MARKER):
        raise ValueError("not a bounded dispatch record")
    task = json.loads(body[len(MARKER):], object_pairs_hook=unique_object)
    if not isinstance(task, dict) or task.keys() != FIELDS:
        raise ValueError("unexpected task fields")
    if type(task["version"]) is not int or task["version"] != 1:
        raise ValueError("unsupported task version")
    if not isinstance(task["task_id"], str) or str(UUID(task["task_id"])) != task["task_id"]:
        raise ValueError("invalid task ID")
    if task["repo"] != repo or task["base_sha"] != base_sha:
        raise ValueError("wrong repository or stale base")
    if type(task["issue"]) is not int or task["issue"] < 1:
        raise ValueError("invalid owning issue")
    if task["agent"] not in ("claude", "codex"):
        raise ValueError("unsupported agent")
    if not isinstance(task["profile"], str) or task["profile"] not in profiles:
        raise ValueError("unknown profile")
    if type(task["timeout_seconds"]) is not int or not 1 <= task["timeout_seconds"] <= 14400:
        raise ValueError("invalid timeout")
    if not isinstance(task["prompt"], str) or not task["prompt"].strip() or len(task["prompt"]) > 24000:
        raise ValueError("invalid prompt")
    expires = task["expires_at"]
    if not isinstance(expires, str) or not re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z", expires):
        raise ValueError("invalid expiry")
    expiry = datetime.strptime(expires, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
    if expiry <= now:
        raise ValueError("expired task")
    digest = canonical_digest(task)
    # Bind the approval to the actual transport record, not just its contents.
    # A copied task in another issue/repository/comment requires new approval.
    context = {"version": 1, "queue_repo": queue_repo, "queue_issue": queue_issue,
               "comment_id": comment_id, "author_id": author_id,
               "created_at": created, "task_sha256": digest}
    approval_digest = canonical_digest(context)
    return {"task_id": task["task_id"], "repo": repo, "queue_repo": queue_repo, "queue_issue": queue_issue,
            "author_id": author_id, "issue": task["issue"], "agent": task["agent"],
            "profile": task["profile"], "base_sha": base_sha, "expires_at": expires,
            "timeout_seconds": task["timeout_seconds"], "task_sha256": digest,
            "comment_id": comment_id, "created_at": created,
            "approval_sha256": approval_digest, "status": "INSPECTED_NOT_APPROVED"}


def fetch_comment(queue_repo, comment_id):
    if not valid_repo(queue_repo) or type(comment_id) is not int or comment_id < 1:
        raise ValueError("invalid comment locator")
    result = subprocess.run(
        ["gh", "api", "--hostname", "github.com", "--method", "GET",
         f"repos/{queue_repo}/issues/comments/{comment_id}"],
        check=True, capture_output=True, timeout=30,
    )
    comment = json.loads(result.stdout, object_pairs_hook=unique_object)
    if not isinstance(comment, dict):
        raise ValueError("invalid comment")
    return comment


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--queue-repo", help="Separate trusted dispatch repository")
    parser.add_argument("--queue-issue", required=True, type=int)
    parser.add_argument("--comment-id", required=True, type=int)
    parser.add_argument("--author-id", required=True, type=int)
    parser.add_argument("--base-sha", required=True)
    parser.add_argument("--profile", required=True, action="append")
    args = parser.parse_args(argv)
    queue_repo = args.repo if args.queue_repo is None else args.queue_repo
    if (not valid_repo(args.repo) or not valid_repo(queue_repo)
            or not re.fullmatch(SHA_PATTERN, args.base_sha)
            or min(args.queue_issue, args.comment_id, args.author_id) < 1):
        parser.error("invalid local expectations")
    try:
        comment = fetch_comment(queue_repo, args.comment_id)
        report = inspect_record(
            comment, repo=args.repo, queue_repo=queue_repo, queue_issue=args.queue_issue,
            comment_id=args.comment_id, author_id=args.author_id,
            base_sha=args.base_sha, profiles=args.profile, now=datetime.now(timezone.utc),
        )
    except (OSError, subprocess.SubprocessError, ValueError, TypeError, RecursionError):
        # No raw server response, prompt, or exception detail in logs.
        print("dispatch inspection rejected or unavailable", file=sys.stderr)
        return 1
    print(json.dumps(report, ensure_ascii=True, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
