"""Integration: real subprocess and SQLite, no live credentials or model calls."""
import json
import os
import sqlite3
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"
sys.path.insert(0, str(ROOT))
import inspect_task
import journal
import smoke_pilot


class SmokePilotTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.db = self.root / "state.sqlite"
        journal.initialize(self.db)
        self.now = datetime(2030, 1, 1, tzinfo=timezone.utc)
        self.task = dict(version=1, task_id="00000000-0000-4000-8000-000000000001",
                         repo="example/work", issue=7, base_sha="a" * 40,
                         agent="claude", profile=smoke_pilot.PROFILE,
                         expires_at="2030-01-02T00:00:00Z", timeout_seconds=5,
                         prompt=smoke_pilot.PROMPT)
        self.expect = dict(repo="example/work", queue_repo="example/queue", queue_issue=2,
                           comment_id=12, author_id=3, base_sha="a" * 40)
        self.exe = self.root / "fake-claude"
        self.marker = self.root / "launched"
        self.write_adapter("DISPATCH_SMOKE_OK")

    def write_adapter(self, response):
        self.exe.write_text("#!" + sys.executable + "\n"
            "import json,os,pathlib,sys\n"
            "assert sys.stdin.read() == " + repr(smoke_pilot.PROMPT) + "\n"
            "assert 'GH_TOKEN' not in os.environ\n"
            "pathlib.Path(" + repr(str(self.marker)) + ").touch()\n"
            "print(json.dumps(" + repr(dict(type="result", subtype="success", is_error=False,
                                           result=response)) + "))\n")
        self.exe.chmod(0o700)

    def comment(self, task=None):
        return dict(id=12, issue_url="https://api.github.com/repos/example/queue/issues/2",
                    user={"id": 3}, created_at="2030-01-01T00:00:00Z",
                    updated_at="2030-01-01T00:00:00Z", body=inspect_task.MARKER
                    + json.dumps(self.task if task is None else task))

    def digest(self, comment):
        return inspect_task.inspect_record(comment, **self.expect,
            profiles=[smoke_pilot.PROFILE], now=self.now)["approval_sha256"]

    def execute(self, comment, approved):
        return smoke_pilot.execute_smoke(comment, expectations=self.expect,
            approved_sha256=approved, db=self.db, executable=self.exe,
            env=smoke_pilot.smoke_environment({"PATH": os.defpath, "GH_TOKEN": "fake"}),
            clock=lambda: self.now)

    def state(self):
        with sqlite3.connect(self.db) as conn:
            return conn.execute("SELECT state,outcome FROM reservations").fetchall()

    def test_valid_launch_persist_and_replay_rejected(self):
        comment = self.comment()
        approved = self.digest(comment)
        result = self.execute(comment, approved)
        self.assertEqual(result["outcome"], "SMOKE_OK")
        self.assertEqual(self.state(), [("COMPLETED", "SMOKE_OK")])
        record = journal.status(self.db, self.task["task_id"])
        self.assertEqual((record["state"], record["outcome"]), ("COMPLETED", "SMOKE_OK"))
        self.assertTrue(self.marker.exists())
        self.marker.unlink()
        with self.assertRaises(journal.JournalError):
            self.execute(comment, approved)
        self.assertFalse(self.marker.exists())

    def test_wrong_digest_and_arbitrary_prompt_never_launch(self):
        comment = self.comment()
        with self.assertRaises(journal.JournalError):
            self.execute(comment, "f" * 64)
        changed = self.comment(dict(self.task, prompt="arbitrary command"))
        with self.assertRaises(ValueError):
            self.execute(changed, self.digest(changed))
        self.assertFalse(self.marker.exists())
        self.assertEqual(self.state(), [])

    def test_unexpected_result_blocks_next_task_without_leaking_output(self):
        self.write_adapter("synthetic private output")
        comment = self.comment()
        result = self.execute(comment, self.digest(comment))
        self.assertEqual(self.state(), [("UNCERTAIN", "UNEXPECTED_RESULT")])
        self.assertNotIn("private output", str(result))
        self.assertNotIn(b"private output", self.db.read_bytes())
        other = self.comment(dict(self.task, task_id="00000000-0000-4000-8000-000000000002"))
        other["id"] = 13
        self.expect["comment_id"] = 13
        with self.assertRaises(journal.JournalError):
            self.execute(other, self.digest(other))


if __name__ == "__main__":
    unittest.main()
