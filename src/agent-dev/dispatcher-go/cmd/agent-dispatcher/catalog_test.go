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
	_ = json.Unmarshal([]byte(strings.TrimPrefix(c.Body, taskMarker)), &fields)
	fields["profile"] = profile
	fields["prompt"] = prompt
	data, _ := json.Marshal(fields)
	c.Body = taskMarker + string(data)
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

func TestDirectCommandExitAndJournal(t *testing.T) {
	old, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/sh", "-c", "printf measured; exit 7"}},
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
		if _, err := execute(context.Background(), p, Task{Profile: "check", BaseSHA: head, Timeout: 1, Prompt: "run"}); err == nil {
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
