package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func candidateFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	old, p, _, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(p.Workspace, "README.md"), []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", p.Workspace}, args...)...)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(data))
		}
		return strings.TrimSpace(string(data))
	}
	git("add", "README.md")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	head := git("rev-parse", "HEAD")
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	p.PublishText = false
	p.Profiles = map[string]ExecutionProfile{
		"develop": {Mode: "goal-development", MaxSeconds: 30, MaxTurns: 3, WritePaths: []string{"README.md", "src/"}},
	}
	dir := old + "-candidate"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, p, j, head
}

func TestDevelopmentLocalCandidateRoundTrip(t *testing.T) {
	dir, p, j, head := candidateFixture(t)
	// Use the actual Claude adapter with a local executable fixture. This
	// tests Dispatcher capture and CLI shape, not model permissions.
	worker := filepath.Join(filepath.Dir(dir), "claude-fixture")
	script := "#!/bin/sh\nset -eu\nprintf 'new\\n' > README.md\nmkdir src\nprintf 'created\\n' > src/new.txt\n" +
		"printf '%s\\n' '" + claudeInit("Read", "Glob", "Grep", "Edit", "Write") + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":1,\"result\":\"candidate report\"}'\n"
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// Author a new immutable state with this explicitly configured worker.
	p.Claude = worker
	dir += "-worker"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := catalogComment(p, head, "develop", "Change README and add source")
	api := &fakeRemote{p: p, list: []Comment{c}}
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].Outcome != "DEVELOPMENT_READY" {
		t.Fatal("candidate result not retained", err)
	}
	var result struct {
		Candidate Candidate `json:"candidate"`
		BaseSHA   string    `json:"base_sha"`
		Result    string    `json:"result"`
	}
	if err := json.Unmarshal(testMetadata(t, j.Records[taskID].Body, resultMarker), &result); err != nil {
		t.Fatal(err)
	}
	got := result.Candidate
	if got.Files != 2 || !shaRE.MatchString(got.SHA) || got.Ref != "refs/agent-dispatcher/candidates/"+taskID ||
		result.BaseSHA != head || result.Result != "" || len(got.DiffSHA) != 64 {
		t.Fatal("candidate evidence missing", got)
	}
	git := func(workspace string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", workspace}, args...)...)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(data))
		}
		return strings.TrimSpace(string(data))
	}
	if git(p.Workspace, "rev-parse", "HEAD") != head ||
		git(p.Workspace, "rev-parse", got.Ref+"^") != head ||
		git(p.Workspace, "show", got.SHA+":README.md") != "new" ||
		git(p.Workspace, "show", got.SHA+":src/new.txt") != "created" {
		t.Fatal("candidate commit mismatch")
	}
	taskWork := filepath.Join(dir, "worktree-"+taskID)
	if git(taskWork, "rev-parse", "HEAD") != head || git(taskWork, "diff", "--cached", "--name-only") != "" {
		t.Fatal("worker HEAD or index changed during capture")
	}
	if git(p.Workspace, "status", "--porcelain") != "" {
		t.Fatal("anchor workspace changed")
	}
}

