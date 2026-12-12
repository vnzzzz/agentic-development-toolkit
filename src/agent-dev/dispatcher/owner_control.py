"""Local one-shot Owner permit and irreversible stop latch.

Controller-side only. No remote input can create a permit or clear a stop.
Same-UID agents can bypass filesystem permissions; this is not isolation.
A stop is cooperative at the controller, followed by process-group cleanup.
"""
import argparse
import json
import os
import re
import stat
import sys
from datetime import datetime, timezone
from pathlib import Path
from uuid import UUID

from inspect_task import unique_object


class ControlError(RuntimeError):
    pass


def directory(path):
    path = Path(path)
    if not path.is_absolute() or path.resolve(strict=True) != path:
        raise ControlError("absolute non-symlink control directory required")
    info = path.stat()
    if (not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid()
            or stat.S_IMODE(info.st_mode) != 0o700):
        raise ControlError("private owner-controlled directory required")
    return path


def read_private(path, *, limit=4096):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid()
                or stat.S_IMODE(info.st_mode) != 0o600 or info.st_size > limit):
            raise ControlError("invalid owner control file")
        data = stream.read(limit + 1)
    if len(data) > limit:
        raise ControlError("oversized owner control file")
    return data


def write_once(path, data):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "wb") as stream:
        stream.write(data)
        stream.flush()
        os.fsync(stream.fileno())
    fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def validate_permit(record, now):
    if (not isinstance(record, dict)
            or set(record) != {"version", "task_id", "approval_sha256", "expires_at"}
            or type(record["version"]) is not int or record["version"] != 1
            or not isinstance(record["task_id"], str)
            or str(UUID(record["task_id"])) != record["task_id"]
            or not isinstance(record["approval_sha256"], str)
            or not re.fullmatch(r"[0-9a-f]{64}", record["approval_sha256"])
            or not isinstance(record["expires_at"], str)
            or not re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z", record["expires_at"])
            or now.tzinfo is None):
        raise ControlError("invalid owner permit")
    expiry = datetime.strptime(record["expires_at"], "%Y-%m-%dT%H:%M:%SZ").replace(
        tzinfo=timezone.utc)
    if expiry <= now:
        raise ControlError("owner permit expired")
    return record


def init(path, *, task_id, approval_sha256, expires_at, now):
    record = validate_permit(dict(version=1, task_id=task_id,
                                  approval_sha256=approval_sha256,
                                  expires_at=expires_at), now)
    path = Path(path)
    if not path.is_absolute() or path.parent.resolve(strict=True) != path.parent:
        raise ControlError("absolute non-symlink parent required")
    path.mkdir(mode=0o700, exist_ok=False)
    write_once(directory(path) / "permit.json", json.dumps(record, sort_keys=True).encode())


def stop(path):
    path = directory(path)
    try:
        write_once(path / "STOP", b"OWNER_STOP\n")
    except FileExistsError:
        pass  # latch remains set, never remove or replace it


def check(path, *, task_id, approval_sha256, now):
    path = directory(path)
    if os.path.lexists(path / "STOP"):
        raise ControlError("owner stop requested")
    permit = validate_permit(json.loads(read_private(path / "permit.json"),
                                        object_pairs_hook=unique_object), now)
    if permit["task_id"] != task_id or permit["approval_sha256"] != approval_sha256:
        raise ControlError("owner permit mismatch")
    return permit


def stopped(path, *, task_id, approval_sha256, clock):
    try:
        check(path, task_id=task_id, approval_sha256=approval_sha256, now=clock())
    except (ControlError, OSError, ValueError, TypeError, RecursionError):
        return True
    return False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="action", required=True)
    for action in ("init", "stop", "check"):
        p = sub.add_parser(action)
        p.add_argument("--control-dir", type=Path, required=True)
        if action != "stop":
            p.add_argument("--task-id", required=True)
            p.add_argument("--approval-sha256", required=True)
        if action == "init":
            p.add_argument("--expires-at", required=True)
    args = parser.parse_args()
    try:
        os.umask(0o077)
        now = datetime.now(timezone.utc)
        if args.action == "init":
            init(args.control_dir, task_id=args.task_id,
                 approval_sha256=args.approval_sha256, expires_at=args.expires_at, now=now)
            print("OWNER_PERMIT_CREATED")
        elif args.action == "stop":
            stop(args.control_dir)
            print("OWNER_STOP_LATCHED")
        else:
            check(args.control_dir, task_id=args.task_id,
                  approval_sha256=args.approval_sha256, now=now)
            print("OWNER_PERMIT_ACTIVE")
        return 0
    except (ControlError, OSError, ValueError, TypeError, RecursionError):
        print("OWNER_CONTROL_REJECTED", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
