"""Bounded POSIX subprocess transport for a trusted, locally configured adapter.

Process-group cleanup is not an OS sandbox: a child can create another session.
No remote task may supply argv, cwd, or env. No automatic retry.
"""
import os
import selectors
import signal
import subprocess
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class ProcessResult:
    status: str
    returncode: int | None = None
    stdout: bytes = b""


def _group_exists(pid):
    try:
        os.killpg(pid, 0)
        return True
    except ProcessLookupError:
        return False


def _kill_group(process):
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    process.wait(timeout=5)


def run_process(argv, *, cwd, env, prompt, timeout_seconds, output_limit=1024 * 1024):
    """Bound input/output and runtime; return no output for ambiguous failures."""
    if (not argv or not Path(argv[0]).is_absolute()
            or not Path(cwd).is_absolute() or not isinstance(env, dict)
            or not 0 < timeout_seconds <= 14400 or not 0 < output_limit <= 16 * 1024 * 1024
            or not isinstance(prompt, bytes) or len(prompt) > 96_000):
        raise ValueError("invalid local execution parameters")
    deadline = time.monotonic() + timeout_seconds
    with tempfile.TemporaryFile() as stdin:
        stdin.write(prompt)
        stdin.seek(0)
        try:
            process = subprocess.Popen(
                argv, cwd=cwd, env=env, stdin=stdin, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL, start_new_session=True,
            )
        except OSError:
            return ProcessResult("START_FAILED")
        status = "UNCERTAIN"
        output = bytearray()
        try:
            with process.stdout, selectors.DefaultSelector() as selector:
                selector.register(process.stdout, selectors.EVENT_READ)
                while True:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        status = "TIMEOUT"
                        break
                    if not selector.select(remaining):
                        status = "TIMEOUT"
                        break
                    chunk = os.read(process.stdout.fileno(), min(65536, output_limit + 1))
                    if not chunk:
                        try:
                            process.wait(timeout=max(0, deadline - time.monotonic()))
                        except subprocess.TimeoutExpired:
                            status = "TIMEOUT"
                            break
                        if _group_exists(process.pid):
                            status = "RESIDUAL_GROUP"
                        elif process.returncode != 0:
                            status = "NONZERO"
                        else:
                            status = "EXITED"
                        break
                    output.extend(chunk)
                    if len(output) > output_limit:
                        status = "OUTPUT_LIMIT"
                        break
        finally:
            if status != "EXITED":
                _kill_group(process)
        return ProcessResult(status, process.returncode,
                             bytes(output) if status == "EXITED" else b"")
