package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const taskID = "6b90c027-ea3c-4b82-96d7-121220260010"

func fixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/repo")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "test")
	head := git("rev-parse", "HEAD")
	claudeHome := filepath.Join(root, "claude-config")
	if err := os.Mkdir(claudeHome, 0700); err != nil {
		t.Fatal(err)
	}
	p := Policy{Version: 2, Repo: "example/repo", Issue: 50, Author: 1, Publisher: 2, After: 100,
		Workspace: work, Claude: "/bin/true", Expires: time.Now().Add(time.Hour), PublishText: true,
		ClaudeConfigDir: claudeHome, SecretScanner: fakeScanner(t, root)}
	dir := filepath.Join(root, "state")
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, p, j, head
}

func comment(p Policy, head string) Comment {
	fields := map[string]any{"version": 3, "task_id": taskID, "repo": p.Repo, "profile": "goal-readonly",
		"base_sha": head, "timeout_seconds": 10, "priority": 0,
		"expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}
	b, _ := json.Marshal(fields)
	c := Comment{ID: 101, Body: joinComment(taskMarker, b, "Read README"), IssueURL: issueURL(p), Created: "2026-12-12T00:00:00Z", Updated: "2026-12-12T00:00:00Z"}
	c.User.ID = p.Author
	return c
}

type fakeRemote struct {
	p         Policy
	list      []Comment
	posts     int
	postBase  int64
	lost      bool
	committed bool
}

func (f *fakeRemote) comments(context.Context) ([]Comment, error) { return f.list, nil }
func (f *fakeRemote) fetch(_ context.Context, id int64) (Comment, error) {
	for _, c := range f.list {
		if c.ID == id {
			return c, nil
		}
	}
	return Comment{}, errors.New("not found")
}
func (f *fakeRemote) post(_ context.Context, b string) (Comment, error) {
	f.posts++
	base := f.postBase
	if base == 0 {
		base = 199
	}
	c := Comment{ID: base + int64(f.posts), Body: b, IssueURL: issueURL(f.p), Created: "x", Updated: "x"}
	c.User.ID = f.p.Publisher
	if !f.lost || f.committed {
		f.list = append(f.list, c)
	}
	if f.lost {
		return Comment{}, errors.New("transport")
	}
	return c, nil
}

func success(context.Context, Policy, Task) (Terminal, error) {
	return Terminal{Turns: 2, Result: "public README"}, nil
}

func TestRoundTripAndReplay(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	worked, err := runCycle(context.Background(), dir, p, j, api, success)
	if err != nil || !worked || api.posts != 1 {
		t.Fatalf("%v %v posts=%d", worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if j.Records[taskID].State != "PUBLISHED" {
		t.Fatal("not published")
	}
	worked, err = runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) { t.Fatal("replay"); return Terminal{}, nil })
	if err != nil || worked || api.posts != 1 {
		t.Fatalf("%v %v", worked, err)
	}
}

func TestAmbiguousPost(t *testing.T) {
	for _, committed := range []bool{true, false} {
		t.Run(strconvBool(committed), func(t *testing.T) {
			dir, p, j, head := fixture(t)
			api := &fakeRemote{p: p, list: []Comment{comment(p, head)}, lost: true, committed: committed}
			_, err := runCycle(context.Background(), dir, p, j, api, success)
			if committed != (err == nil) {
				t.Fatalf("unexpected %v", err)
			}
			_, j, err = loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			_, err = runCycle(context.Background(), dir, p, j, api, success)
			if committed != (err == nil) || api.posts != 1 {
				t.Fatalf("reposted or unexpected error %v", err)
			}
		})
	}
}
func strconvBool(v bool) string {
	if v {
		return "committed"
	}
	return "lost"
}

func TestCrashAndStopBlock(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	_, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) { return Terminal{}, errors.New("failure") })
	if err == nil || j.Records[taskID].State != "UNCERTAIN" {
		t.Fatal("expected uncertain")
	}
	_, err = runCycle(context.Background(), dir, p, j, api, success)
	if err == nil || api.posts != 0 {
		t.Fatal("must block")
	}
	if err := stopState(dir); err != nil {
		t.Fatal(err)
	}
	if allowed(dir, p) {
		t.Fatal("stop ignored")
	}
}

