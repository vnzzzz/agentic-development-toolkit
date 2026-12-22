package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakePRRemote struct {
	fakeRemote
	head        string
	pushes      int
	lost        bool
	commit      bool
	bootstrapPR int64
}

func (f *fakePRRemote) prHead(context.Context, Policy) (string, error) {
	return f.head, nil
}

func (f *fakePRRemote) pushAdvance(_ context.Context, _ Policy, a PRAdvance) error {
	f.pushes++
	if f.head != a.OldSHA {
		return errors.New("lease conflict")
	}
	if f.commit {
		f.head = a.NewSHA
	}
	if f.lost {
		return advanceFailure("PUSH_CLI_EXIT")
	}
	return nil
}

func (f *fakePRRemote) acquireBranch(_ context.Context, _ Policy, t Task) error {
	if f.head != t.BaseSHA {
		return errors.New("stale branch")
	}
	return nil
}

func publicationFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	dir, p, _, head := candidateFixture(t)
	p.ApprovedHeads = nil
	p.ApprovedBranches = []string{"feat/work"}
	p.MaxTasks = 4
	p.PRPublication = &PRPublication{PR: 101, Branch: "feat/work", Base: "main", Profiles: []string{"develop"}}
	worker := filepath.Join(filepath.Dir(dir), "pr-worker")
	script := "#!/bin/sh\nset -eu\nprintf 'edit\\n' >> README.md\n" +
		"printf '%s\\n' '" + claudeInit("Read", "Glob", "Grep", "Edit", "Write") + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":1,\"result\":\"candidate report\"}'\n"
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.Claude = worker
	p.Profiles["check"] = ExecutionProfile{Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/sh", "-c", "exit 7"}}
	dir += "-pr"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, p, j, head
}

func prTaskComment(p Policy, head, id, profile string, n int64) Comment {
	prompt := "Edit README"
	if profile == "check" {
		prompt = "run"
	}
	c := catalogComment(p, head, profile, prompt)
	var fields map[string]any
	_ = json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields)
	fields["branch"], fields["task_id"] = p.PRPublication.Branch, id
	body, _ := json.Marshal(fields)
	c.ID, c.Body = n, joinComment(taskMarker, body, fixturePrompt(c.Body))
	return c
}

func TestPRContinuationSameBranch(t *testing.T) {
	dir, p, j, head := publicationFixture(t)
	api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true}
	for i, profile := range []string{"develop", "check", "develop"} {
		id := "6b90c027-ea3c-4b82-96d7-12122026003" + decimal(int64(i))
		old := api.head
		api.list = append(api.list, prTaskComment(p, old, id, profile, int64(101+i)))
		worked, err := runCycle(context.Background(), dir, p, j, api, execute)
		if err != nil || !worked {
			t.Fatal(worked, err)
		}
		_, j, err = loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := j.Records[id]
		if r.State != "PUBLISHED" {
			t.Fatal("result not published")
		}
		if profile == "check" {
			if r.Advance != nil || api.head != old || !strings.Contains(r.Body, `"exit_code":7`) {
				t.Fatal("validation must not advance PR")
			}
		} else if r.Advance == nil || r.Advance.PR != 101 || r.Advance.Branch != "feat/work" ||
			r.Advance.OldSHA != old || r.Advance.NewSHA != api.head || api.head == old {
			t.Fatal("wrong PR advance", r.Advance)
		}
	}
	if api.pushes != 2 || api.posts != 3 {
		t.Fatal("expected two updates to same PR and three results", api.pushes, api.posts)
	}
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || worked || api.pushes != 2 {
		t.Fatal("unexpected replay", worked, err)
	}
}

func TestPRAdvanceLostResponseNeverRepushes(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(strconvBool(committed), func(t *testing.T) {
			dir, p, j, head := publicationFixture(t)
			api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: committed, lost: true}
			api.list = append(api.list, prTaskComment(p, head, taskID, "develop", 101))
			_, err := runCycle(context.Background(), dir, p, j, api, execute)
			if (err == nil) != committed || api.pushes != 1 {
				t.Fatal("unexpected first result", err, api.pushes)
			}
			_, j, err = loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !committed {
				r := j.Records[taskID]
				if r.State != "ADVANCING" || r.Failure == nil || r.Failure.Reason != "PUSH_CLI_EXIT" {
					t.Fatal("missing durable intent or push diagnostic", r.Failure)
				}
			}
			_, err = runCycle(context.Background(), dir, p, j, api, execute)
			if (err == nil) != committed || api.pushes != 1 {
				t.Fatal("unexpected mutation retry", err, api.pushes)
			}
			if !committed && j.Records[taskID].Failure.Reason != "PUSH_CLI_EXIT" {
				t.Fatal("original push diagnostic lost during reconciliation")
			}
		})
	}
}

