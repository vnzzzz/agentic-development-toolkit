import importlib.util
import json
import os
import sys
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


RUNNER = load("process_runner")
CLAUDE = load("claude_smoke")


class ProcessTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.cwd = Path(self.tmp.name)

    def run_child(self, source, timeout=5, limit=1024):
        return RUNNER.run_process(
            [sys.executable, "-c", source], cwd=self.cwd, env={"PATH": os.defpath},
            prompt=b"synthetic prompt", timeout_seconds=timeout, output_limit=limit,
        )

    def test_exact_stdin_and_no_ambient_environment(self):
        from unittest.mock import patch
        with patch.dict(os.environ, {"DISPATCH_TEST_SECRET": "must-not-inherit"}):
            result = self.run_child(
                "import os,sys; assert 'DISPATCH_TEST_SECRET' not in os.environ; "
                "sys.stdout.buffer.write(sys.stdin.buffer.read())"
            )
        self.assertEqual((result.status, result.stdout), ("EXITED", b"synthetic prompt"))

    def test_nonzero_and_output_limit_discard_output(self):
        for source, expected in (
            ("print('private'); raise SystemExit(3)", "NONZERO"),
            ("print('x'*1000000)", "OUTPUT_LIMIT"),
        ):
            with self.subTest(expected=expected):
                result = self.run_child(source)
                self.assertEqual((result.status, result.stdout), (expected, b""))

    def test_timeout_kills_child_group(self):
        marker = self.cwd / "escaped.txt"
        # A descendant would create this marker if allowed to survive the timeout.
        descendant = "import time,pathlib; time.sleep(1.5); pathlib.Path('escaped.txt').touch()"
        result = self.run_child(
            "import subprocess,sys,time; subprocess.Popen([sys.executable,'-c',"
            + repr(descendant) + "]); time.sleep(10)", timeout=0.5
        )
        self.assertEqual((result.status, result.stdout), ("TIMEOUT", b""))
        time.sleep(1.6)
        self.assertFalse(marker.exists())

    def test_zero_exit_with_descendant_holding_pipe_is_not_success(self):
        result = self.run_child(
            "import subprocess,sys; subprocess.Popen([sys.executable,'-c',"
            "'import time; time.sleep(10)'])", timeout=0.5
        )
        self.assertEqual(result.status, "TIMEOUT")

    def test_stop_before_launch(self):
        result = RUNNER.run_process(
            [sys.executable, "-c", "raise SystemExit(99)"], cwd=self.cwd,
            env={"PATH": os.defpath}, prompt=b"", timeout_seconds=5,
            stop_requested=lambda: True)
        self.assertEqual((result.status, result.returncode), ("OWNER_STOP", None))

    def test_stop_during_silent_child_and_closed_stdout(self):
        for source in ("import time; time.sleep(10)",
                       "import os,time; os.close(1); time.sleep(10)"):
            with self.subTest(source=source):
                start = time.monotonic()
                result = RUNNER.run_process(
                    [sys.executable, "-c", source], cwd=self.cwd,
                    env={"PATH": os.defpath}, prompt=b"", timeout_seconds=5,
                    stop_requested=lambda: time.monotonic() - start >= 0.35)
                self.assertEqual((result.status, result.stdout), ("OWNER_STOP", b""))
                self.assertLess(time.monotonic() - start, 3)

    def test_claude_smoke_contract(self):
        argv = CLAUDE.smoke_argv("/trusted/claude")
        self.assertIn("--safe-mode", argv)
        self.assertIn("--strict-mcp-config", argv)
        self.assertEqual(argv[argv.index("--tools")+1], "")
        self.assertNotIn("--dangerously-skip-permissions", argv)
        good = {"type": "result", "subtype": "success", "is_error": False,
                "result": "DISPATCH_SMOKE_OK"}
        for payload, expected in (
            (good, "SMOKE_OK"), (dict(good, is_error=True), "INVALID_RESULT"),
            (dict(good, result="wrong"), "UNEXPECTED_RESULT"),
            ({"result": "DISPATCH_SMOKE_OK"}, "INVALID_RESULT"),
        ):
            result = self.run_child("print(" + repr(json.dumps(payload)) + ")")
            self.assertEqual(CLAUDE.classify_smoke(result), expected)
        self.assertEqual(CLAUDE.classify_smoke(self.run_child("print('not json')")),
                         "INVALID_RESULT")


if __name__ == "__main__":
    unittest.main()
