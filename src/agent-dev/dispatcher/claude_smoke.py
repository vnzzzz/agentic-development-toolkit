"""Claude Code smoke adapter; no task tools, no real-data execution.

The installed CLI owns authentication. Use only an isolated, trusted smoke
environment. These flags are not a security boundary against a compromised CLI.
The caller must supply the executable, workspace and environment locally.
"""
import json


def smoke_argv(executable):
    return [str(executable), "--print", "--output-format", "json",
            "--permission-mode", "dontAsk", "--tools", "", "--strict-mcp-config",
            "--safe-mode", "--no-session-persistence"]


def classify_smoke(process):
    """Do not confuse exit zero, invalid output or Claude's error with success."""
    if process.status != "EXITED":
        return process.status
    try:
        data = json.loads(process.stdout)
    except (ValueError, RecursionError):
        return "INVALID_RESULT"
    if (not isinstance(data, dict) or data.get("type") != "result"
            or data.get("subtype") != "success" or data.get("is_error") is not False
            or not isinstance(data.get("result"), str)):
        return "INVALID_RESULT"
    if data["result"].strip() != "DISPATCH_SMOKE_OK":
        return "UNEXPECTED_RESULT"
    return "SMOKE_OK"
