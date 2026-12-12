"""Synthetic local subprocess + Git + journal; no model or live credentials."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"
sys.path.insert(0, str(ROOT))
import goal_readonly as goal
import inspect_task
import journal
import owner_control
from process_runner import ProcessResult

TASK = "6b90c027-ea3c-4b82-96d7-121220260002"
NOW = datetime(2030, 1, 1, tzinfo=timezone.utc)
TERMINAL = dict(type="result", subtype="success", is_error=False,
                num_turns=2, result="synthetic report")


class GoalTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.workspace = self.root / "repo"
        self.workspace.mkdir()
        self.git("init", "-q")
        self.git("remote", "add", "origin", "https://github.com/example/repo.git")
        (self.workspace / "README.md").write_text("# Example\n")
        self.git("add", "README.md")
        self.git("-c", "user.email=test@example.invalid", "-c", "user.name=Test",
                 "commit", "-qm", "test")
        head = self.git("rev-parse", "HEAD").strip()
        self.task = dict(version=1, task_id=TASK, repo="example/repo", issue=1,
                         base_sha=head, agent="claude", profile=goal.PROFILE,
                         expires_at="2030-01-02T00:00:00Z", timeout_seconds=5,
                         prompt="Read README.md and report its heading")
        self.expect = dict(repo="example/repo", queue_repo="example/repo",
                           queue_issue=1, comment_id=2, author_id=3, base_sha=head)
        self.db = self.root / "journal.sqlite"
        journal.initialize(self.db)
        self.control = self.root / "control"
        owner_control.init(self.control, task_id=TASK, approval_sha256=self.digest(),
                           expires_at=self.task["expires_at"], now=NOW)
        self.exe = self.root / "fake-claude"
        self.adapter()

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.workspace), *args],
                                       text=True)

    def comment(self):
        return dict(id=2, issue_url="https://api.github.com/repos/example/repo/issues/1",
                    user={"id": 3}, created_at="2030-01-01T00:00:00Z",
                    updated_at="2030-01-01T00:00:00Z",
                    body=inspect_task.MARKER + json.dumps(self.task))

    def digest(self):
        return inspect_task.inspect_record(self.comment(), **self.expect,
            profiles=[goal.PROFILE], now=NOW)["approval_sha256"]

    def adapter(self, *, drift=False):
        code = ("#!"+sys.executable+"\nimport os,sys,pathlib,json\n"
                "assert sys.argv[1:] == "+repr(goal.goal_argv(self.exe, self.task["prompt"])[1:])+"\n"
                "assert 'GH_TOKEN' not in os.environ\n"
                "assert pathlib.Path('README.md').exists()\n"
                "assert sys.stdin.read() == ''\n")
        if drift:
            code += "pathlib.Path('README.md').write_text('modified')\n"
        code += "print(json.dumps({'type':'system','subtype':'init'}))\n"
        code += "print(json.dumps("+repr(TERMINAL)+"))\n"
        self.exe.write_text(code)
        self.exe.chmod(0o700)

    def execute(self):
        return goal.execute_goal(self.comment(), expectations=self.expect,
            approved_sha256=self.digest(), db=self.db, executable=self.exe,
            workspace=self.workspace, env=goal.smoke_environment({"PATH": os.defpath,
            "GH_TOKEN": "dummy"}), control_dir=self.control, clock=lambda: NOW)

    def test_success_private_result_and_replay_denied(self):
        # Existing tracked modifications are allowed, but must remain unchanged.
        (self.workspace / "README.md").write_text("# Existing change\n")
        out = self.execute()
        self.assertEqual((out["state"], out["outcome"]), ("COMPLETED", "GOAL_CLI_OK"))
        self.assertNotIn("synthetic report", str(out))
        path = self.control / "result.json"
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(json.loads(path.read_bytes())["result"], TERMINAL["result"])
        self.assertEqual((self.workspace / "README.md").read_text(), "# Existing change\n")
        self.assertEqual(journal.status(self.db, TASK)["outcome"], "GOAL_CLI_OK")
        with self.assertRaises(journal.JournalError):
            self.execute()

    def test_changed_task_not_approved(self):
        self.task["prompt"] += " changed"
        with self.assertRaises(journal.JournalError):
            self.execute()

    def test_control_dir_inside_workspace_denied(self):
        self.control.rename(self.workspace / "control")
        self.control = self.workspace / "control"
        with self.assertRaises(ValueError):
            self.execute()

    def test_wrong_workspace_origin_denied(self):
        self.git("remote", "set-url", "origin", "https://github.com/other/repo.git")
        with self.assertRaises(ValueError):
            self.execute()

    def test_drift_blocks_next_task(self):
        self.adapter(drift=True)
        out = self.execute()
        self.assertEqual((out["state"], out["outcome"]), ("UNCERTAIN", "WORKSPACE_DRIFT"))
        self.assertFalse((self.control / "result.json").exists())

    def test_stop_before_launch(self):
        owner_control.stop(self.control)
        with self.assertRaises(journal.JournalError):
            self.execute()

    def test_stream_contract(self):
        def stream(*events):
            return ProcessResult("EXITED", 0, b"\n".join(json.dumps(e).encode() for e in events))
        self.assertEqual(goal.classify(stream(TERMINAL))[0], "GOAL_CLI_OK")
        for events in ((TERMINAL, TERMINAL), (TERMINAL, {"type": "system"}),
                       (dict(TERMINAL, is_error=True),),
                       (dict(TERMINAL, permission_denials=[{}]),),
                       (dict(TERMINAL, num_turns=7),)):
            with self.subTest(events=events):
                self.assertEqual(goal.classify(stream(*events)), ("INVALID_RESULT", None))
        self.assertEqual(goal.classify(ProcessResult("TIMEOUT")), ("TIMEOUT", None))
        self.assertEqual(goal.classify(stream(dict(TERMINAL, result="x"*16385))),
                         ("RESULT_LIMIT", None))


if __name__ == "__main__":
    unittest.main()
