"""Prototype reservation journal for a trusted dispatcher process.

Not an authentication or sandbox boundary. The caller must own the database
and protect it from the worker, validate a fresh task snapshot, and obtain
approval independently. A crash leaves a reservation blocking further work.
No agent execution, network access, or automatic recovery is implemented.
"""
import hashlib
import json
import os
import re
import sqlite3
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path
from uuid import UUID

TERMINAL = ("COMPLETED", "FAILED", "CANCELLED", "UNCERTAIN")


class JournalError(RuntimeError):
    """Reservation denied; do not launch the worker."""

    def __init__(self, message, *, code="JOURNAL_REJECTED"):
        super().__init__(message)
        self.code = code


def initialize(path):
    """Create a fresh journal exclusively. Never reset or reuse an existing path."""
    # The directory must be trusted and owner-controlled. Keep a failed
    # initialization on disk for investigation; never silently recreate it.
    fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    os.close(fd)
    with existing_transaction(path) as conn:
        conn.execute("""
            CREATE TABLE reservations (
                task_id TEXT PRIMARY KEY NOT NULL,
                repo TEXT NOT NULL,
                queue_repo TEXT NOT NULL,
                comment_id INTEGER NOT NULL,
                task_sha256 TEXT NOT NULL,
                approval_sha256 TEXT NOT NULL,
                state TEXT NOT NULL CHECK (
                    state IN ('RESERVED','COMPLETED','FAILED','CANCELLED','UNCERTAIN')
                ),
                reserved_at TEXT NOT NULL,
                finished_at TEXT,
                outcome TEXT,
                UNIQUE(queue_repo, comment_id)
            )
        """)
        conn.execute("""
            CREATE UNIQUE INDEX one_active_reservation
            ON reservations ((1)) WHERE state IN ('RESERVED','UNCERTAIN')
        """)


def existing_path(path, *, readonly=False):
    # A missing DB is a recovery problem, not permission to replay old tasks.
    resolved = Path(path).resolve(strict=True)
    if not resolved.is_file():
        raise JournalError("journal is not a file", code="JOURNAL_NOT_FILE")
    return resolved.as_uri() + ("?mode=ro" if readonly else "?mode=rw")


@contextmanager
def existing_transaction(path):
    conn = sqlite3.connect(existing_path(path), uri=True, timeout=5, isolation_level=None)
    try:
        conn.execute("BEGIN IMMEDIATE")
        yield conn
        conn.commit()
    except BaseException:
        conn.rollback()
        raise
    finally:
        conn.close()


def reserve(path, report, *, approved_sha256, now):
    """Reserve once after external approval of the exact transport-bound digest.

    The report must originate from the trusted inspector, not the agent.
    This function does not prove the approval came from a human.
    """
    digest = report["task_sha256"]
    approval_digest = report["approval_sha256"]
    context = {"version": 1, "task_sha256": digest, **{
        key: report[key] for key in ("queue_repo", "queue_issue", "comment_id",
                                     "author_id", "created_at")
    }}
    computed = hashlib.sha256(json.dumps(context, sort_keys=True, ensure_ascii=True,
                                         separators=(",", ":")).encode("ascii")).hexdigest()
    if (report["status"] != "INSPECTED_NOT_APPROVED"
            or not isinstance(digest, str)
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
            or approved_sha256 != approval_digest
            or approval_digest != computed):
        raise JournalError("approval does not match inspected task", code="APPROVAL_MISMATCH")
    if now.tzinfo is None:
        raise JournalError("UTC-aware clock required")
    expiry = datetime.strptime(report["expires_at"], "%Y-%m-%dT%H:%M:%SZ").replace(
        tzinfo=timezone.utc
    )
    if expiry <= now:
        raise JournalError("task expired")
    task_id = report["task_id"]
    if not isinstance(task_id, str) or str(UUID(task_id)) != task_id:
        raise JournalError("invalid task ID")
    if type(report["comment_id"]) is not int or report["comment_id"] < 1:
        raise JournalError("invalid comment ID")
    try:
        with existing_transaction(path) as conn:
            conn.execute(
                "INSERT INTO reservations "
                "(task_id, repo, queue_repo, comment_id, task_sha256, approval_sha256, "
                "state, reserved_at, finished_at) "
                "VALUES (?, ?, ?, ?, ?, ?, 'RESERVED', ?, NULL)",
                (task_id, report["repo"], report["queue_repo"], report["comment_id"],
                 digest, approval_digest,
                 now.astimezone(timezone.utc).isoformat()),
            )
    except sqlite3.IntegrityError as exc:
        raise JournalError("duplicate task/comment or unresolved reservation",
                           code="RESERVATION_CONFLICT") from exc


def finish(path, *, task_id, task_sha256, state, now, outcome=None):
    """Record a trusted observed terminal result, never inferred from elapsed time.

    UNCERTAIN blocks all new reservations; recovery is intentionally not yet
    implemented. Do not mark a still-running process failed or cancelled.
    """
    if (state not in TERMINAL or now.tzinfo is None
            or (outcome is not None and (not isinstance(outcome, str)
                or not re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", outcome)))):
        raise JournalError("invalid finish state or clock")
    with existing_transaction(path) as conn:
        cursor = conn.execute(
            "UPDATE reservations SET state=?, finished_at=?, outcome=? "
            "WHERE task_id=? AND task_sha256=? AND state='RESERVED'",
            (state, now.astimezone(timezone.utc).isoformat(), outcome, task_id, task_sha256),
        )
        if cursor.rowcount != 1:
            raise JournalError("reservation not found or already finished")


def status(path, task_id):
    """Read a durable reservation without creating or mutating the journal."""
    if not isinstance(task_id, str) or str(UUID(task_id)) != task_id:
        raise JournalError("invalid task ID")
    conn = sqlite3.connect(existing_path(path, readonly=True), uri=True, timeout=5)
    try:
        conn.row_factory = sqlite3.Row
        row = conn.execute(
            "SELECT task_id, repo, queue_repo, comment_id, task_sha256, approval_sha256, "
            "state, reserved_at, finished_at, outcome FROM reservations WHERE task_id=?",
            (task_id,),
        ).fetchone()
        if row is None:
            raise JournalError("task not found", code="TASK_NOT_FOUND")
        return dict(row)
    finally:
        conn.close()

def reservations(path):
    """Read all reservation identifiers/states for a single local queue."""
    conn = sqlite3.connect(existing_path(path, readonly=True), uri=True, timeout=5)
    try:
        conn.row_factory = sqlite3.Row
        return [dict(row) for row in conn.execute(
            "SELECT task_id, queue_repo, comment_id, state, outcome FROM reservations"
        )]
    finally:
        conn.close()
