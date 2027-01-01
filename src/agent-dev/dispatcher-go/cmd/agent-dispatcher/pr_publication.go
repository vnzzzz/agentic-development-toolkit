package main

import (
	"context"
	"errors"
	"strings"
	"time"
)

// A work item has one explicitly authorized branch and at most one PR, which
// the coordinator creates. This adapter never creates PRs; the only ref it
// creates is a delegated dynamic work-item branch, by its first push.
type PRPublication struct {
	PR            int64    `json:"pr"`
	Branch        string   `json:"branch"`
	Base          string   `json:"base"`
	Profiles      []string `json:"profiles"`
	BootstrapHead string   `json:"bootstrap_head,omitempty"`
}

type PRAdvance struct {
	PR     int64  `json:"pr"`
	Branch string `json:"branch"`
	OldSHA string `json:"old_sha"`
	NewSHA string `json:"new_sha"`
}

func validatePRPublication(p Policy) error {
	if p.DynamicWorkItems != nil {
		return validateDynamicWorkItems(p)
	}
	if p.PRPublications != nil {
		return validatePublicationCatalog(p)
	}
	q := p.PRPublication
	if q == nil {
		return nil
	}
	if q.PR < 0 || (q.PR == 0 && !shaRE.MatchString(q.BootstrapHead)) ||
		(q.PR > 0 && q.BootstrapHead != "") || !validBranch(q.Branch) || !validBranch(q.Base) || q.Branch == q.Base ||
		len(p.ApprovedBranches) == 0 || !approvedBranch(p, q.Branch) || len(q.Profiles) == 0 || len(q.Profiles) > 32 {
		return errors.New("invalid PR publication binding")
	}
	seen := map[string]bool{}
	for _, name := range q.Profiles {
		if seen[name] || p.Profiles[name].Mode != "goal-development" {
			return errors.New("invalid PR publication profile")
		}
		seen[name] = true
	}
	return nil
}

func (q *PRPublication) allowsProfile(name string) bool {
	for _, allowed := range q.Profiles {
		if allowed == name {
			return true
		}
	}
	return false
}

func publicationTask(p Policy, t Task) bool {
	if dynamicBranch(p, t.Branch) {
		return dynamicProfile(p, t.Profile)
	}
	q := publicationBinding(p, t.Branch)
	return q != nil && q.allowsProfile(t.Profile) && t.Branch == q.Branch
}

func validateAdvanceRecord(p Policy, r Record) error {
	if r.Advance == nil {
		if r.State == "ADVANCING" {
			return errors.New("missing durable PR advance")
		}
		return nil
	}
	a, q := r.Advance, p.PRPublication
	if q == nil || a.PR != q.PR || a.Branch != q.Branch ||
		!shaRE.MatchString(a.OldSHA) || !shaRE.MatchString(a.NewSHA) || a.OldSHA == a.NewSHA ||
		r.Outcome != "DEVELOPMENT_READY" ||
		(r.State != "ADVANCING" && r.State != "READY" && r.State != "PUBLISHING" && r.State != "PUBLISHED") {
		return errors.New("invalid durable PR advance")
	}
	body, err := parseResultMetadata(r.Body)
	if err != nil || body.Candidate == nil ||
		body.TaskID != r.TaskID || body.Repo != p.Repo || !q.allowsProfile(body.Profile) ||
		body.Branch != a.Branch || body.BaseSHA != a.OldSHA || body.Candidate.SHA != a.NewSHA ||
		body.Candidate.Ref != "refs/agent-dispatcher/candidates/"+r.TaskID ||
		body.Advance == nil || *body.Advance != *a {
		return errors.New("PR advance result binding mismatch")
	}
	if name := p.Profiles[body.Profile].VerifyProfile; name != "" &&
		(body.Verification == nil || body.Verification.Profile != name || body.Verification.State != verifyPassed) {
		return errors.New("PR advance without the authorized verification")
	}
	return nil
}

var errAdvanceUnconfirmed = errors.New("PR advance uncertain or conflicting; no retry")

type prRemote interface {
	prHead(context.Context, Policy) (string, error)
	pushAdvance(context.Context, Policy, PRAdvance) error
}

