import hashlib
import importlib.util
import json
import sqlite3
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from pathlib import Path
from threading import Barrier

PATH = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher/journal.py"
SPEC = importlib.util.spec_from_file_location("journal", PATH)
JOURNAL = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(JOURNAL)


class JournalTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name) / "journal.sqlite"
        JOURNAL.initialize(self.path)
        self.now = datetime(2030, 1, 1, tzinfo=timezone.utc)
        self.report = {
            "task_id": "00000000-0000-4000-8000-000000000001",
            "repo": "example/demo", "queue_repo": "trusted/queue", "queue_issue": 2,
            "author_id": 3, "created_at": "2030-01-01T00:00:00Z",
            "comment_id": 12, "task_sha256": "a" * 64,
            "expires_at": "2030-01-02T00:00:00Z", "status": "INSPECTED_NOT_APPROVED",
        }
        self.other = dict(self.report, task_id="00000000-0000-4000-8000-000000000002",
                          comment_id=13, task_sha256="b" * 64)

    def reserve(self, report=None, digest=None, now=None):
        report = dict(self.report if report is None else report)
        context = {"version": 1, **{k: report[k] for k in (
            "task_sha256", "queue_repo", "queue_issue", "comment_id", "author_id", "created_at"
        )}}
        report["approval_sha256"] = hashlib.sha256(json.dumps(
            context, sort_keys=True, ensure_ascii=True, separators=(",", ":")
        ).encode("ascii")).hexdigest()
        JOURNAL.reserve(self.path, report, approved_sha256=(
            report["approval_sha256"] if digest is None else digest
        ), now=self.now if now is None else now)

    def finish(self, state="COMPLETED", digest=None):
        JOURNAL.finish(self.path, task_id=self.report["task_id"],
                       task_sha256=self.report["task_sha256"] if digest is None else digest,
                       state=state, now=self.now)

    def test_approval_and_expiry(self):
        with self.assertRaises(JOURNAL.JournalError):
            self.reserve(digest="b" * 64)
        with self.assertRaises(JOURNAL.JournalError):
            self.reserve(now=datetime(2030, 1, 2, tzinfo=timezone.utc))
        self.reserve()

    def test_transport_context_substitution_rejected(self):
        context = {"version": 1, **{k: self.report[k] for k in (
            "task_sha256", "queue_repo", "queue_issue", "comment_id", "author_id", "created_at"
        )}}
        approved = hashlib.sha256(json.dumps(context, sort_keys=True, ensure_ascii=True,
            separators=(",", ":")).encode("ascii")).hexdigest()
        with self.assertRaises(JOURNAL.JournalError):
            self.reserve(dict(self.report, queue_issue=9), digest=approved)
        self.reserve(digest=approved)

    def test_crash_blocks_retry_and_other_tasks(self):
        self.reserve()
        before = self.path.read_bytes()
        with self.assertRaises(FileExistsError):
            JOURNAL.initialize(self.path)
        self.assertEqual(self.path.read_bytes(), before)
        self.assertEqual(JOURNAL.status(self.path, self.report["task_id"])["state"], "RESERVED")
        for report in (self.report, self.other):
            with self.assertRaises(JOURNAL.JournalError):
                self.reserve(report)

    def test_finish_then_no_replay(self):
        self.reserve()
        with self.assertRaises(JOURNAL.JournalError):
            self.finish(digest="b" * 64)
        self.finish()
        with self.assertRaises(JOURNAL.JournalError):
            self.finish()
        for report in (self.report, dict(self.other, comment_id=12),
                       dict(self.other, task_id=self.report["task_id"])):
            with self.assertRaises(JOURNAL.JournalError):
                self.reserve(report)
        self.reserve(self.other)

    def test_uncertain_blocks_all(self):
        self.reserve()
        self.finish("UNCERTAIN")
        with self.assertRaises(JOURNAL.JournalError):
            self.reserve(self.other)

    def test_missing_db_never_recreated_by_reserve(self):
        self.path.unlink()
        with self.assertRaises(FileNotFoundError):
            self.reserve()
        with self.assertRaises(FileNotFoundError):
            JOURNAL.status(self.path, self.report["task_id"])
        self.assertFalse(self.path.exists())

    def test_status_reads_terminal_result_without_writes(self):
        self.reserve()
        self.finish()
        before = self.path.read_bytes()
        record = JOURNAL.status(self.path, self.report["task_id"])
        self.assertEqual(record["state"], "COMPLETED")
        self.assertEqual(record["task_sha256"], self.report["task_sha256"])
        with self.assertRaises(JOURNAL.JournalError):
            JOURNAL.status(self.path, self.other["task_id"])
        self.assertEqual(self.path.read_bytes(), before)

    def test_concurrent_reservations_only_one_wins(self):
        barrier = Barrier(2)

        def race(report):
            barrier.wait(timeout=5)
            try:
                self.reserve(report)
                return True
            except JOURNAL.JournalError:
                return False

        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(race, (self.report, self.other)))
        self.assertEqual(sum(results), 1)
        with sqlite3.connect(self.path) as conn:
            self.assertEqual(conn.execute("SELECT count(*) FROM reservations").fetchone()[0], 1)


if __name__ == "__main__":
    unittest.main()
