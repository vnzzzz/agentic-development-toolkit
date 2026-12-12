import os
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3] / "src/agent-dev/dispatcher"
sys.path.insert(0, str(ROOT))
import owner_control as ctl

TASK = "6b90c027-ea3c-4b82-96d7-121220260001"
DIGEST = "a" * 64
NOW = datetime(2026, 12, 12, tzinfo=timezone.utc)


class OwnerControlTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name) / "control"
        ctl.init(self.path, task_id=TASK, approval_sha256=DIGEST,
                 expires_at="2026-12-13T00:00:00Z", now=NOW)

    def stopped(self, digest=DIGEST, clock=lambda: NOW):
        return ctl.stopped(self.path, task_id=TASK, approval_sha256=digest, clock=clock)

    def test_exact_permit_and_expiry(self):
        self.assertFalse(self.stopped())
        self.assertTrue(self.stopped("b" * 64))
        self.assertTrue(self.stopped(clock=lambda: datetime(2026, 12, 13, tzinfo=timezone.utc)))

    def test_stop_latches_and_cannot_reinitialize(self):
        ctl.stop(self.path)
        ctl.stop(self.path)
        self.assertTrue(self.stopped())
        with self.assertRaises(FileExistsError):
            ctl.init(self.path, task_id=TASK, approval_sha256=DIGEST,
                     expires_at="2026-12-13T00:00:00Z", now=NOW)

    def test_missing_or_unsafe_control_fails_closed(self):
        os.chmod(self.path / "permit.json", 0o644)
        self.assertTrue(self.stopped())
        (self.path / "permit.json").unlink()
        self.assertTrue(self.stopped())
        (self.path / "permit.json").symlink_to("/dev/null")
        self.assertTrue(self.stopped())


if __name__ == "__main__":
    unittest.main()
