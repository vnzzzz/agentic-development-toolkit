"""Contract test across transport validation, approval and durable reservation."""
import importlib.util
import json
import sqlite3
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path


ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


INSPECTOR = load("inspect_task")
JOURNAL = load("journal")


class DispatchContractTests(unittest.TestCase):
    def test_exact_approved_snapshot_only_and_no_replay(self):
        task = {
            "version": 1, "task_id": "00000000-0000-4000-8000-000000000001",
            "repo": "example/work", "issue": 7, "base_sha": "a" * 40,
            "agent": "claude", "profile": "review",
            "expires_at": "2030-01-02T00:00:00Z", "timeout_seconds": 120,
            "prompt": "synthetic review",
        }
        now = datetime(2030, 1, 1, tzinfo=timezone.utc)
        metadata = {
            "id": 12, "issue_url": "https://api.github.com/repos/example/queue/issues/2",
            "user": {"id": 3}, "created_at": "2030-01-01T00:00:00Z",
            "updated_at": "2030-01-01T00:00:00Z",
        }
        expected = dict(repo="example/work", queue_repo="example/queue",
                        queue_issue=2, comment_id=12, author_id=3,
                        base_sha="a" * 40, profiles=["review"], now=now)

        def inspect(payload, comment=metadata, **overrides):
            return INSPECTOR.inspect_record(
                dict(comment, body=INSPECTOR.MARKER + json.dumps(payload)),
                **dict(expected, **overrides),
            )

        approved = inspect(task)["approval_sha256"]
        with tempfile.TemporaryDirectory() as directory:
            db = Path(directory) / "state.sqlite"
            JOURNAL.initialize(db)
            # Simulate a same-timestamp edit (timestamp equality is not immutability)
            # and a fresh comment copying the approved task byte-for-byte.
            changed = inspect(dict(task, prompt="different instructions"))
            copied = inspect(task, dict(metadata, id=13), comment_id=13)
            for candidate in (changed, copied):
                with self.assertRaises(JOURNAL.JournalError):
                    JOURNAL.reserve(db, candidate, approved_sha256=approved, now=now)
            with sqlite3.connect(db) as conn:
                self.assertEqual(conn.execute("SELECT count(*) FROM reservations").fetchone()[0], 0)
            report = inspect(task)
            JOURNAL.reserve(db, report, approved_sha256=approved, now=now)
            with sqlite3.connect(db) as conn:
                self.assertEqual(conn.execute(
                    "SELECT queue_repo, comment_id, approval_sha256, state FROM reservations"
                ).fetchone(), ("example/queue", 12, approved, "RESERVED"))
            JOURNAL.finish(db, task_id=report["task_id"],
                           task_sha256=report["task_sha256"], state="COMPLETED", now=now)
            with self.assertRaises(JOURNAL.JournalError):
                JOURNAL.reserve(db, inspect(task), approved_sha256=approved, now=now)
            # No worker prompt or result content belongs in the state database.
            self.assertNotIn(b"synthetic review", db.read_bytes())


if __name__ == "__main__":
    unittest.main()