func requirePRHead(ctx context.Context, p Policy, expected string, api remote) error {
	pub, ok := api.(prRemote)
	if !ok {
		return errors.New("PR publication transport unavailable")
	}
	head, err := pub.prHead(ctx, p)
	if err != nil || head != expected {
		return errors.New("bound PR head changed or unavailable")
	}
	return nil
}

// Verify the actual immutable Git object, not a model assertion. The source
// of the push is the exact SHA, not a mutable local ref. Requiring the sole
// parent to equal the expected old remote SHA makes the lease update a
// fast-forward, even though Git's explicit lease can otherwise allow rewrites.
func verifyAdvanceCandidate(ctx context.Context, p Policy, t Task, c Candidate) error {
	if !idRE.MatchString(t.ID) || !shaRE.MatchString(c.SHA) ||
		!shaRE.MatchString(c.Tree) || c.Ref != "refs/agent-dispatcher/candidates/"+t.ID ||
		c.Files < 1 || c.Files > 128 || len(c.DiffSHA) != 64 {
		return errors.New("invalid candidate publication evidence")
	}
	got, err := sessionGit(ctx, p.Workspace, "rev-list", "--parents", "-n", "1", c.SHA)
	if err != nil || strings.Join(strings.Fields(string(got)), " ") != c.SHA+" "+t.BaseSHA {
		return errors.New("candidate is not a direct fast-forward")
	}
	got, err = sessionGit(ctx, p.Workspace, "rev-parse", "--verify", c.SHA+"^{tree}")
	if err != nil || strings.TrimSpace(string(got)) != c.Tree {
		return errors.New("candidate tree mismatch")
	}
	got, err = sessionGit(ctx, p.Workspace, "rev-parse", "--verify", c.Ref)
	if err != nil || strings.TrimSpace(string(got)) != c.SHA {
		return errors.New("candidate retention mismatch")
	}
	// A shallow/grafted history or local replacement must never establish
	// the parent proof. Inspect the raw commit header as well.
	got, err = sessionGit(ctx, p.Workspace, "cat-file", "commit", c.SHA)
	if err != nil {
		return err
	}
	header, _, ok := strings.Cut(string(got), "\n\n")
	if !ok {
		return errors.New("invalid candidate commit header")
	}
	var parents []string
	for _, line := range strings.Split(header, "\n") {
		if strings.HasPrefix(line, "parent ") {
			parents = append(parents, strings.TrimPrefix(line, "parent "))
		}
	}
	if len(parents) != 1 || parents[0] != t.BaseSHA {
		return errors.New("candidate raw parent mismatch")
	}
	return nil
}

func beginAdvance(ctx context.Context, dir string, p Policy, j *Journal, r Record, t Task, c Candidate, api remote) error {
	if !publicationTask(p, t) || r.Advance == nil || ctx.Err() != nil || !allowed(dir, p) {
		return errors.New("PR advance outside active policy")
	}
	if err := validateAdvanceRecord(p, r); err != nil {
		return err
	}
	if err := verifyAdvanceCandidate(ctx, p, t, c); err != nil {
		return err
	}
	if err := requirePRHead(ctx, p, r.Advance.OldSHA, api); err != nil {
		return err
	}
	if p.PRPublication.PR == 0 {
		if r.Advance.OldSHA != p.PRPublication.BootstrapHead {
			return errors.New("bootstrap input changed")
		}
		if err := requireNoBootstrapPR(ctx, p, r.Advance.OldSHA, api); err != nil {
			return err
		}
	}
	// The reservation already exists. Persist exact mutation intent before
	// making the single authenticated push. No restart path sends another.
	r.State = "ADVANCING"
	if err := transition(dir, j, r); err != nil {
		return err
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return errStopped
	}
	pub := api.(prRemote)
	pushErr := pub.pushAdvance(ctx, p, *r.Advance)
	err := reconcileAdvance(ctx, dir, p, j, r, api)
	// A matching remote new head establishes success even after a lost push
	// response. Otherwise retain the fixed failure class; never retry a push.
	if errors.Is(err, errAdvanceUnconfirmed) && pushErr != nil {
		return pushErr
	}
	return err
}