func TestCandidateRejectsUnexpectedChanges(t *testing.T) {
	for _, variant := range []string{"outside", "symlink", "staged", "assume-unchanged", "skip-worktree", "intent-to-add", "symbolic-ref", "filter-expansion", "no-change", "duplicate-ref"} {
		t.Run(variant, func(t *testing.T) {
			dir, p, _, head := candidateFixture(t)
			task := Task{ID: taskID, BaseSHA: head}
			worker, err := prepareTaskWorkspace(context.Background(), dir, p, task)
			if err != nil {
				t.Fatal(err)
			}
			work := worker.Workspace
			switch variant {
			case "outside":
				err = os.WriteFile(filepath.Join(work, "secret.txt"), []byte("fixture"), 0600)
			case "symlink":
				err = os.Remove(filepath.Join(work, "README.md"))
				if err == nil {
					err = os.Symlink("/etc/passwd", filepath.Join(work, "README.md"))
				}
			case "assume-unchanged", "skip-worktree":
				err = exec.Command("git", "-C", work, "update-index", "--"+variant, "README.md").Run()
				if err == nil {
					err = os.WriteFile(filepath.Join(work, "README.md"), []byte("hidden"), 0600)
				}
			case "intent-to-add":
				err = os.Mkdir(filepath.Join(work, "src"), 0700)
				if err == nil {
					err = os.WriteFile(filepath.Join(work, "src", "new.txt"), []byte("pending"), 0600)
				}
				if err == nil {
					err = exec.Command("git", "-C", work, "add", "-N", "src/new.txt").Run()
				}
			case "symbolic-ref":
				err = exec.Command("git", "-C", work, "symbolic-ref", "refs/agent-dispatcher/candidates/"+taskID, "refs/heads/unintended").Run()
				if err == nil {
					err = os.WriteFile(filepath.Join(work, "README.md"), []byte("new"), 0600)
				}
			case "filter-expansion":
				// Configure a benign expanding clean filter after checkout.
				attrs, e := exec.Command("git", "-C", work, "rev-parse", "--git-path", "info/attributes").Output()
				if e != nil {
					t.Fatal(e)
				}
				path := strings.TrimSpace(string(attrs))
				if !filepath.IsAbs(path) {
					path = filepath.Join(work, path)
				}
				if err := os.WriteFile(path, []byte("README.md filter=expand\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := exec.Command("git", "-C", work, "config", "filter.expand.clean", "head -c 3145728 /dev/zero").Run(); err != nil {
					t.Fatal(err)
				}
				err = os.WriteFile(filepath.Join(work, "README.md"), []byte("new"), 0600)
			case "staged", "duplicate-ref":
				err = os.WriteFile(filepath.Join(work, "README.md"), []byte("new"), 0600)
				if err == nil && variant == "staged" {
					err = exec.Command("git", "-C", work, "add", "README.md").Run()
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			scopes := p.Profiles["develop"].WritePaths
			got, err := buildCandidate(ctx, worker, task, scopes)
			switch variant {
			case "no-change":
				if err != nil || got.SHA != "" || got.Files != 0 {
					t.Fatal("unexpected no-change result", got, err)
				}
			case "duplicate-ref":
				if err != nil || got.SHA == "" {
					t.Fatal(got, err)
				}
				if _, err := buildCandidate(ctx, worker, task, scopes); err == nil {
					t.Fatal("candidate ref overwritten")
				}
			default:
				if err == nil {
					t.Fatal("unsafe candidate accepted")
				}
				if variant == "symbolic-ref" {
					if exec.Command("git", "-C", work, "show-ref", "--verify", "--quiet", "refs/heads/unintended").Run() == nil {
						t.Fatal("unexpected target branch created")
					}
					data, e := exec.Command("git", "-C", work, "symbolic-ref", "refs/agent-dispatcher/candidates/"+taskID).Output()
					if e != nil || strings.TrimSpace(string(data)) != "refs/heads/unintended" {
						t.Fatal("existing symbolic ref changed", e)
					}
				}
				if variant == "filter-expansion" && !strings.Contains(err.Error(), "staged candidate blob") {
					t.Fatal("expanding filter did not reach staged size check", err)
				}
			}
		})
	}
}

func TestCandidateScope(t *testing.T) {
	for _, path := range []string{"", ".", "../escape", "/absolute", "src/../other", ".git/config", "src/*"} {
		if validateWritePaths([]string{path}) == nil {
			t.Fatal("bad scope accepted", path)
		}
	}
	if !candidatePathAllowed("src/new.txt", []string{"src/"}) ||
		candidatePathAllowed("src-other/new.txt", []string{"src/"}) ||
		candidatePathAllowed("README.md/child", []string{"README.md"}) {
		t.Fatal("scope matching")
	}
}
