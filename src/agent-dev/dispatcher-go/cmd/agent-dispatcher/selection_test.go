package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLocalAgentSelection(t *testing.T) {
	_, p, _, head := fixture(t)
	p.Model, p.Effort, p.CollaborationLanguage = "sonnet", "medium", "ja"
	args, err := claudeArgs(p, Task{Profile: "goal-readonly", Timeout: 10, Prompt: "確認"})
	if err != nil || !strings.Contains(strings.Join(args, "\n"), "--model\nsonnet\n--effort\nmedium") ||
		!strings.Contains(strings.Join(args, "\n"), "日本語") {
		t.Fatal(args, err)
	}
	for _, model := range []string{"--dangerously-skip-permissions", "a b", "a\n--model"} {
		if validAgentSelection(model, "medium") {
			t.Fatal("invalid model accepted")
		}
	}
	if validAgentSelection("sonnet", `x" -c approval_policy="on-request"`) || validLanguage("fr") {
		t.Fatal("invalid selection accepted")
	}
	p.Model, p.Effort = "", ""
	p.ApprovedHeads, p.MaxTasks = []string{head}, 1
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/true"}}}
	c := catalogComment(p, head, "check", "run")
	task, err := parseTask(c, p, head, time.Now())
	if err != nil || task.Language != "ja" || !strings.Contains(task.Prompt, "検証を実行") {
		t.Fatal("Japanese fixed prompt not admitted", err)
	}
	task.Prompt = commandPrompt(Task{Profile: task.Profile, BaseSHA: task.BaseSHA, Language: "en"})
	if _, err := executeCommand(context.Background(), p, task, p.Profiles["check"], nil); err == nil {
		t.Fatal("wrong language command accepted")
	}
	bad := p.Profiles["check"]
	bad.Model = "sonnet"
	p.Profiles["check"] = bad
	if validateCatalog(p) == nil {
		t.Fatal("model on fixed command accepted")
	}
}

func TestJapaneseCanonicalStatus(t *testing.T) {
	s := statusSnapshot{Version: 2, Language: "ja", Phase: "IDLE", MaxTasks: 3}
	body, err := s.body()
	if err != nil || !strings.Contains(body, "許可されたタスクを待機中") || !strings.Contains(body, "公開済み") {
		t.Fatal(body, err)
	}
	if _, err := parseStatus(body); err != nil {
		t.Fatal(err)
	}
	if _, err := parseStatus(strings.Replace(body, "待機中", "実行中", 1)); err == nil {
		t.Fatal("modified Japanese status accepted")
	}
}

func TestOrdinaryConversationDoesNotAdmitTask(t *testing.T) {
	_, p, j, head := fixture(t)
	task := comment(p, head)
	ordinary := []Comment{}
	for i, body := range []string{"設計方針を確認してください", "@codex review", "進捗報告\n" + task.Body, "Implementation complete"} {
		c := task
		c.ID, c.Body = int64(110+i), body
		ordinary = append(ordinary, c)
	}
	untrusted := task
	untrusted.ID, untrusted.User.ID = 120, p.Publisher
	ordinary = append(ordinary, untrusted)
	if got, err := selectTask(ordinary, j, p, head, time.Now()); err != nil || got != nil || len(j.Records) != 0 || len(j.Rejections) != 0 {
		t.Fatal("ordinary conversation must not reserve or reject tasks", got, err)
	}
	got, err := selectTask(append(ordinary, task), j, p, head, time.Now())
	if err != nil || got == nil || got.CommentID != task.ID {
		t.Fatal("explicit authorized task not selected", got, err)
	}
}