func reconcileAdvance(ctx context.Context, dir string, p Policy, j *Journal, r Record, api remote) error {
	if r.State != "ADVANCING" || validateAdvanceRecord(p, r) != nil {
		return errors.New("invalid PR advance intent")
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return errStopped
	}
	if err := requirePRHead(ctx, p, r.Advance.NewSHA, api); err != nil {
		return errAdvanceUnconfirmed
	}
	r.State, r.Failure = "READY", nil
	return transition(dir, j, r)
}

type prSide struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo struct {
		Name string `json:"full_name"`
	} `json:"repo"`
}

type prInfo struct {
	Number int64  `json:"number"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Head   prSide `json:"head"`
	Base   prSide `json:"base"`
}

func validatePRHead(p Policy, pr prInfo, ref branchReference, defaultBranch string) (string, error) {
	q := p.PRPublication
	if q == nil || defaultBranch == "" || q.Branch == defaultBranch ||
		pr.Number != q.PR || pr.State != "open" || pr.Merged ||
		pr.Head.Repo.Name != p.Repo || pr.Base.Repo.Name != p.Repo ||
		pr.Head.Ref != q.Branch || pr.Base.Ref != q.Base ||
		ref.Ref != "refs/heads/"+q.Branch || ref.Object.Type != "commit" ||
		!shaRE.MatchString(pr.Head.SHA) || ref.Object.SHA != pr.Head.SHA {
		return "", errors.New("bound PR identity or branch mismatch")
	}
	return pr.Head.SHA, nil
}

func (g github) prHead(ctx context.Context, p Policy) (string, error) {
	if p.Repo != g.p.Repo || p.PRPublication == nil || validatePRPublication(p) != nil || !g.publicationBound(p, nil) {
		return "", errors.New("PR read outside local scope")
	}
	q := p.PRPublication
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.call(ctx, "metadata-read", nil, &repo, "--method", "GET", "repos/"+p.Repo); err != nil {
		return "", err
	}
	if q.PR == 0 && dynamicBranch(g.p, q.Branch) {
		head, err := g.branchHead(ctx, q.Branch)
		if err != nil {
			return "", err
		}
		if repo.DefaultBranch == "" || q.Branch == repo.DefaultBranch {
			return "", errors.New("bootstrap branch identity mismatch")
		}
		// Not yet created: still at its registered start. This never matches
		// a published SHA, so a lost or deleted advance stays unconfirmed.
		if head == "" {
			head = q.BootstrapHead
		}
		return head, nil
	}
	var ref branchReference
	if err := g.call(ctx, "contents-read", nil, &ref, "--method", "GET", "repos/"+p.Repo+"/git/ref/heads/"+q.Branch); err != nil {
		return "", err
	}
	if q.PR == 0 {
		if repo.DefaultBranch == "" || q.Branch == repo.DefaultBranch ||
			ref.Ref != "refs/heads/"+q.Branch || ref.Object.Type != "commit" || !shaRE.MatchString(ref.Object.SHA) {
			return "", errors.New("bootstrap branch identity mismatch")
		}
		return ref.Object.SHA, nil
	}
	var pr prInfo
	if err := g.call(ctx, "pull-requests-read", nil, &pr, "--method", "GET", "repos/"+p.Repo+"/pulls/"+decimal(q.PR)); err != nil {
		return "", err
	}
	return validatePRHead(p, pr, ref, repo.DefaultBranch)
}

// expected is the lease: the old SHA, or "" to require that the ref does not
// exist, so creating a delegated branch never overwrites one.
func advancePushArgs(url string, a PRAdvance, expected string) []string {
	ref := "refs/heads/" + a.Branch
	return []string{"push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no",
		"--no-verify", "--no-signed", "--force-with-lease=" + ref + ":" + expected,
		"--", url, a.NewSHA + ":" + ref}
}

func (g github) pushAdvance(ctx context.Context, p Policy, a PRAdvance) error {
	q := p.PRPublication
	if p.Repo != g.p.Repo || q == nil || validatePRPublication(p) != nil || !g.publicationBound(p, &a) || a.PR != q.PR ||
		a.Branch != q.Branch || !shaRE.MatchString(a.OldSHA) || !shaRE.MatchString(a.NewSHA) ||
		a.OldSHA == a.NewSHA || ctx.Err() != nil {
		return errors.New("PR advance outside local scope")
	}
	// This check is repeated immediately before the mutation. PR lifecycle
	// and Git ref CAS are not a single atomic GitHub transaction.
	if err := g.verify(ctx); err != nil {
		var failure advanceFailure
		if errors.As(err, &failure) {
			return failure
		}
		return advanceFailure("PUSH_PREFLIGHT")
	}
	head, err := g.prHead(ctx, p)
	if err != nil || head != a.OldSHA {
		return advanceFailure("PUSH_PREFLIGHT")
	}
	expected := a.OldSHA
	if q.PR == 0 {
		if dynamicBranch(g.p, q.Branch) {
			if err := g.proveDynamicStart(ctx, g.p, q.Branch, a.OldSHA); err != nil {
				return advanceFailure("PUSH_PREFLIGHT")
			}
			actual, err := g.branchHead(ctx, q.Branch)
			if err != nil {
				return advanceFailure("PUSH_PREFLIGHT")
			}
			expected = actual // the lease rejects any change after this read
			if actual != "" && actual != a.OldSHA {
				return advanceFailure("PUSH_PREFLIGHT")
			}
		}
		if a.OldSHA != q.BootstrapHead {
			return advanceFailure("PUSH_PREFLIGHT")
		}
		if err := requireNoBootstrapPR(ctx, p, a.OldSHA, g); err != nil {
			return advanceFailure("PUSH_PREFLIGHT")
		}
	}
	// Refuse URL rewrites except the two harmless SSH-only mappings installed
	// by the App wrapper, and refuse all configured push options.
	env := append(dispatcherTransportEnv("git-push"), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=https",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0")
	prefix := []string{"--no-optional-locks", "-C", p.Workspace,
		"-c", "core.hooksPath=/dev/null", "-c", "submodule.recurse=false",
		"-c", "http.followRedirects=false", "-c", "http.sslVerify=true",
		"-c", "push.default=nothing"}
	if err := validateAdvanceGitConfig(ctx, p.Workspace, realGit, env, prefix); err != nil {
		return advanceFailure("PUSH_CONFIG")
	}
	// Explicit old SHA lease is CAS, not permission to rewrite ancestry.
	// The candidate raw-parent check happened before durable intent.
	args := append(prefix, advancePushArgs("https://github.com/"+p.Repo+".git", a, expected)...)
	_, code, err := runCommandExitWithNotice(ctx, 120*time.Second, 16<<20, p.Workspace, env, nil, appGit, g.stats.recordRevocation, args...)
	if err != nil {
		return advanceFailure("PUSH_PROCESS_UNCERTAIN")
	}
	if code != 0 {
		return advanceFailure("PUSH_CLI_EXIT")
	}
	return nil
}

/*
The authentication wrapper injects exactly these two SSH-to-HTTPS mappings:
url.https://github.com/.insteadOf git@github.com:
url.https://github.com/.insteadOf ssh://git@github.com/
Neither can match the fixed HTTPS publication URL. Reject every other
rewrite (including pushInsteadOf) and every configured push option.
Use NUL-delimited Git output so whitespace/newline values cannot spoof
an approved entry. Do not log raw configuration.
*/
func validateAdvanceGitConfig(ctx context.Context, workspace, gitPath string, env, prefix []string) error {
	args := append(append([]string{}, prefix...), "config", "--null", "--get-regexp",
		`(^url\..*\.(insteadof|pushinsteadof)$)|(^push\.pushoption$)`)
	data, code, err := runCommandExit(ctx, 20*time.Second, 16<<20, workspace, env, nil, gitPath, args...)
	if err != nil || (code != 0 && code != 1) {
		return errors.New("Git push configuration unavailable")
	}
	if code == 1 {
		if len(data) != 0 {
			return errors.New("unexpected Git config output")
		}
		return nil
	}
	entries, err := nulPaths(data)
	if err != nil || len(entries) == 0 {
		return errors.New("invalid Git push configuration")
	}
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "\n")
		if !ok || key != "url.https://github.com/.insteadof" ||
			(value != "git@github.com:" && value != "ssh://git@github.com/") {
			return errors.New("Git push rewrite or option refused")
		}
	}
	return nil
}
