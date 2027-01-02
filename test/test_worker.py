"""Run offline. Only Git operations touch a real (temporary) repository."""

import contextlib
import io
import os
from pathlib import Path
import subprocess as sp
import tempfile
import unittest
from unittest.mock import patch

from scripts import worker


def comment(n):
    return dict(id=n * 10, issue_url=f"https://api.github.com/repos/test/unit/issues/{n}",
                user={"id": 7}, created_at="2027-01-01T00:00:10Z", updated_at="2027-01-01T00:00:10Z",
                body="/implement\nFix the test")


class LocalHub(worker.GitHub):
    def __init__(self, root, origin):
        self.root, self.url, self.repo = root, str(origin), "test/unit"
        self.env = {}
        self.comments = [comment(1)]
        self.pulls = []
        self.checks = []
        self.notices = []
        self.pushes = 0
        self.posts = 0
        self.fault = None
        self.open = True

    def remote(self, *args):
        if "clone" in args and self.fault == "clone":
            raise TimeoutError
        if "push" not in args:
            return super().remote(*args)
        self.pushes += 1
        if self.fault == "push-before":
            raise TimeoutError
        result = super().remote(*args)
        if self.fault == "push-after":
            raise TimeoutError
        return result

    def prs(self, branch):
        found = [p for p in self.pulls if p["head"]["ref"] == branch]
        for p in found:
            p["head"]["sha"] = self.head(branch)
        return found

    def api(self, path, *, items=None, post=None):
        if path.startswith("issues/comments?"):
            return self.comments
        if path.startswith("issues/comments/"):
            return next(c for c in self.comments if str(c["id"]) == path.split("/")[-1])
        if path.endswith("/comments"):
            if post:
                self.notices.append(dict(user={"login": "test[bot]"}, body=post["body"]))
                if self.fault == "notice-after":
                    raise TimeoutError
            return self.notices
        if path.startswith("issues/"):
            return {"state": "open" if self.open else "closed"}
        if path.startswith("commits/"):
            return self.checks
        if path == "pulls":
            self.posts += 1
            if self.fault == "pr-before":
                raise TimeoutError
            pr = dict(number=self.posts, state="open", user={"login": "test[bot]"},
                      head=dict(ref=post["head"], sha=self.head(post["head"]),
                                repo=dict(full_name=self.repo)),
                      base={"ref": post["base"]}, body=post["body"])
            self.pulls.append(pr)
            if self.fault == "pr-after":
                raise TimeoutError
            return pr
        raise AssertionError(path)


class WorkerTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        origin = self.root / "origin"
        origin.mkdir()
        def git(*args):
            worker.run(["git", *args], origin)
        git("init", "-b", "main")
        (origin / "src").mkdir()
        (origin / "src/code").write_text("original")
        git("add", ".")
        git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "base")
        self.hub = LocalHub(self.root, origin)
        self.base = self.hub.head("main")
        self.cfg = dict(author=7, bot="test[bot]", since="2027-01-01T00:00:00Z",
                        paths=["src"], verify=["check"], image="pinned", network="limited",
                        checks=["ci"])
        self.calls, self.checks = [], []
        self.branch = "worker/issue-1"
        self.edit = lambda work: (work / "src/code").write_text(f"edit {len(self.calls)}")
        self.scanned = []
        real = worker.run

        def run(cmd, *args, **kwargs):
            if cmd[0] == "gitleaks":
                self.scanned.append(kwargs["data"])
                if kwargs["data"] == b"reject":
                    raise sp.CalledProcessError(1, cmd)
                return b""
            return real(cmd, *args, **kwargs)
        for name, fn in [("run", run), ("docker", self.container)]:
            mock = patch.object(worker, name, fn)
            mock.start()
            self.addCleanup(mock.stop)

    def container(self, root, image, network, work, args, **kw):
        work = Path(work)
        self.assertFalse((work / ".git").exists())
        if network == "none":
            self.assertFalse(kw)
            self.assertEqual(args, ["check"])
            self.assertEqual((work / "src/code").read_bytes(), self.scanned[-1])
            (work / "src/code").write_text("verification side effect")
            return (self.checks.pop(0) if self.checks else 0), b"expected X"
        self.calls.append((args, kw["prompt"]))
        self.edit(work)
        return 0, b"private output"

    def tick(self, publish=True):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            worker.once(self.root, self.cfg, self.hub, publish)
        self.assertNotIn("private output", out.getvalue())
        self.assertEqual(self.hub.head("main"), self.base)
        return out.getvalue()

    def test_local_then_publish_same_verified_tree(self):
        self.assertIn("verified", self.tick(False))
        self.assertIsNone(self.hub.head(self.branch))
        self.assertIn("ci", self.tick())
        self.tick()
        self.assertEqual((len(self.calls), self.hub.pushes, self.hub.posts), (1, 1, 1))
        blob = self.hub.remote("-C", self.hub.url, "show", self.branch + ":src/code")
        self.assertEqual(blob, b"edit 1")

    def test_repair_same_session_and_follow_up_ci(self):
        self.checks = [1, 0]
        self.assertIn("ci", self.tick())
        first, second = self.calls
        self.assertIn("--session-id", first[0])
        self.assertIn("--resume", second[0])
        self.assertEqual(first[0][-1], second[0][-1])
        self.assertIn(b"expected X", second[1])
        self.hub.checks = [dict(head_sha=self.base, name="ci", app={"id": 15368}, conclusion="failure")]
        self.tick()
        self.assertEqual(len(self.calls), 2)
        self.hub.checks[0]["head_sha"] = self.hub.head(self.branch)
        self.assertIn("ci", self.tick())
        self.tick()
        self.assertEqual((len(self.calls), self.hub.pushes, self.hub.posts), (3, 2, 1))

    def test_reconcile_lost_push_then_lost_pr_response(self):
        self.hub.fault = "push-after"
        self.tick()
        self.hub.fault = "pr-after"
        self.tick()
        self.assertIn("ci", self.tick())
        self.assertEqual((len(self.calls), self.hub.pushes, self.hub.posts), (1, 1, 1))

    def test_unconfirmed_push_is_not_replayed(self):
        self.hub.fault = "push-before"
        self.tick()
        self.hub.fault = None
        self.assertIn("not confirmed", self.tick())
        self.assertEqual((self.hub.pushes, self.hub.posts), (1, 0))

    def test_clone_failure_recovers_without_owner_intervention(self):
        self.hub.fault = "clone"
        self.tick()
        self.assertFalse((self.root / "1").exists())
        self.hub.fault = None
        self.assertIn("ci", self.tick())
        self.assertEqual(len(self.calls), 1)

    def test_failed_notice_is_separate_and_reconciled(self):
        self.hub.comments.append(comment(2))
        self.hub.fault = "notice-after"
        self.checks = [1, 1, 1]
        self.assertIn("notice unconfirmed", self.tick())
        self.assertEqual(self.hub.pulls[0]["head"]["ref"], "worker/issue-2")
        self.tick()
        self.assertEqual(len(self.hub.notices), 1)
        self.assertNotIn("expected X", self.hub.notices[0]["body"])

    def test_policy_change_does_not_reuse_old_result(self):
        self.tick(False)
        self.cfg["paths"] = ["docs"]
        self.assertIn("policy changed", self.tick())
        self.assertEqual(self.hub.pushes, 0)

    def test_symlink_cannot_be_published(self):
        self.edit = lambda work: (work / "src/link").symlink_to("/tmp")
        self.assertIn("unsafe entry", self.tick())
        self.assertEqual(self.hub.pushes, 0)

    def test_unconfirmed_pr_does_not_block_second_issue(self):
        self.hub.fault = "pr-before"
        self.tick()
        self.hub.fault = None
        self.hub.comments.append(comment(2))
        self.assertIn("not confirmed", self.tick())
        self.assertEqual(self.hub.posts, 2)
        self.assertEqual(self.hub.pulls[0]["head"]["ref"], "worker/issue-2")

    def test_stop_after_implementation(self):
        self.edit = lambda work: ((work / "src/code").write_text("change"),
                                  (self.root / "STOP").touch())
        self.tick()
        self.assertEqual(self.hub.pushes, 0)

    def test_interruption_preserves_untracked_work(self):
        def edit(work):
            (work / "src/new").write_text("draft")
            raise TimeoutError
        self.edit = edit
        self.tick()
        self.tick()
        self.assertEqual(len(self.calls), 1)
        self.assertEqual((self.root / "1/work/src/new").read_text(), "draft")

    def test_no_admission_for_old_edited_or_foreign_requests(self):
        now = comment(1)
        self.hub.comments = [now | {"user": {"id": 8}}, now | {"updated_at": "later"},
                             now | {"created_at": "2025", "updated_at": "2025"},
                             now | {"body": "please /implement\nedit"}]
        self.assertEqual(self.tick(), "")
        self.assertFalse(self.calls)

    def test_closed_issue_or_competing_branch_prevents_publish(self):
        self.tick(False)
        self.hub.open = False
        self.assertIn("closed", self.tick())
        self.hub.open = True
        self.hub.remote("-C", self.hub.url, "branch", self.branch)
        self.assertIn("branch changed", self.tick())
        self.assertEqual(self.hub.pushes, 0)

    def test_failing_independent_check_is_bounded(self):
        self.checks = [1, 1, 1]
        self.assertIn("limit", self.tick())
        self.tick()
        self.assertEqual((len(self.calls), self.hub.pushes), (3, 0))

    def test_reject_unscanned_output(self):
        self.edit = lambda work: (work / "src/code").write_text("reject")
        self.tick()
        self.assertEqual(self.hub.pushes, 0)

    def test_hidden_and_out_of_scope_files_block_whole_change(self):
        def edit(work):
            (work / "src/code").write_text("change")
            (work / "src/.env").write_text("ignored?")
            (work / "Makefile").write_text("out of scope")
        self.edit = edit
        self.assertIn("scope", self.tick())
        self.assertEqual(self.hub.pushes, 0)