func TestLockAndPolicyBinding(t *testing.T) {
	dir, _, _, _ := fixture(t)
	f, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if other, err := lockState(dir); err == nil {
		other.Close()
		t.Fatal("concurrent lock")
	}
	path := filepath.Join(dir, "policy.json")
	f2, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f2.WriteString(" ")
	f2.Close()
	if _, _, err = loadState(dir); err == nil {
		t.Fatal("policy mutation accepted")
	}
}

func TestTaskValidation(t *testing.T) {
	_, p, _, head := fixture(t)
	c := comment(p, head)
	if _, err := parseTask(c, p, head, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Comment){
		func(c *Comment) { c.Updated = "edited" },
		func(c *Comment) { c.User.ID = 999 },
		func(c *Comment) { c.Body = strings.Replace(c.Body, "goal-readonly", "other", 1) },
		func(c *Comment) {
			c.Body = strings.Replace(c.Body, "\"priority\":0", "\"priority\":0,\"priority\":1", 1)
		},
	} {
		bad := c
		mutate(&bad)
		if _, err := parseTask(bad, p, head, time.Now()); err == nil {
			t.Fatal("accepted bad task")
		}
	}
}

func TestProcessBoundAndTerminal(t *testing.T) {
	ctx := context.Background()
	if _, err := runCommand(ctx, 100*time.Millisecond, 100, "/", []string{"PATH=/usr/bin:/bin"}, nil, "/bin/sh", "-c", "sleep 10"); err == nil {
		t.Fatal("timeout accepted")
	}
	if _, err := runCommand(ctx, time.Second, 10, "/", []string{"PATH=/usr/bin:/bin"}, nil, "/bin/sh", "-c", "printf 123456789012345"); err == nil {
		t.Fatal("limit accepted")
	}
	good := []byte("{\"type\":\"system\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":2,\"result\":\"ok\"}\n")
	if _, err := parseTerminal(good); err != nil {
		t.Fatal(err)
	}
	if _, err := parseTerminal(append(good, good...)); err == nil {
		t.Fatal("duplicate terminal accepted")
	}
}

func TestValidationPolicyAndArgs(t *testing.T) {
	_, p, _, head := fixture(t)
	p.Profile = "goal-validation"
	p.MaxSeconds = 3600
	p.ValidationCommands = []string{"make dispatcher-check", "git status --short"}
	if err := validateProfile(p); err != nil {
		t.Fatal(err)
	}
	c := comment(p, head)
	c.Body = strings.Replace(c.Body, "goal-readonly", "goal-validation", 1)
	task, err := parseTask(c, p, head, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	args, err := claudeArgs(p, task)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	for _, want := range []string{"Read,Glob,Grep,Bash", "Bash(make dispatcher-check)", "Bash(git status --short)", "verbatim and alone", "Do not add redirects", "\n\nTask:\n" + task.Prompt} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.HasPrefix(args[len(args)-1], "/goal ") {
		t.Fatal("validation must not launch Goal")
	}
	readonly := Policy{Profile: "goal-readonly"}
	readonlyArgs, err := claudeArgs(readonly, Task{Profile: readonly.Profile, Timeout: 10, Prompt: "Read README"})
	if err != nil || readonlyArgs[len(readonlyArgs)-1] != "/goal Read README" {
		t.Fatal("readonly Goal contract changed", err)
	}
	for _, bad := range []string{"*", "git *", "make test; echo x", "$(id)", "Bash(foo)"} {
		badPolicy := p
		badPolicy.ValidationCommands = []string{bad}
		if validateProfile(badPolicy) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	p.Profile = "goal-readonly"
	if _, err := claudeArgs(p, task); err == nil {
		t.Fatal("profile escalation")
	}
}

func TestTerminalTurnsAreEvidenceNotBudget(t *testing.T) {
	for _, turns := range []int{1, 25, 201, 1000} {
		data := []byte(fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"num_turns":%d,"result":"ok"}`, turns))
		got, err := parseTerminal(data)
		if err != nil || got.Turns != turns {
			t.Fatal("valid terminal rejected or turn evidence lost", turns, err)
		}
	}
	for _, turns := range []int{0, -1} {
		data := []byte(fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"num_turns":%d,"result":"ok"}`, turns))
		if _, err := parseTerminal(data); err == nil {
			t.Fatal("invalid turn evidence accepted", turns)
		}
	}
}

