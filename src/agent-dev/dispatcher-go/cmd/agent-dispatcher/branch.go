package main

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

const appGit = "/usr/local/lib/agent-dev/auth-bin/git"
const realGit = "/usr/local/lib/agent-dev/real-bin/git"

var branchComponent = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]*$")

func sessionMode(p Policy) bool {
	return len(p.ApprovedHeads) != 0 || len(p.ApprovedBranches) != 0
}

// Deliberately narrow branch-name grammar: no arbitrary refs, URLs, refspecs,
// options, wildcards, escapes or path traversal from remote task text.
func validBranch(name string) bool {
	if len(name) == 0 || len(name) > 160 || strings.Contains(name, "..") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !branchComponent.MatchString(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validateBranchScope(p Policy) error {
	if len(p.ApprovedHeads) != 0 || len(p.ApprovedBranches) > 32 || p.MaxTasks < 1 || p.MaxTasks > 32 {
		return errors.New("branch session requires one bounded scope")
	}
	seen := map[string]bool{}
	for _, scope := range p.ApprovedBranches {
		if !validBranch(strings.TrimSuffix(scope, "/")) || seen[scope] {
			return errors.New("invalid approved branch scope")
		}
		seen[scope] = true
	}
	return nil
}

func approvedBranch(p Policy, name string) bool {
	if !validBranch(name) {
		return false
	}
	if dynamicBranch(p, name) {
		return true
	}
	for _, scope := range p.ApprovedBranches {
		if scope == name || (strings.HasSuffix(scope, "/") && strings.HasPrefix(name, scope)) {
			return true
		}
	}
	return false
}

func sessionTaskAllowed(p Policy, t Task) bool {
	if !shaRE.MatchString(t.BaseSHA) {
		return false
	}
	if len(p.ApprovedBranches) != 0 {
		return approvedBranch(p, t.Branch)
	}
	return approvedHead(p, "", t.BaseSHA)
}

type branchAcquirer interface {
	acquireBranch(context.Context, Policy, Task) error
}

type branchReference struct {
	Ref    string `json:"ref"`
	Object struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"object"`
}

type branchGitRunner func(context.Context, string, ...string) ([]byte, error)

// source is the task branch, or the delegated base for a work-item branch that
// does not exist yet.
func fetchBranch(ctx context.Context, p Policy, t Task, source string, proof branchReference, git branchGitRunner) error {
	if len(p.ApprovedBranches) == 0 || !sessionTaskAllowed(p, t) || !idRE.MatchString(t.ID) ||
		proof.Ref != "refs/heads/"+source || proof.Object.Type != "commit" || proof.Object.SHA != t.BaseSHA {
		return branchFailure("BRANCH_REF_PROOF")
	}
	url := "https://github.com/" + p.Repo + ".git"
	target := "refs/agent-dispatcher/" + t.ID
	resolved, err := git(ctx, "inspect", "ls-remote", "--get-url", url)
	if err != nil || strings.TrimSpace(string(resolved)) != url {
		return branchFailure("BRANCH_URL")
	}
	existing, err := git(ctx, "inspect", "for-each-ref", "--format=%(refname)", target)
	if err != nil || len(strings.TrimSpace(string(existing))) != 0 {
		return branchFailure("BRANCH_LOCAL_REF")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Only the explicit authorized branch is fetched, to a unique retained task
	// ref. No configured refspec mapping, tag/prune, FETCH_HEAD or auto-maintenance.
	if _, err := git(ctx, "fetch", "fetch", "--no-tags", "--no-prune", "--no-prune-tags",
		"--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance",
		"--refmap=", "--", url, proof.Ref+":"+target); err != nil {
		return branchFailure("BRANCH_FETCH")
	}
	got, err := git(ctx, "inspect", "rev-parse", "--verify", target)
	if err != nil || strings.TrimSpace(string(got)) != t.BaseSHA {
		return branchFailure("BRANCH_READBACK")
	}
	return nil
}

func (g github) acquireBranch(ctx context.Context, p Policy, t Task) error {
	if p.Repo != g.p.Repo || !sessionTaskAllowed(p, t) || len(p.ApprovedBranches) == 0 {
		return errors.New("branch acquisition outside local scope")
	}
	if err := g.verify(ctx); err != nil {
		return branchFailure("BRANCH_VERIFY")
	}
	source, ref, err := g.sourceBranch(ctx, t.Branch, t.BaseSHA)
	if err != nil {
		return branchFailure("BRANCH_READ_REF")
	}
	// Reuse the existing App Git wrapper for the single explicit network
	// operation. The worker never receives this authenticated environment.
	// Trusted local Git/HTTP config remains a prerequisite.
	git := func(ctx context.Context, mode string, args ...string) ([]byte, error) {
		path := realGit
		protocol := ""
		purpose := ""
		if mode == "fetch" {
			path = appGit
			protocol = "https"
			purpose = "git-fetch"
		}
		env := append(dispatcherTransportEnv(purpose), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="+protocol,
			"GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0")
		prefix := []string{"--no-optional-locks", "-C", p.Workspace,
			"-c", "core.hooksPath=/dev/null", "-c", "submodule.recurse=false",
			"-c", "http.followRedirects=false", "-c", "http.sslVerify=true"}
		return runCommandWithNotice(ctx, 120*time.Second, 16<<20, p.Workspace, env, nil, path, g.stats.recordRevocation, append(prefix, args...)...)
	}
	return fetchBranch(ctx, p, t, source, ref, git)
}
