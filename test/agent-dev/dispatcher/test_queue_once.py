"""Synthetic selection and one-shot orchestration; no GitHub or model calls."""
import json
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"
sys.path.insert(0, str(ROOT))
import inspect_task
import journal
import owner_control
import queue_once as queue

NOW = datetime(2030, 1, 1, tzinfo=timezone.utc)
REPO = "example/repo"
BASE = "a" * 40


class QueueTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.state = self.root / "state"
        self.state.mkdir(mode=0o700)
        self.workspace = self.root / "repo"
        self.workspace.mkdir()
        self.db = self.state / "journal.sqlite"
        journal.initialize(self.db)
        self.comments = []
        self.launched = []
        self.kw = dict(state_dir=self.state, db=self.db, workspace=self.workspace,
                       executable=Path("/trusted/claude"), repo=REPO, queue_repo=REPO,
                       queue_issue=50, author_id=3, publisher_id=42, env={},
                       clock=lambda: NOW, list_comments=lambda *_: self.comments,
                       fetch=self.fetch, verify=lambda *_: None, launch=self.launch)

    def task(self, locator, *, approve=True):
        task = dict(version=1, task_id=f"00000000-0000-4000-8000-{locator:012d}",
                    repo=REPO, issue=50, base_sha=BASE, agent="claude",
                    profile="goal-readonly", expires_at="2030-01-02T00:00:00Z",
                    timeout_seconds=5, prompt="Read README")
        comment = dict(id=locator, user={"id": 3},
                       issue_url=f"https://api.github.com/repos/{REPO}/issues/50",
                       created_at="2030-01-01T00:00:00Z", updated_at="2030-01-01T00:00:00Z",
                       body=inspect_task.MARKER + json.dumps(task))
        self.comments.append(comment)
        report = inspect_task.inspect_record(comment, repo=REPO, queue_issue=50,
            comment_id=locator, author_id=3, base_sha=BASE, profiles=["goal-readonly"], now=NOW)
        if approve:
            owner_control.init(self.state / task["task_id"], task_id=task["task_id"],
                approval_sha256=report["approval_sha256"], expires_at=task["expires_at"], now=NOW)
        return task, report

    def fetch(self, *args):
        return next(c for c in self.comments if str(c["id"]) == args[-1].rsplit("/", 1)[-1])

    def launch(self, comment, **kwargs):
        self.launched.append(comment["id"])
        report = inspect_task.inspect_record(comment, **kwargs["expectations"],
                                              profiles=["goal-readonly"], now=NOW)
        journal.reserve(self.db, report, approved_sha256=kwargs["approved_sha256"], now=NOW)
        journal.finish(self.db, task_id=report["task_id"], task_sha256=report["task_sha256"],
                       state="COMPLETED", outcome="GOAL_CLI_OK", now=NOW)
        return dict(task_id=report["task_id"], state="COMPLETED", outcome="GOAL_CLI_OK")

    def run_queue(self):
        with patch("queue_once.git_read", return_value=BASE.encode()):
            return queue.run_once(**self.kw)

    def test_fifo_single_task_and_no_replay(self):
        self.task(4)
        self.task(2)
        self.task(1, approve=False)
        self.assertEqual(self.run_queue()["queue"], "AWAITING_REVIEW")
        self.assertEqual(self.launched, [2])
        self.assertEqual(self.run_queue()["queue"], "AWAITING_REVIEW")
        self.assertEqual(self.launched, [2, 4])
        self.assertEqual(self.run_queue()["queue"], "NO_APPROVED_TASK")

    def test_queue_stop(self):
        self.task(2)
        owner_control.stop(self.state)
        self.assertEqual(self.run_queue()["queue"], "STOPPED")
        self.assertEqual(self.launched, [])

    def test_changed_task_rejected(self):
        self.task(2)
        self.comments[0]["body"] = self.comments[0]["body"].replace("Read README", "Read other")
        with self.assertRaises(owner_control.ControlError):
            self.run_queue()
        self.assertEqual(self.launched, [])

    def test_unresolved_reservation_blocks_queue(self):
        _, report = self.task(2)
        journal.reserve(self.db, report, approved_sha256=report["approval_sha256"], now=NOW)
        self.task(3)
        with self.assertRaises(journal.JournalError):
            self.run_queue()
        self.assertEqual(self.launched, [])

    def test_remote_result_without_local_reservation_blocks(self):
        task, _ = self.task(2)
        self.comments.append(dict(id=3, user={"id": 42}, body=queue.RESULT_MARKER
                                  + json.dumps({"task_id": task["task_id"]})))
        with self.assertRaises(journal.JournalError):
            self.run_queue()
        self.assertEqual(self.launched, [])

    def test_unapproved_or_wrong_actor_never_launched(self):
        self.task(2, approve=False)
        self.task(3)
        self.comments[1]["user"]["id"] = 99
        self.assertEqual(self.run_queue()["queue"], "NO_APPROVED_TASK")
        self.assertEqual(self.launched, [])


if __name__ == "__main__":
    unittest.main()