func TestValidationSubprocessAndWorkspaceDrift(t *testing.T) {
	dir, p, _, head := fixture(t)
	p.Profile = "goal-validation"
	p.MaxSeconds = 30
	p.ValidationCommands = []string{"git status --short"}
	p.Claude = filepath.Join(dir, "fake-claude")
	task := Task{Profile: p.Profile, BaseSHA: head, Timeout: 10, Prompt: "Validate"}
	script := "#!/bin/sh\nset -eu\nprintf '%s\\n' '" + claudeInit("Read", "Glob", "Grep", "Bash") + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":25,\"result\":\"ok\"}'\n"
	if err := os.WriteFile(p.Claude, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(context.Background(), p, task); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Claude, []byte(strings.Replace(script, "set -eu\n", "set -eu\ntouch untracked.txt\n", 1)), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(context.Background(), p, task); err == nil {
		t.Fatal("workspace drift ignored")
	}
}

// Stale and malformed unexecuted tasks cannot starve a valid later task.
// Rejection is durable before launch and does not post an execution result.
func TestRejectedTaskDoesNotBlockQueue(t *testing.T) {
	dir, p, j, head := fixture(t)
	stale := comment(p, strings.Repeat("0", 40))
	invalid := comment(p, head)
	invalid.ID = 102
	invalid.Body = taskMarker + "{"
	valid := comment(p, head)
	valid.ID = 103
	validID := "6b90c027-ea3c-4b82-96d7-121220260011"
	valid.Body = strings.Replace(valid.Body, taskID, validID, 1)
	api := &fakeRemote{p: p, list: []Comment{stale, invalid, valid}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(ctx context.Context, p Policy, t2 Task) (Terminal, error) {
		_, stored, e := loadState(dir)
		if e != nil || len(stored.Rejections) != 2 || t2.ID != validID {
			t.Fatal("rejections not durable before launch", e)
		}
		return success(ctx, p, t2)
	})
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Rejections[101].Reason != "STALE_HEAD" || j.Rejections[102].Reason != "INVALID_TASK" || j.Records[validID].State != "PUBLISHED" {
		t.Fatal("unexpected journal", err)
	}
	worked, err = runCycle(context.Background(), dir, p, j, api, success)
	if err != nil || worked || api.posts != 1 {
		t.Fatal("replay", err)
	}
	// A corrected task must have a fresh comment and UUID.
	reused := comment(p, head)
	reused.ID = 104
	api.list = append(api.list, reused)
	if _, err = runCycle(context.Background(), dir, p, j, api, success); err == nil || api.posts != 1 {
		t.Fatal("rejected identity reused")
	}
}

func TestExpiredTaskRecordedWithoutLaunch(t *testing.T) {
	dir, p, j, head := fixture(t)
	c := comment(p, head)
	var m map[string]any
	if err := json.Unmarshal(testMetadata(t, c.Body, taskMarker), &m); err != nil {
		t.Fatal(err)
	}
	m["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	body, _ := json.Marshal(m)
	c.Body = joinComment(taskMarker, body, "Read README")
	api := &fakeRemote{p: p, list: []Comment{c}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("expired task launched")
		return Terminal{}, nil
	})
	if err != nil || worked || api.posts != 0 {
		t.Fatal(worked, err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Rejections[c.ID].Reason != "EXPIRED_TASK" {
		t.Fatal("expiry not persisted", err)
	}
}

func TestInvalidSchemaUUIDRemainsRejectedAfterReload(t *testing.T) {
	for _, variant := range []string{"extra", "missing", "replaced"} {
		t.Run(variant, func(t *testing.T) {
			dir, p, j, head := fixture(t)
			c := comment(p, head)
			var m map[string]any
			if err := json.Unmarshal(testMetadata(t, c.Body, taskMarker), &m); err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "extra":
				m["extra"] = "unsupported"
			case "missing":
				delete(m, "priority")
			case "replaced":
				delete(m, "priority")
				m["extra"] = "unsupported"
			}
			body, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			c.Body = joinComment(taskMarker, body, "Read README")
			api := &fakeRemote{p: p, list: []Comment{c}}
			neverLaunch := func(context.Context, Policy, Task) (Terminal, error) {
				t.Fatal("rejected task launched")
				return Terminal{}, nil
			}
			worked, err := runCycle(context.Background(), dir, p, j, api, neverLaunch)
			if err != nil || worked || api.posts != 0 {
				t.Fatal(worked, err, api.posts)
			}
			_, j, err = loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			if rejected := j.Rejections[c.ID]; rejected.TaskID != taskID || rejected.Reason != "INVALID_TASK" || rejected.BodySHA != digest([]byte(c.Body)) {
				t.Fatal("UUID or rejection evidence lost")
			}
			reused := comment(p, head)
			reused.ID = 102
			api.list = append(api.list, reused)
			if _, err := runCycle(context.Background(), dir, p, j, api, neverLaunch); err == nil || api.posts != 0 {
				t.Fatal("rejected UUID reused")
			}
		})
	}
}

func TestPermissionDenialRemainsUncertain(t *testing.T) {
	dir, p, j, head := fixture(t)
	data := []byte(`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"blocked","permission_denials":[{"tool_name":"Bash"}]}`)
	if _, err := parseTerminal(data); !errors.Is(err, errPermissionDenied) {
		t.Fatal("permission denial not distinguished", err)
	}
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		return parseTerminal(data)
	})
	if err == nil || worked || api.posts != 0 {
		t.Fatal("denial published or accepted", err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].State != "UNCERTAIN" || j.Records[taskID].Outcome != "PERMISSION_DENIED" {
		t.Fatal("denial not persisted as uncertain", err)
	}
	if _, err := runCycle(context.Background(), dir, p, j, api, success); err == nil || api.posts != 0 {
		t.Fatal("uncertain denial did not block subsequent execution")
	}
}

func TestDurableTaskLimit(t *testing.T) {
	old, p, _, head := fixture(t)
	dir := filepath.Join(filepath.Dir(old), "capped")
	p.MaxTasks = 1
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := comment(p, head)
	second := comment(p, head)
	second.ID = 102
	second.Body = strings.Replace(second.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260099", 1)
	api := &fakeRemote{p: p, list: []Comment{first, second}}
	worked, err := runCycle(context.Background(), dir, p, j, api, success)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	p, j, err = loadState(dir)
	if err != nil || !taskLimitReached(p, j) {
		t.Fatal("durable cap missing", err)
	}
	worked, err = runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("task cap bypassed")
		return Terminal{}, nil
	})
	if err != nil || worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	// The validation suite may itself run inside an active Dispatcher task.
	// Keep the real locking behavior but isolate this fixture from its lock.
	lockDir := filepath.Join(t.TempDir(), "dispatcher-lock")
	acquireLock := func() (*os.File, error) { return lockDispatcherAt(lockDir) }
	held, err := acquireLock()
	if err != nil {
		t.Fatal(err)
	}
	err = runWithContainerLock(dir, time.Minute, nil, acquireLock)
	if closeErr := held.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "dispatcher already active or lock unavailable") {
		t.Fatal("restart must reject a held container lock", err)
	}
	if err := runWithContainerLock(dir, time.Minute, nil, acquireLock); err != nil {
		t.Fatal("exhausted restart must exit without transport", err)
	}
	released, err := acquireLock()
	if err != nil {
		t.Fatal("restart did not release container lock", err)
	}
	if err := released.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyCheckIsNonMutating(t *testing.T) {
	old, p, _, _ := fixture(t)
	dir := filepath.Join(filepath.Dir(old), "new-state")
	if err := checkPolicy(dir, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check created state", err)
	}
	if err := checkPolicy(old, p); err == nil {
		t.Fatal("existing state accepted")
	}
	p.StateStorage = "persistent"
	if err := checkPolicy(dir, p); err != nil {
		t.Fatal("declared persistent storage rejected", err)
	}
	p.StateStorage = "invalid"
	if err := checkPolicy(dir, p); err == nil {
		t.Fatal("invalid storage accepted")
	}
	p.StateStorage = ""
	p.MaxTasks = -1
	if err := checkPolicy(dir, p); err == nil {
		t.Fatal("negative cap accepted")
	}
}

