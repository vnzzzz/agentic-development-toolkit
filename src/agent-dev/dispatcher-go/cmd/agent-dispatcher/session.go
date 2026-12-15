package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// An opt-in catalog of exact local commits, not permission to fetch arbitrary
// code or accept a remote workspace path. A fresh worktree is kept per task.
func validateSession(p Policy) error {
	if !sessionMode(p) {
		return nil
	}
	if len(p.ApprovedBranches) != 0 {
		return validateBranchScope(p)
	}
	if len(p.ApprovedHeads) > 32 || p.MaxTasks < 1 || p.MaxTasks > 32 {
		return errors.New("worktree session requires bounded catalog and task count")
	}
	seen := map[string]bool{}
	for _, head := range p.ApprovedHeads {
		if !shaRE.MatchString(head) || seen[head] {
			return errors.New("invalid approved head catalog")
		}
		seen[head] = true
	}
	return nil
}

func approvedHead(p Policy, current, requested string) bool {
	if len(p.ApprovedHeads) == 0 {
		return current == requested
	}
	for _, head := range p.ApprovedHeads {
		if head == requested {
			return true
		}
	}
	return false
}

// Git-specific restrictions are defense in depth; trusted local config and
// checkout filters are still required. This is not a network or OS sandbox.
func sessionGit(ctx context.Context, workspace string, args ...string) ([]byte, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	env := append(agentEnv(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0")
	prefix := []string{"--no-optional-locks", "-C", workspace,
		"-c", "core.hooksPath=/dev/null", "-c", "submodule.recurse=false"}
	return runCommand(ctx, 120*time.Second, 16<<20, workspace, env, nil, path,
		append(prefix, args...)...)
}

func prepareTaskWorkspace(ctx context.Context, dir string, p Policy, t Task) (Policy, error) {
	if !sessionMode(p) || !sessionTaskAllowed(p, t) ||
		!idRE.MatchString(t.ID) || ctx.Err() != nil || !allowed(dir, p) {
		return p, errors.New("workspace preparation outside session")
	}
	if _, _, err := workspaceState(ctx, p); err != nil {
		return p, err
	}
	// Replacement refs would undermine exact commit attribution in the worker.
	replacements, err := sessionGit(ctx, p.Workspace, "replace", "-l")
	if err != nil || len(strings.TrimSpace(string(replacements))) != 0 {
		return p, errors.New("replacement refs or Git inspection failure")
	}
	kind, err := sessionGit(ctx, p.Workspace, "cat-file", "-t", t.BaseSHA)
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		return p, errors.New("approved local commit unavailable")
	}
	work := filepath.Join(dir, "worktree-"+t.ID)
	if _, err := os.Lstat(work); !errors.Is(err, os.ErrNotExist) {
		return p, errors.New("task worktree already exists or unavailable")
	}
	// No force, reset, cleanup or reuse during checkout. A failed/partial checkout is
	// preserved with the reserved record for owner review.
	if _, err := sessionGit(ctx, p.Workspace, "worktree", "add", "--detach", "--", work, t.BaseSHA); err != nil {
		return p, errors.New("task worktree preparation failed")
	}
	p.Workspace = work
	head, _, err := workspaceState(ctx, p)
	if err != nil || head != t.BaseSHA {
		return p, errors.New("prepared workspace identity mismatch")
	}
	ref, err := sessionGit(ctx, work, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(string(ref)) != "HEAD" {
		return p, errors.New("prepared workspace is not detached")
	}
	status, err := sessionGit(ctx, work, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil || len(status) != 0 {
		return p, errors.New("prepared workspace is not clean")
	}
	return p, nil
}

func gitRead(ctx context.Context, p Policy, args ...string) ([]byte, error) {
	if sessionMode(p) {
		return sessionGit(ctx, p.Workspace, args...)
	}
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	return runCommand(ctx, 20*time.Second, 16<<20, p.Workspace, agentEnv(), nil, path, append([]string{"--no-optional-locks", "-C", p.Workspace}, args...)...)
}

func workspaceState(ctx context.Context, p Policy) (string, string, error) {
	root, err := gitRead(ctx, p, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(string(root)) != p.Workspace {
		return "", "", errors.New("wrong workspace")
	}
	origin, err := gitRead(ctx, p, "remote", "get-url", "origin")
	if err != nil {
		return "", "", err
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(origin)), ".git")
	if url != "https://github.com/"+p.Repo && url != "git@github.com:"+p.Repo && url != "ssh://git@github.com/"+p.Repo {
		return "", "", errors.New("origin mismatch")
	}
	head, err := gitRead(ctx, p, "rev-parse", "HEAD")
	h := strings.TrimSpace(string(head))
	if err != nil || !shaRE.MatchString(h) {
		return "", "", errors.New("invalid HEAD")
	}
	var hashes []string
	for _, args := range [][]string{
		{"status", "--porcelain=v1", "-z", "--untracked-files=all"},
		{"diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"},
		{"diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"},
	} {
		data, err := gitRead(ctx, p, args...)
		if err != nil {
			return "", "", err
		}
		hashes = append(hashes, digest(data))
	}
	return h, strings.Join(hashes, ":"), nil
}
