import sys
import tempfile
import unittest
from unittest.mock import patch
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"
sys.path.insert(0, str(ROOT))

from result_publisher import PublishError, publish, require_app_session, verify_publisher

TASK = "6b90c027-ea3c-4b82-96d7-121220260001"
REPO = "owner/repo"
URL = "https://api.github.com/repos/owner/repo/issues/50"


class PublisherTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.journal = Path(self.tmp.name) / "journal.sqlite"
        self.journal.write_bytes(b"unchanged")
        self.row = dict(task_id=TASK, repo=REPO, queue_repo=REPO, comment_id=123,
                        task_sha256="a"*64, approval_sha256="b"*64,
                        state="COMPLETED", outcome="SMOKE_OK",
                        reserved_at="2026-12-12T02:01:38+00:00",
                        finished_at="2026-12-12T02:01:42+00:00")
        self.report = dict(self.row, queue_issue=50)
        self.comments = []
        self.posts = 0

    def post(self, repo, issue, body):
        self.posts += 1
        record = dict(id=456, body=body, user={"id": 42}, issue_url=URL,
                      created_at="2026-12-12T02:01:43Z",
                      updated_at="2026-12-12T02:01:43Z")
        self.comments.append(record)
        return record

    def run_publish(self, post=None):
        return publish(self.row, self.report, journal=self.journal,
                       publisher_id=42, list_comments=lambda *_: self.comments,
                       create_comment=post or self.post, verify_identity=lambda *_: None)

    def test_post_then_reconcile_without_duplicate(self):
        self.assertEqual(self.run_publish()["comment_id"], 456)
        self.assertEqual(self.run_publish()["comment_id"], 456)
        self.assertEqual(self.posts, 1)
        self.assertEqual(self.journal.read_bytes(), b"unchanged")

    def test_ambiguous_post_success_is_reconciled(self):
        def ambiguous(*args):
            self.post(*args)
            raise TimeoutError()
        self.assertEqual(self.run_publish(ambiguous)["comment_id"], 456)
        self.assertEqual(self.posts, 1)

    def test_unresolved_intent_never_reposts(self):
        def lost(*args):
            self.posts += 1
            raise TimeoutError()
        with self.assertRaises(PublishError):
            self.run_publish(lost)
        with self.assertRaises(PublishError):
            self.run_publish()
        self.assertEqual(self.posts, 1)

    def test_untrusted_actor_not_accepted(self):
        self.run_publish()
        self.comments[0]["user"]["id"] = 99
        with self.assertRaises(PublishError):
            self.run_publish()
        self.assertEqual(self.posts, 1)

    def test_conflicting_result_rejected(self):
        self.run_publish()
        self.comments[0]["body"] = self.comments[0]["body"].replace("SMOKE_OK", "OTHER")
        with self.assertRaises(PublishError):
            self.run_publish()
        self.assertEqual(self.posts, 1)

    def test_wrong_publisher_identity_never_posts(self):
        def wrong(*_):
            raise PublishError("identity mismatch")
        with self.assertRaises(PublishError):
            publish(self.row, self.report, journal=self.journal, publisher_id=42,
                    list_comments=lambda *_: self.comments, create_comment=self.post,
                    verify_identity=wrong)
        self.assertEqual(self.posts, 0)
        self.assertEqual(list(self.journal.parent.iterdir()), [self.journal])

    def test_wrong_digest_or_nonterminal_never_posts(self):
        self.report["approval_sha256"] = "c"*64
        with self.assertRaises(PublishError):
            self.run_publish()
        self.report["approval_sha256"] = self.row["approval_sha256"]
        self.row["state"] = "RESERVED"
        with self.assertRaises(PublishError):
            self.run_publish()
        self.assertEqual(self.posts, 0)


class AppSessionTests(unittest.TestCase):
    def setUp(self):
        self.env = {"AGENT_GITHUB_PROFILE": "dispatcher",
                    "AGENT_GITHUB_REPOSITORY": REPO,
                    "AGENT_GITHUB_BOT_ID": "42",
                    "AGENT_GITHUB_BOT_LOGIN": "dispatcher[bot]"}

    def test_session_rejects_worker_profile_ambient_token_and_wrong_scope(self):
        require_app_session(42, REPO, env=self.env)
        for override in ({"AGENT_GITHUB_PROFILE": "claude"},
                         {"GH_TOKEN": "not-a-real-token"},
                         {"GITHUB_ENTERPRISE_TOKEN": "not-a-real-token"},
                         {"AGENT_GITHUB_REPOSITORY": "other/repo"},
                         {"AGENT_GITHUB_BOT_ID": "43"},
                         {"AGENT_GITHUB_BOT_LOGIN": "human"}):
            with self.subTest(override=list(override)):
                with self.assertRaises(PublishError):
                    require_app_session(42, REPO, env={**self.env, **override})

    def test_token_scope_requires_exact_single_repository(self):
        with patch.dict("os.environ", self.env, clear=True):
            with patch("result_publisher.gh_json", return_value={
                "total_count": 1, "repositories": [{"full_name": REPO}]
            }) as gh:
                verify_publisher(42, REPO)
                gh.assert_called_once_with("--method", "GET",
                                           "installation/repositories?per_page=100")
            for result in ({"total_count": 2, "repositories": [{"full_name": REPO}]},
                           {"total_count": 1, "repositories": [{"full_name": "other/repo"}]},
                           {"total_count": 1, "repositories": []}):
                with patch("result_publisher.gh_json", return_value=result):
                    with self.assertRaises(PublishError):
                        verify_publisher(42, REPO)


if __name__ == "__main__":
    unittest.main()