func TestPRAdvanceLeaseActualGit(t *testing.T) {
	_, p, _, head := candidateFixture(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", p.Workspace}, args...)...)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	git("init", "--bare", bare)
	git("push", bare, head+":refs/heads/feat/work")
	tree := git("rev-parse", head+"^{tree}")
	newSHA := git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", tree, "-p", head, "-m", "candidate")
	a := PRAdvance{PR: 101, Branch: "feat/work", OldSHA: head, NewSHA: newSHA}
	git(advancePushArgs(bare, a, a.OldSHA)...)
	other := git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", tree, "-p", head, "-m", "stale candidate")
	a.NewSHA = other
	cmd := exec.Command("git", append([]string{"-C", p.Workspace}, advancePushArgs(bare, a, a.OldSHA)...)...)
	if cmd.Run() == nil {
		t.Fatal("stale lease overwrote existing work")
	}
	got, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/feat/work").Output()
	if err != nil || strings.TrimSpace(string(got)) != newSHA {
		t.Fatal("remote head changed", err)
	}
}

func TestPRPublicationBinding(t *testing.T) {
	_, p, _, head := publicationFixture(t)
	if err := validatePRPublication(p); err != nil {
		t.Fatal(err)
	}
	c := prTaskComment(p, head, taskID, "develop", 101)
	c.Body = strings.Replace(c.Body, "feat/work", "feat/other", 1)
	p.ApprovedBranches = []string{"feat/"}
	if _, err := parseTask(c, p, "", time.Now()); err == nil {
		t.Fatal("different development branch accepted")
	}
	var pr prInfo
	pr.Number, pr.State = p.PRPublication.PR, "open"
	pr.Head.Ref, pr.Head.SHA, pr.Head.Repo.Name = p.PRPublication.Branch, head, p.Repo
	pr.Base.Ref, pr.Base.Repo.Name = p.PRPublication.Base, p.Repo
	var ref branchReference
	ref.Ref, ref.Object.Type, ref.Object.SHA = "refs/heads/"+pr.Head.Ref, "commit", head
	if _, err := validatePRHead(p, pr, ref, "main"); err != nil {
		t.Fatal(err)
	}
	pr.State = "closed"
	if _, err := validatePRHead(p, pr, ref, "main"); err == nil {
		t.Fatal("closed PR accepted")
	}
}

func (f *fakePRRemote) discoverPR(_ context.Context, p Policy, expected string) (int64, error) {
	if !bootstrapMode(p) || f.head != expected {
		return 0, errors.New("unexpected bootstrap lookup")
	}
	return f.bootstrapPR, nil
}

func bootstrapFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	dir, p, _, head := publicationFixture(t)
	p.PRPublication.PR = 0
	p.PRPublication.BootstrapHead = head
	dir += "-bootstrap"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, p, j, head
}

