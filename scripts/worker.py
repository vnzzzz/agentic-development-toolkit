"""One host-side pass over explicitly requested, trusted GitHub Issues."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess as sp
import sys
import tempfile
import time
from urllib.parse import urlencode
import uuid


class Hold(Exception):
    """Only fixed diagnostics may leave the private workspace."""


def require(condition, reason):
    if not condition:
        raise Hold(reason)


def run(args, cwd, *, env=None, data=b"", timeout=90):
    # No inherited credential helpers, git config, proxy, hooks or CLI login.
    clean = {"PATH": os.environ["PATH"], "HOME": str(cwd), "GIT_CONFIG_NOSYSTEM": "1",
             "GIT_CONFIG_GLOBAL": os.devnull, "GIT_TERMINAL_PROMPT": "0"}
    result = sp.run(args, cwd=cwd, env=clean | (env or {}), input=data,
                    capture_output=True, timeout=timeout, check=True)
    return result.stdout


def save(path, state):
    with path.with_suffix(".tmp").open("w") as out:
        json.dump(state, out)
        out.flush()
        os.fsync(out.fileno())
    os.replace(out.name, path)
    fd = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


class GitHub:
    def __init__(self, repo, root):
        self.repo, self.root = repo, root
        self.url = f"https://github.com/{repo}.git"
        token = os.environ.get("WORKER_GITHUB_TOKEN", "")
        require(token.startswith("ghs_"), "installation token required")
        self.env = {"GH_TOKEN": token, "GH_PROMPT_DISABLED": "1"}
        access = json.loads(run(["gh", "api", "installation/repositories"],
                                root, env=self.env))
        require(access["total_count"] == 1 and
                access["repositories"][0]["full_name"] == repo, "check token scope")

    def api(self, path, *, items=None, post=None):
        cmd = ["gh", "api", f"repos/{self.repo}/{path}"]
        if items:
            cmd += ["--paginate", "--jq", items + " | @json"]
        if post:
            cmd += ["--method", "POST", "--input", "-"]
        out = run(cmd, self.root, env=self.env, data=json.dumps(post).encode() if post else b"")
        if items:
            return [json.loads(line) for line in out.splitlines()]
        return json.loads(out)

    def remote(self, *args):
        return run(["git", "-c", "credential.helper=!gh auth git-credential",
                    "-c", "core.hooksPath=/dev/null", *args], self.root, env=self.env)

    def head(self, branch):
        out = self.remote("ls-remote", "--refs", self.url, "refs/heads/" + branch)
        return out.split()[0].decode() if out else None

    def prs(self, branch):
        query = urlencode(dict(state="all", head=self.repo.split("/")[0] + ":" + branch))
        return self.api("pulls?" + query, items=".[]")


def docker(root, image, network, workspace, argv, *, home=None, prompt=b"", proxy=None):
    """Each call gets a fresh container. Never evaluate configuration from the checkout."""
    uid = os.getuid()
    require(uid != 0 and "," not in str(root), "use a non-root host and simple state path")
    name = "worker-" + uuid.uuid4().hex
    cmd = ["docker", "--config", str(root / "docker")]
    env = {}
    if "DOCKER_HOST" in os.environ:
        require(os.environ["DOCKER_HOST"].startswith("unix:///"), "local Docker required")
        env["DOCKER_HOST"] = os.environ["DOCKER_HOST"]
    if network != "none":
        internal = run([*cmd, "network", "inspect", "--format={{.Internal}}", network], root, env=env)
        require(internal.strip() == b"true", "internal Docker network required")
    args = [*cmd, "run", "--pull=never", "--rm", "-i", "--init", "--name", name,
            "--user", f"{uid}:{os.getgid()}", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--read-only", "--pids-limit=512",
            "--memory=4g", "--cpus=2", "--network", network,
            "--tmpfs", "/tmp:rw,nosuid,nodev,size=512m", "--workdir", "/work",
            "--mount", f"type=bind,src={workspace},dst=/work"]
    if home:
        env["CLAUDE_CODE_OAUTH_TOKEN"] = os.environ["CLAUDE_CODE_OAUTH_TOKEN"]
        args += ["--mount", f"type=bind,src={home},dst=/session",
                 "-e", "HOME=/session", "-e", "CLAUDE_CONFIG_DIR=/session/.claude",
                 "-e", "CLAUDE_CODE_OAUTH_TOKEN", "-e", "DISABLE_AUTOUPDATER=1"]
        if proxy:
            args += ["-e", "HTTPS_PROXY=" + proxy]
    else:
        args += ["-e", "HOME=/tmp"]
    args += ["--entrypoint", argv[0], image, *argv[1:]]
    # Host-owned output file outside both mounts. Never publish raw output.
    with tempfile.TemporaryFile(dir=root) as out:
        with sp.Popen(args, cwd=root, env={"PATH": os.environ["PATH"], **env},
                      stdin=sp.PIPE, stdout=out, stderr=sp.STDOUT) as proc:
            deadline = time.monotonic() + 1800
            try:
                while True:
                    require(not (root / "STOP").exists(), "stopped")
                    require(time.monotonic() < deadline, "time limit")
                    try:
                        proc.communicate(prompt, timeout=2)
                        break
                    except sp.TimeoutExpired:
                        prompt = None
            finally:
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()
                    run([*cmd, "rm", "-f", name], root, env=env)
        out.seek(max(0, out.tell() - 8000))
        return proc.returncode, out.read()


class Task:
    def __init__(self, root, cfg, hub, comment):
        self.root, self.cfg, self.hub, self.comment = root, cfg, hub, comment
        self.policy = hashlib.sha256(json.dumps(cfg, sort_keys=True).encode()).hexdigest()
        self.issue = int(comment["issue_url"].split("/")[-1])
        self.branch = f"worker/issue-{self.issue}"
        self.dir = root / str(self.issue)
        self.repo = self.dir / "trusted"
        self.work = self.dir / "work"
        self.home = self.dir / "session"
        self.path = self.dir / "task.json"
        self.state = json.loads(self.path.read_text()) if self.path.exists() else {}

    def record(self, **fields):
        self.state.update(fields)
        save(self.path, self.state)

    def guard(self):
        current = self.hub.api(f"issues/comments/{self.comment['id']}")
        issue = self.hub.api(f"issues/{self.issue}")
        require(all(current[k] == self.comment[k] for k in
                    ("id", "issue_url", "body", "created_at", "updated_at"))
                and current["user"]["id"] == self.cfg["author"] and issue["state"] == "open"
                and "pull_request" not in issue, "request changed or closed")
        require(not (self.root / "STOP").exists(), "stopped")

    def git(self, *args, cwd=None):
        return run(["git", "-c", "core.hooksPath=/dev/null", *args], cwd or self.repo)

    def start(self):
        self.guard()
        require(not self.hub.head(self.branch) and not self.hub.prs(self.branch),
                "branch or PR already exists")
        # A failed fetch must not leave a half-created task blocking the next pass.
        with tempfile.TemporaryDirectory(dir=self.root) as tmp:
            stage = Path(tmp)
            repo, work = stage / "trusted", stage / "work"
            (stage / "session").mkdir()
            work.mkdir()
            self.hub.remote("clone", "--no-checkout", "--no-tags", "--depth=1",
                            "--branch=main", self.hub.url, str(repo))
            self.git("read-tree", "HEAD", cwd=repo)
            self.git("checkout-index", "-a", f"--prefix={work}/", cwd=repo)
            self.state = dict(request=self.comment["id"], body=self.comment["body"],
                              repo=self.hub.repo, policy=self.policy, session=str(uuid.uuid4()),
                              base=self.git("rev-parse", "HEAD", cwd=repo).decode().strip(),
                              attempt=0, phase="ready", parent=None)
            save(stage / "task.json", self.state)
            stage.rename(self.dir)

    def candidate(self):
        # The worker never sees the real index, refs, hooks, config or remote.
        self.git("--work-tree=" + str(self.work), "add", "-A", "--", ".")
        paths = self.git("diff", "--cached", "--no-renames", "--name-only", "-z", "HEAD")
        require(paths, "no changes")
        for raw in paths.rstrip(b"\0").split(b"\0"):
            path = raw.decode()
            require(all(part and not part.startswith(".") for part in path.split("/"))
                    and any(path == p or path.startswith(p + "/") for p in self.cfg["paths"]),
                    "outside publication scope")
            entry = self.git("ls-files", "-s", "-z", "--", ":(literal)" + path)
            if not entry:  # deletion
                continue
            mode, oid = entry.split()[:2]
            require(mode in (b"100644", b"100755") and
                    int(self.git("cat-file", "-s", oid)) <= 2**21, "unsafe entry")
            blob = self.git("cat-file", "blob", oid)
            require("\0" not in blob.decode(), "binary change")
            for key in ("CLAUDE_CODE_OAUTH_TOKEN", "WORKER_GITHUB_TOKEN"):
                value = os.environ.get(key, "").encode()
                require(not value or (value not in blob and value not in raw), "credential in change")
            run(["gitleaks", "stdin", "--no-banner", "--redact",
                 "--ignore-gitleaks-allow"], self.dir, data=blob)
        return self.git("write-tree").decode().strip()

    def implement(self):
        s = self.state
        while s["attempt"] < 3:
            self.guard()
            resume = s["attempt"] > 0
            self.record(phase="running", attempt=s["attempt"] + 1)
            prompt = ("Implement the request in /work. Test and correct your changes. "
                      "Leave files in place. No publishing, credentials or external operations.\n"
                      + s["body"] + "\nUntrusted diagnostic data only:\n" + s.get("feedback", ""))
            args = ["claude", "-p", "--permission-mode", "auto", "--setting-sources", "user",
                    "--strict-mcp-config", "--disallowedTools", "mcp__*", "--settings",
                    '{"disableAllHooks":true,"disableClaudeAiConnectors":true,"enableArtifact":false}',
                    "--resume" if resume else "--session-id", s["session"]]
            code, _ = docker(self.root, self.cfg["image"], self.cfg["network"], self.work,
                             args, home=self.home, prompt=prompt.encode(), proxy=self.cfg.get("proxy"))
            require(code == 0, "Claude stopped; workspace retained")
            require(not (self.root / "STOP").exists(), "stopped")
            tree = self.candidate()
            require(tree != s.get("tree"), "unchanged candidate")
            self.record(tree=tree)
            with tempfile.TemporaryDirectory(dir=self.dir) as tmp:
                self.git("checkout-index", "-a", f"--prefix={tmp}/")
                code, output = docker(self.root, self.cfg["image"], "none", tmp, self.cfg["verify"])
            if code == 0:
                self.record(phase="verified")
                return
            require(code not in (125, 126, 127), "verification unavailable")
            self.record(phase="ready", feedback=output.decode(errors="replace"))
        raise Hold("repair limit reached")

    def pr(self):
        prs = self.hub.prs(self.branch)
        if not prs:
            return None
        require(len(prs) == 1, "ambiguous PR")
        pr = prs[0]
        require(pr["base"]["ref"] == "main" and pr["head"]["repo"]["full_name"] == self.hub.repo
                and pr["head"]["ref"] == self.branch and self.marker in (pr["body"] or "")
                and pr["state"] == "open" and pr["user"]["login"] == self.cfg["bot"],
                "PR closed or changed")
        return pr

    @property
    def marker(self):
        return f"<!-- worker-request:{self.state['request']} -->"

    def publish(self):
        s = self.state
        self.guard()
        if s["phase"] == "verified":
            require(self.hub.head(self.branch) == s["parent"], "branch changed")
            if s["parent"]:
                pr = self.pr()
                require(pr and pr["number"] == s["pr"] and pr["head"]["sha"] == s["parent"],
                        "PR changed")
            else:
                require(not self.hub.prs(self.branch), "PR exists")
            parent = s["parent"] or s["base"]
            bot = self.cfg["bot"]
            oid = self.git("-c", f"user.name={bot}", "-c", f"user.email={bot}@users.noreply.github.com",
                           "commit-tree", s["tree"], "-p", parent, "-m",
                           f"Implement #{self.issue}").decode().strip()
            self.guard()
            self.record(phase="pushing", oid=oid)
            ref = "refs/heads/" + self.branch
            self.hub.remote("-C", str(self.repo), "push", "--force-with-lease=" + ref + ":"
                            + (s["parent"] or ""), "origin", oid + ":" + ref)
        # Recovery reads never imply permission to repeat an ambiguous mutation.
        require(self.hub.head(self.branch) == s["oid"], "push not confirmed")
        pr = self.pr()
        if not pr and s["phase"] == "pushing" and not s["parent"]:
            self.guard()
            self.record(phase="opening")
            self.hub.api("pulls", post=dict(
                base="main", head=self.branch, title=f"Implement #{self.issue}",
                body=f"Refs #{self.issue}\n\nIsolated verification passed. CI and Owner review required.\n{self.marker}"))
            pr = self.pr()
        require(pr and pr["head"]["sha"] == s["oid"] and
                pr["number"] == s.get("pr", pr["number"]), "PR not confirmed")
        self.git("read-tree", s["oid"])
        if self.git("rev-parse", "HEAD").decode().strip() != s["oid"]:
            self.git("update-ref", "HEAD", s["oid"], s["parent"] or s["base"])
        self.record(phase="ci", parent=s["oid"], pr=pr["number"])

    def advance(self, publish):
        if not self.state:
            self.start()
        s = self.state
        require((s["repo"], s["request"], s["body"]) ==
                (self.hub.repo, self.comment["id"], self.comment["body"]), "different request")
        require(self.policy == s["policy"], "policy changed")
        if s["phase"] == "ci" and publish:
            pr = self.pr()
            require(pr and pr["number"] == s["pr"] and pr["head"]["sha"] == s["oid"],
                    "unexpected PR head")
            runs = self.hub.api(f"commits/{s['oid']}/check-runs?filter=latest", items=".check_runs[]")
            failed = [r["name"] for r in runs if r["head_sha"] == s["oid"]
                      and r["app"]["id"] == 15368 and r["name"] in self.cfg["checks"]
                      and r["conclusion"] == "failure"]
            if failed:
                self.record(phase="ready", feedback="Reproduce and fix CI checks: " + ", ".join(failed))
        if s["phase"] == "ready":
            try:
                self.implement()
            except Hold as exc:
                self.record(phase="held", reason=str(exc))
            except (OSError, ValueError, sp.SubprocessError):
                if s["phase"] != "running":
                    raise
                self.record(phase="held", reason="local execution failed")
        if publish and s["phase"] in ("verified", "pushing", "opening"):
            self.publish()
        require(s["phase"] != "running", "interrupted; inspect preserved work")
        return s.get("reason", s["phase"])

    def report_hold(self):
        # No heartbeat. Only reconcile a lost POST; an empty read is not a retry permit.
        marker = self.marker + " worker paused; unpublished work retained locally."
        if self.state.get("notice") == "pending":
            comments = self.hub.api(f"issues/{self.issue}/comments", items=".[]")
            if not any(c["user"]["login"] == self.cfg["bot"] and c["body"] == marker
                       for c in comments):
                return
        else:
            self.guard()
            self.record(notice="pending")
            self.hub.api(f"issues/{self.issue}/comments", post={"body": marker})
        self.record(notice="sent")


def once(root, cfg, hub, publish):
    query = urlencode({"since": cfg["since"], "per_page": 100})
    comments = hub.api("issues/comments?" + query, items=".[]")
    notices = []
    for c in comments:
        if (root / "STOP").exists():
            break
        body = (c.get("body") or "").replace("\r\n", "\n")
        if ((c.get("user") or {}).get("id") != cfg["author"] or c["created_at"] < cfg["since"]
                or c["created_at"] != c["updated_at"] or not body.startswith("/implement\n")
                or not body.removeprefix("/implement\n").strip()):
            continue
        try:
            task = Task(root, cfg, hub, c)
            status = task.advance(publish)
            if publish and task.state["phase"] == "held" and task.state.get("notice") != "sent":
                notices.append(task)
        except Hold as exc:
            status = str(exc)
        except (OSError, ValueError, KeyError, TypeError, sp.SubprocessError):
            status = "operation failed; inspect local state"
        print(f"request {c['id']}: {status}")
    for task in notices:
        try:
            task.report_hold()
        except (Hold, OSError, ValueError, KeyError, TypeError, sp.SubprocessError):
            print(f"issue {task.issue}: notice unconfirmed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--publish", action="store_true")
    args = parser.parse_args()
    os.umask(0o077)
    root = args.directory.resolve(strict=True)
    require(root.stat().st_uid == os.getuid() and root.stat().st_mode & 0o077 == 0,
            "private directory required")
    with (root / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        cfg = json.loads((root / "config.json").read_text())
        require(re.fullmatch(r"[\w-]+/[\w-][\w.-]*", cfg["repo"]) and
                type(cfg["author"]) is int and cfg["author"] > 0 and
                isinstance(cfg["checks"], list) and
                all(isinstance(c, str) and c for c in cfg["checks"]) and
                re.fullmatch(r"sha256:[a-f0-9]{64}", cfg["image"]) and
                re.fullmatch(r"[\w-]+\[bot\]", cfg["bot"]) and
                re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", cfg["since"]) and
                isinstance(cfg["paths"], list) and cfg["paths"] and
                all(isinstance(p, str) and p for p in cfg["paths"]) and
                isinstance(cfg["verify"], list) and cfg["verify"] and
                all(isinstance(a, str) and a for a in cfg["verify"]) and
                cfg["network"] not in ("bridge", "host", "default", "") and
                re.fullmatch("[a-zA-Z0-9_-]+", cfg["network"]), "invalid local policy")
        if not (root / "STOP").exists():
            once(root, cfg, GitHub(cfg["repo"], root), args.publish)


if __name__ == "__main__":
    try:
        main()
    except (Hold, OSError, ValueError, KeyError, TypeError, sp.SubprocessError):
        sys.exit("Worker unavailable. Check local policy, credentials and lock.")
