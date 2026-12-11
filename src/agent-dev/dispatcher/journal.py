"""Prototype reservation journal for a trusted dispatcher process.

Not an authentication or sandbox boundary. The caller must own the database
and protect it from the worker, validate a fresh task snapshot, and obtain
approval independently. A crash leaves a reservation blocking further work.
No agent execution, network access, or automatic recovery is implemented.
"""
import re
import sqlite3
from contextlib import contextmanager
from datetime import datetime, timezone
from uuid import UUID

TERMINAL = ("REPORTED", "FAILED", "CANCELLED", "UNCERTAIN")


class JournalError(RuntimeError):
    """Reservation denied; do not launch the worker."""


@contextmanager
def transaction(path):
    # Explicit transaction works with the Python 3.11+ sqlite API.
    conn = sqlite3.connect(path, timeout=5, isolation_level=None)
    try:
        conn.execute("BEGIN IMMEDIATE")
        yield conn
        conn.commit()
    except BaseException:
        conn.rollback()
        raise
    finally:
        conn.close()


def initialize(path):
    """Explicit setup; normal reserve/finish never silently recreate a lost DB."""
    with transaction(path) as conn:
        conn.execute("""
            CREATE TABLE IF NOT EXISTS reservations (
                task_id TEXT PRIMARY KEY NOT NULL,
                repo TEXT NOT NULL,
                comment_id INTEGER NOT NULL,
                task_sha256 TEXT NOT NULL,
                state TEXT NOT NULL CHECK (
                    state IN ('RESERVED','REPORTED','FAILED','CANCELLED','UNCERTAIN')
                ),
                reserved_at TEXT NOT NULL,
                finished_at TEXT,
                UNIQUE(repo, comment_id)
            )
        """)
        conn.execute("""
            CREATE UNIQUE INDEX IF NOT EXISTS one_active_reservation
            ON reservations ((1)) WHERE state IN ('RESERVED','UNCERTAIN')
        """)


def existing_path(path):
    # A missing DB is a recovery problem, not permission to replay old tasks.
    from pathlib import Path

    resolved = Path(path).resolve(strict=True)
    if not resolved.is_file():
        raise JournalError("journal is not a file")
    return resolved.as_uri() + "?mode=rw"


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
    """Reserve once after external approval of the exact task digest.

    The report must originate from the trusted inspector, not the agent.
    This function does not prove the approval came from a human.
    """
    digest = report["task_sha256"]
    if (report["status"] != "INSPECTED_NOT_APPROVED"
            or not isinstance(digest, str)
            or not re.fullmatch(r"[0-9a-f]{64}", digest)
            or approved_sha256 != digest):
        raise JournalError("approval does not match inspected task")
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
                "INSERT INTO reservations VALUES (?, ?, ?, ?, 'RESERVED', ?, NULL)",
                (task_id, report["repo"], report["comment_id"], digest,
                 now.astimezone(timezone.utc).isoformat()),
            )
    except sqlite3.IntegrityError as exc:
        raise JournalError("duplicate task/comment or unresolved reservation") from exc


def finish(path, *, task_id, task_sha256, state, now):
    """Record a trusted observed terminal result, never inferred from elapsed time.

    UNCERTAIN blocks all new reservations; recovery is intentionally not yet
    implemented. Do not mark a still-running process failed or cancelled.
    """
    if state not in TERMINAL or now.tzinfo is None:
        raise JournalError("invalid finish state or clock")
    with existing_transaction(path) as conn:
        cursor = conn.execute(
            "UPDATE reservations SET state=?, finished_at=? "
            "WHERE task_id=? AND task_sha256=? AND state='RESERVED'",
            (state, now.astimezone(timezone.utc).isoformat(), task_id, task_sha256),
        )
        if cursor.rowcount != 1:
            raise JournalError("reservation not found or already finished")
