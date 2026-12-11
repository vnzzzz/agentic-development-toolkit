import copy
import importlib.util
import json
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

PATH = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher/inspect_task.py"
SPEC = importlib.util.spec_from_file_location("inspect_task", PATH)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class InspectorTests(unittest.TestCase):
    def setUp(self):
        self.task = {
            "version": 1, "task_id": "00000000-0000-4000-8000-000000000001",
            "repo": "example/demo", "issue": 7, "base_sha": "a" * 40,
            "agent": "claude", "profile": "review", "expires_at": "2030-01-02T00:00:00Z",
            "timeout_seconds": 120, "prompt": "synthetic task",
        }
        self.comment = {
            "id": 12, "issue_url": "https://api.github.com/repos/example/demo/issues/2",
            "user": {"id": 3}, "created_at": "2030-01-01T00:00:00Z",
            "updated_at": "2030-01-01T00:00:00Z",
        }
        self.args = dict(repo="example/demo", queue_issue=2, comment_id=12,
                         author_id=3, base_sha="a" * 40, profiles=["review"],
                         now=datetime(2030, 1, 1, tzinfo=timezone.utc))

    def inspect(self, task=None, comment=None):
        record = copy.deepcopy(self.comment if comment is None else comment)
        record["body"] = MODULE.MARKER + json.dumps(self.task if task is None else task)
        return MODULE.inspect_record(record, **self.args)

    def test_valid_and_digest_bound(self):
        result = self.inspect()
        self.assertEqual(result["status"], "INSPECTED_NOT_APPROVED")
        self.assertNotIn("prompt", result)
        self.assertEqual(result, self.inspect(dict(reversed(list(self.task.items())))))
        self.assertNotEqual(result["task_sha256"],
                            self.inspect(dict(self.task, prompt="changed"))["task_sha256"])

    def test_approval_bound_to_transport(self):
        original = self.inspect()
        self.args.update(queue_repo="trusted/queue", comment_id=20)
        moved = self.inspect(comment=dict(self.comment, id=20,
            issue_url="https://api.github.com/repos/trusted/queue/issues/2"))
        self.assertEqual(original["task_sha256"], moved["task_sha256"])
        self.assertNotEqual(original["approval_sha256"], moved["approval_sha256"])
        self.assertEqual(moved["queue_repo"], "trusted/queue")

    def test_invalid_fields(self):
        for change in ({"version": True}, {"issue": True}, {"base_sha": "b" * 40},
                       {"repo": "other/demo"}, {"profile": "admin"}, {"agent": "shell"},
                       {"expires_at": "2030-01-01T00:00:00Z"}, {"timeout_seconds": 0},
                       {"timeout_seconds": True}, {"prompt": ""}, {"cwd": "/"},
                       {"task_id": "not-a-uuid"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.inspect(dict(self.task, **change))

    def test_wrong_comment_identity(self):
        for change in ({"id": 13}, {"user": {"id": 4}}, {"user": {"id": True}},
                       {"issue_url": "https://api.github.com/repos/example/demo/issues/3"},
                       {"updated_at": "2030-01-01T00:00:01Z"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.inspect(comment=dict(self.comment, **change))

    def test_duplicate_fields_rejected(self):
        record = dict(self.comment, body=MODULE.MARKER + '{"version":1,"version":2}')
        with self.assertRaises(ValueError):
            MODULE.inspect_record(record, **self.args)

    def test_invalid_repo_path(self):
        for repo in ('../demo', 'example/..', './demo', 'example/.'):
            self.assertFalse(MODULE.valid_repo(repo))

    def test_cli_only_get(self):
        record = dict(self.comment, body=MODULE.MARKER + json.dumps(self.task))
        args = ["--repo", "example/demo", "--queue-issue", "2", "--comment-id", "12",
                "--author-id", "3", "--base-sha", "a" * 40, "--profile", "review"]
        with patch.object(MODULE.subprocess, "run") as run, patch("builtins.print") as emit:
            run.return_value.stdout = json.dumps(record).encode()
            self.assertEqual(MODULE.main(args), 0)
            self.assertEqual(run.call_count, 1)
            self.assertEqual(run.call_args.args[0], [
                "gh", "api", "--hostname", "github.com", "--method", "GET",
                "repos/example/demo/issues/comments/12",
            ])
            self.assertNotIn("synthetic task", str(emit.call_args))


if __name__ == "__main__":
    unittest.main()