func TestBootstrapOneAdvanceThenBindExistingPR(t *testing.T) {
	dir, p, j, head := bootstrapFixture(t)
	api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true}
	api.list = append(api.list, prTaskComment(p, head, taskID, "develop", 101))
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.pushes != 1 || api.head == head {
		t.Fatal("initial advance failed", worked, err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.BoundPR != 0 || j.Records[taskID].Advance.PR != 0 {
		t.Fatal("invalid initial evidence", err)
	}
	secondID := "6b90c027-ea3c-4b82-96d7-121220260041"
	api.list = append(api.list, prTaskComment(p, api.head, secondID, "develop", 102))
	worked, err = runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || worked || api.pushes != 1 || len(j.Records) != 1 {
		t.Fatal("task ran before PR creation", worked, err)
	}
	// Simulate the coordinator creating the one real PR at the first SHA.
	api.bootstrapPR = 101
	worked, err = runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.pushes != 2 {
		t.Fatal("bound advance failed", worked, err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.BoundPR != 101 || j.Records[secondID].Advance.PR != 101 {
		t.Fatal("binding not durable", err)
	}
	// A later discovery result cannot silently change the bound PR identity.
	api.bootstrapPR = 999
	thirdID := "6b90c027-ea3c-4b82-96d7-121220260042"
	api.list = append(api.list, prTaskComment(p, api.head, thirdID, "develop", 103))
	worked, err = runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.pushes != 3 {
		t.Fatal("continuation failed", worked, err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.BoundPR != 101 || j.Records[thirdID].Advance.PR != 101 {
		t.Fatal("bound PR changed", err)
	}
}

func TestBootstrapRejectsExistingPRBeforeInitialAdvance(t *testing.T) {
	dir, p, j, head := bootstrapFixture(t)
	api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true, bootstrapPR: 101}
	api.list = append(api.list, prTaskComment(p, head, taskID, "develop", 101))
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err == nil || worked || api.pushes != 0 || len(j.Records) != 0 {
		t.Fatal("unexpected initial write", worked, err)
	}
}

func TestBootstrapBindingCannotPrecedeInitialEvidence(t *testing.T) {
	_, p, j, _ := bootstrapFixture(t)
	j.BoundPR = 101
	if validateBootstrapJournal(p, j) == nil {
		t.Fatal("binding without initial evidence accepted")
	}
}

func TestAdvanceGitConfigWithAppWrapperMappings(t *testing.T) {
	_, p, _, _ := candidateFixture(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// The actual App wrapper adds these via GIT_CONFIG_COUNT. Test Git's
	// effective configuration and real NUL output, not a fabricated string.
	env := append(agentEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=url.https://github.com/.insteadOf", "GIT_CONFIG_VALUE_0=git@github.com:",
		"GIT_CONFIG_KEY_1=url.https://github.com/.insteadOf", "GIT_CONFIG_VALUE_1=ssh://git@github.com/")
	prefix := []string{"--no-optional-locks", "-C", p.Workspace}
	check := func() error {
		return validateAdvanceGitConfig(context.Background(), p.Workspace, gitPath, env, prefix)
	}
	if err := check(); err != nil {
		t.Fatal("App wrapper mappings rejected", err)
	}
	for _, pair := range [][2]string{
		{"url.https://example.invalid/.insteadOf", "https://github.com/"},
		{"url.https://example.invalid/.pushInsteadOf", "https://github.com/"},
		{"url.https://github.com/.insteadOf", "https://github.com/"},
		{"url.https://github.com/.insteadOf", "git@github.com:\nextra"},
		{"push.pushOption", "fixture-option"},
	} {
		cmd := exec.Command(gitPath, "-C", p.Workspace, "config", "--local", "--add", pair[0], pair[1])
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		if err := check(); err == nil {
			t.Fatal("unsafe effective push configuration accepted", pair[0])
		}
		cmd = exec.Command(gitPath, "-C", p.Workspace, "config", "--local", "--unset-all", pair[0])
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(); err != nil {
		t.Fatal("clean effective configuration rejected", err)
	}
}

func TestPRPublicationMultipleApprovedProfiles(t *testing.T) {
	_, p, _, head := publicationFixture(t)
	p.Profiles["develop-alt"] = p.Profiles["develop"]
	p.Profiles["unapproved"] = p.Profiles["develop"]
	p.PRPublication.Profiles = []string{"develop", "develop-alt"}
	if err := validatePRPublication(p); err != nil {
		t.Fatal(err)
	}
	for _, name := range p.PRPublication.Profiles {
		task, err := parseTask(prTaskComment(p, head, taskID, name, 101), p, head, time.Now())
		if err != nil || !publicationTask(p, task) {
			t.Fatal("approved profile rejected", name, err)
		}
	}
	if _, err := parseTask(prTaskComment(p, head, taskID, "unapproved", 101), p, head, time.Now()); err == nil {
		t.Fatal("unapproved development profile accepted")
	}
	for _, names := range [][]string{{"develop", "develop"}, {"develop", "check"}, {"unknown"}} {
		p.PRPublication.Profiles = names
		if validatePRPublication(p) == nil {
			t.Fatal("invalid publication profile list accepted", names)
		}
	}
}
