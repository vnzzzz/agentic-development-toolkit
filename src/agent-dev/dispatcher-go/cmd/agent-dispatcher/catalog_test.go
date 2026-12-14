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

func catalogComment(p Policy, head, profile, prompt string) Comment {
	c := comment(p, head)
	var fields map[string]any
	_ = json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields)
	fields["profile"] = profile
	data, _ := json.Marshal(fields)
	if prompt == "run" {
		prompt = commandPrompt(Task{Profile: profile, BaseSHA: head, Language: p.CollaborationLanguage})
	}
	c.Body = joinComment(taskMarker, data, prompt)
	return c
}

func TestCatalogPolicyAndWire(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.Profiles = map[string]ExecutionProfile{
		"inspect": {Mode: "goal-readonly"},
		"check":   {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/true"}},
	}
	if err := validateCatalog(p); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"inspect", "check"} {
		prompt := "Inspect"
		if name == "check" {
			prompt = "run"
		}
		if _, err := parseTask(catalogComment(p, head, name, prompt), p, head, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []Comment{
		catalogComment(p, head, "unknown", "run"),
		catalogComment(p, head, "goal-readonly", "Inspect"),
		catalogComment(p, head, "check", "run arbitrary args"),
	} {
		if _, err := parseTask(c, p, head, time.Now()); err == nil {
			t.Fatal("unapproved profile/request")
		}
	}
	p.Profile = "goal-readonly"
	if validateCatalog(p) == nil {
		t.Fatal("mixed legacy and catalog")
	}
	p.Profile = ""
	p.ApprovedHeads = nil
	if validateCatalog(p) == nil {
		t.Fatal("unbounded catalog")
	}
}

func TestCommandOnlyPolicy(t *testing.T) {
	dir, original, _, head := fixture(t)
	command := ExecutionProfile{Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/true"}}
	p := original
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	p.Profiles = map[string]ExecutionProfile{"check": command}
	if err := validatePolicy(p, dir+"-command"); err != nil {
		t.Fatal("existing policy rejected", err)
	}
	p.Claude, p.ClaudeConfigDir = "", ""
	if err := validatePolicy(p, dir+"-command"); err != nil {
		t.Fatal("command-only policy rejected", err)
	}
	cases := []struct {
		name   string
		mutate func(*Policy)
	}{
		{"mixed", func(p *Policy) {
			p.Profiles = map[string]ExecutionProfile{"check": command, "read": {Mode: "goal-readonly"}}
		}},
		{"legacy", func(p *Policy) { p.Profiles = nil }},
		{"empty", func(p *Policy) { p.Profiles = map[string]ExecutionProfile{} }},
		{"unbounded", func(p *Policy) { p.ApprovedHeads = nil }},
		{"invalid-command", func(p *Policy) {
			p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"relative"}}}
		}},
		{"missing-scanner", func(p *Policy) { p.SecretScanner = filepath.Join(t.TempDir(), "missing") }},
		{"partial-claude", func(p *Policy) { p.Claude = original.Claude }},
		{"partial-home", func(p *Policy) { p.ClaudeConfigDir = original.ClaudeConfigDir }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			invalid := p
			tc.mutate(&invalid)
			if err := validatePolicy(invalid, dir+"-command"); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestDirectCommandExitAndJournal(t *testing.T) {
	old, p, _, head := fixture(t)
	p.Claude, p.ClaudeConfigDir = "", ""
	t.Setenv("CLAUDE_CONFIG_DIR", "/ambient/claude")
	t.Setenv("CODEX_HOME", "/ambient/codex")
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/sh", "-c", `test -z "${CLAUDE_CONFIG_DIR+x}${CODEX_HOME+x}" || exit 99; printf measured; exit 7`}},
		"pass":  {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/true"}},
	}
	dir := old + "-catalog"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := catalogComment(p, head, "check", "run")
	api := &fakeRemote{p: p, list: []Comment{first}}
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	record := j.Records[taskID]
	if record.State != "PUBLISHED" || record.Outcome != "COMMAND_EXITED" ||
		!strings.Contains(record.Body, `"exit_code":7`) || !strings.Contains(record.Result, digest([]byte("measured"))) {
		t.Fatal("actual command result missing")
	}
	if record.Execution == nil || record.Execution.WallMS == nil || record.Execution.ExitCode == nil || *record.Execution.ExitCode != 7 {
		t.Fatal("durable execution evidence missing", record.Execution)
	}
	if summary := summarizeExecution(j); summary.LaunchIntents != 1 || summary.AdapterReturns != 1 || summary.NonzeroExits != 1 || summary.Published != 1 {
		t.Fatal("unexpected execution summary", summary)
	}
	second := catalogComment(p, head, "pass", "run")
	second.ID = 102
	second.Body = strings.Replace(second.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260011", 1)
	api.list = append(api.list, second)
	worked, err = runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.posts != 2 || !taskLimitReached(p, j) {
		t.Fatal(worked, err, api.posts)
	}
}

func TestCatalogSourcePath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PYTHONPATH", "/wrong/checkout")
	src := filepath.Join(root, "src")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	env, err := profileEnv(root, "src")
	if err != nil || !strings.Contains(strings.Join(env, "\n"), "PYTHONPATH="+src) ||
		strings.Contains(strings.Join(env, "\n"), "/wrong/checkout") || os.Getenv("PYTHONPATH") != "/wrong/checkout" {
		t.Fatal("source binding", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "shadow")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"shadow", "../", "missing"} {
		if _, err := profileEnv(root, path); err == nil {
			t.Fatal("invalid source accepted", path)
		}
	}
}

func TestDirectCommandAmbiguityAndDrift(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	for _, command := range []string{"sleep 5", "kill -TERM $$", "touch unexpected.txt"} {
		p.Profiles = map[string]ExecutionProfile{
			"check": {Mode: "command", MaxSeconds: 2, Argv: []string{"/bin/sh", "-c", command}},
		}
		if _, err := execute(context.Background(), p, Task{Profile: "check", BaseSHA: head, Timeout: 1, Prompt: commandPrompt(Task{Profile: "check", BaseSHA: head})}); err == nil {
			t.Fatal("ambiguous or drifting command accepted", command)
		}
	}
}

func TestNonzeroExitWithIncompleteStdout(t *testing.T) {
	setsid, err := exec.LookPath("setsid")
	if err != nil {
		t.Fatal("setsid required for Linux detached process regression", err)
	}
	// The parent exits normally with code 7 while a detached child retains
	// stdout beyond WaitDelay. Incomplete capture must never be published.
	// The child self-terminates; the Dispatcher cannot guarantee detached
	// descendant cancellation.
	command := `"$1" /bin/sh -c 'touch detached-ready; sleep 3; printf late' & while [ ! -f detached-ready ]; do sleep 0.01; done; printf initial; exit 7`
	data, code, err := runCommandExit(context.Background(), 10*time.Second, 1024,
		t.TempDir(), []string{"PATH=/usr/bin:/bin"}, nil, "/bin/sh", "-c", command, "fixture", setsid)
	if err == nil || code != -1 || data != nil || !strings.Contains(err.Error(), "stdout collection incomplete") {
		t.Fatal("incomplete nonzero exit accepted", code, string(data), err)
	}
}

func TestEvidenceAcrossFailedAndCorrectedCommits(t *testing.T) {
	old, p, _, _ := fixture(t)
	// Generic consumer fixture: the same locally approved executable and
	// relative script path must run against each exact checked-out commit.
	commit := func(script string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p.Workspace, "check.sh"), []byte(script), 0600); err != nil {
			t.Fatal(err)
		}
		git := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", p.Workspace}, args...)...)
			b, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git: %v %s", err, b)
			}
			return strings.TrimSpace(string(b))
		}
		git("add", "check.sh")
		git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture change")
		return git("rev-parse", "HEAD")
	}
	failedHead := commit("printf failing; exit 7\n")
	fixedHead := commit("printf corrected; exit 0\n")
	p.ApprovedHeads = []string{failedHead, fixedHead}
	p.MaxTasks = 2
	p.PublishText = false
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/sh", "check.sh"}},
	}
	dir := old + "-evidence"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeRemote{p: p}
	first := catalogComment(p, failedHead, "check", "run")
	second := catalogComment(p, fixedHead, "check", "run")
	second.ID = 102
	second.Body = strings.Replace(second.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260021", 1)
	for i, tc := range []struct {
		comment Comment
		head    string
		exit    int
		stdout  string
	}{
		{first, failedHead, 7, "failing"},
		{second, fixedHead, 0, "corrected"},
	} {
		api.list = append(api.list, tc.comment)
		worked, err := runCycle(context.Background(), dir, p, j, api, execute)
		if err != nil || !worked || api.posts != i+1 {
			t.Fatal("execution did not publish", worked, err, api.posts)
		}
		_, j, err = loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := api.list[len(api.list)-1]
		var result struct {
			TaskID    string `json:"task_id"`
			CommentID int64  `json:"comment_id"`
			TaskSHA   string `json:"task_sha256"`
			BaseSHA   string `json:"base_sha"`
			PolicySHA string `json:"policy_sha256"`
			ResultSHA string `json:"result_sha256"`
			Outcome   string `json:"outcome"`
			Exit      *int   `json:"exit_code"`
			Text      string `json:"result"`
		}
		if err := json.Unmarshal(testMetadata(t, c.Body, resultMarker), &result); err != nil {
			t.Fatal(err)
		}
		record := j.Records[result.TaskID]
		if result.BaseSHA != tc.head || result.PolicySHA != j.PolicySHA ||
			result.CommentID != tc.comment.ID || result.TaskSHA != digest([]byte(tc.comment.Body)) ||
			result.Outcome != "COMMAND_EXITED" || result.Exit == nil || *result.Exit != tc.exit ||
			result.Text != "" || result.ResultSHA != digest([]byte(record.Result)) ||
			!strings.Contains(record.Result, digest([]byte(tc.stdout))) ||
			record.RemoteID != c.ID || record.State != "PUBLISHED" {
			t.Fatal("inconsistent execution evidence")
		}
	}
	if !taskLimitReached(p, j) || len(j.Records) != 2 {
		t.Fatal("durable cap or rework identity mismatch")
	}
	// No third reservation and no duplicate result after restart.
	worked, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("replayed completed task")
		return Terminal{}, nil
	})
	if err != nil || worked || api.posts != 2 {
		t.Fatal("unexpected replay", worked, err)
	}
}