@unittest.skipUnless(os.environ.get("WORKER_TEST_IMAGE"), "requires a local Docker image")
class ContainerTest(unittest.TestCase):
    def test_mounts_and_separate_environments(self):
        image = os.environ["WORKER_TEST_IMAGE"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            work, home = root / "work", root / "session"
            work.mkdir()
            home.mkdir()
            common = """
                test "$(id -u)" != 0
                test ! -S /var/run/docker.sock
                test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}${DATABASE_URL+x}${WORKER_GITHUB_TOKEN+x}"
                test ! -w /
            """
            with patch.dict(os.environ, {k: "" for k in (
                    "CLAUDE_CODE_OAUTH_TOKEN", "WORKER_GITHUB_TOKEN", "GITHUB_TOKEN",
                    "GH_TOKEN", "DATABASE_URL")}):
                code, _ = worker.docker(root, image, "none", work, ["sh", "-ec", common + """
                    test "${CLAUDE_CODE_OAUTH_TOKEN+x}" = x
                    echo data > /session/state
                    cat > /work/result
                """], home=home, prompt=b"request")
            self.assertEqual(code, 0)
            self.assertEqual((work / "result").read_bytes(), b"request")
            code, _ = worker.docker(root, image, "none", work, ["sh", "-ec", common + """
                test -z "${CLAUDE_CODE_OAUTH_TOKEN+x}"
                test ! -e /session/state
            """])
            self.assertEqual(code, 0)


if __name__ == "__main__":
    unittest.main()