func TestPolicyExamplesRequireExplicitConfiguration(t *testing.T) {
	command, err := policyExample("command")
	if err != nil || !commandOnly(command) || command.Claude != "" || command.ClaudeConfigDir != "" || command.SecretScanner != "" || command.MaxTasks != 1 || len(command.ApprovedHeads) != 1 || time.Now().Before(command.Expires) {
		t.Fatal("unsafe command template", err)
	}
	for _, profile := range []string{"goal-readonly", "goal-validation"} {
		p, err := policyExample(profile)
		if err != nil || p.Profile != profile || p.MaxTasks != 1 || time.Now().Before(p.Expires) {
			t.Fatal("unsafe template", err)
		}
		if err := validateProfile(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApprovedHeadSessionCreatesSeparateWorktrees(t *testing.T) {
	old, p, _, firstHead := fixture(t)
	cmd := exec.Command("git", "-C", p.Workspace, "-c", "user.name=Test",
		"-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "second")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second commit: %v %s", err, b)
	}
	b, err := exec.Command("git", "-C", p.Workspace, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	secondHead := strings.TrimSpace(string(b))
	p.ApprovedHeads = []string{firstHead, secondHead}
	p.MaxTasks = 2
	dir := filepath.Join(filepath.Dir(old), "session")
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := comment(p, firstHead)
	second := comment(p, secondHead)
	second.ID = 102
	secondID := "6b90c027-ea3c-4b82-96d7-121220260099"
	second.Body = strings.Replace(second.Body, taskID, secondID, 1)
	api := &fakeRemote{p: p, list: []Comment{first, second}}
	launches := 0
	launch := func(ctx context.Context, worker Policy, task Task) (Terminal, error) {
		launches++
		if worker.Workspace != filepath.Join(dir, "worktree-"+task.ID) {
			t.Fatal("unexpected worktree")
		}
		head, _, err := workspaceState(ctx, worker)
		if err != nil || head != task.BaseSHA {
			t.Fatal("incorrect worker head", err)
		}
		return success(ctx, worker, task)
	}
	for range 2 {
		worked, err := runCycle(context.Background(), dir, p, j, api, launch)
		if err != nil || !worked {
			t.Fatal(worked, err)
		}
		_, j, err = loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	if launches != 2 || !taskLimitReached(p, j) {
		t.Fatal("session cap or launches incorrect")
	}
	for _, id := range []string{taskID, secondID} {
		if _, err := os.Stat(filepath.Join(dir, "worktree-"+id, ".git")); err != nil {
			t.Fatal("worktree not preserved", err)
		}
	}
	head, _, err := workspaceState(context.Background(), p)
	if err != nil || head != secondHead {
		t.Fatal("anchor changed", err)
	}
}

func TestSessionRejectsUnapprovedAndMissingCommit(t *testing.T) {
	old, p, _, head := fixture(t)
	missing := strings.Repeat("a", 40)
	p.ApprovedHeads = []string{missing}
	p.MaxTasks = 1
	dir := filepath.Join(filepath.Dir(old), "session")
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	unapproved := comment(p, head)
	approved := comment(p, missing)
	approved.ID = 102
	approvedID := "6b90c027-ea3c-4b82-96d7-121220260099"
	approved.Body = strings.Replace(approved.Body, taskID, approvedID, 1)
	api := &fakeRemote{p: p, list: []Comment{unapproved, approved}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("missing or unapproved commit launched")
		return Terminal{}, nil
	})
	if err == nil || worked || api.posts != 0 {
		t.Fatal("workspace failure accepted", worked, err)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Rejections[101].Reason != "STALE_HEAD" || j.Records[approvedID].State != "UNCERTAIN" {
		t.Fatal("reservation or rejection not preserved", err)
	}
	if _, err := runCycle(context.Background(), dir, p, j, api, success); err == nil {
		t.Fatal("ambiguous workspace preparation did not block")
	}
}

func TestSessionCatalogRequiresExplicitBound(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	if err := validateSession(p); err == nil {
		t.Fatal("unbounded session accepted")
	}
	p.MaxTasks = 1
	if err := validateSession(p); err != nil {
		t.Fatal(err)
	}
	p.ApprovedHeads = []string{head, head}
	if err := validateSession(p); err == nil {
		t.Fatal("duplicate heads accepted")
	}
}

func TestSessionInspectionsNeverLazyFetch(t *testing.T) {
	_, p, _, head := fixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Intercept every Git call, including diff/status in the anchor and worker,
	// and refuse any inspection not carrying the session's transport guards.
	shim := "#!/bin/sh\n" +
		"test \"$GIT_NO_LAZY_FETCH\" = 1 || exit 90\n" +
		"test \"${GIT_ALLOW_PROTOCOL+x}\" = x && test -z \"$GIT_ALLOW_PROTOCOL\" || exit 91\n" +
		"test \"$GIT_NO_REPLACE_OBJECTS\" = 1 || exit 92\n" +
		"exec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	if actual, _, err := workspaceState(context.Background(), p); err != nil || actual != head {
		t.Fatal("catalog inspection lost transport guards", err)
	}
	p.ApprovedHeads = nil
	if _, _, err := workspaceState(context.Background(), p); err == nil {
		t.Fatal("fixed workspace unexpectedly inherited catalog Git restrictions")
	}
}
