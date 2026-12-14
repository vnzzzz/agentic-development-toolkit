package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func fixtureMetadata(body, marker string) []byte {
	b, _, err := splitComment(body, marker)
	if err != nil {
		panic(err)
	}
	return b
}

func fixturePrompt(body string) string {
	_, prompt, err := splitComment(body, taskMarker)
	if err != nil {
		panic(err)
	}
	return prompt
}

func testMetadata(t *testing.T, body, marker string) []byte {
	t.Helper()
	b, _, err := splitComment(body, marker)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMarkdownTaskSingleAuthority(t *testing.T) {
	dir, p, j, head := fixture(t)
	c := comment(p, head)
	raw := testMetadata(t, c.Body, taskMarker)
	prompt := "## Goal\n\n- Read README\n- Report evidence"
	c.Body = joinComment(taskMarker, raw, prompt)
	task, err := parseTask(c, p, head, time.Now())
	if err != nil || task.Prompt != prompt || task.SHA != digest([]byte(c.Body)) {
		t.Fatal("visible goal not authoritative", err)
	}
	api := &fakeRemote{p: p, list: []Comment{c}}
	if worked, err := runCycle(context.Background(), dir, p, j, api, success); !worked || err != nil {
		t.Fatal(worked, err)
	}
	result := j.Records[taskID].Body
	m, err := parseResultMetadata(result)
	if err != nil || m.TaskSHA != task.SHA || !strings.Contains(result, "### Agent report\n\npublic README") ||
		strings.Count(result, "public README") != 1 || !strings.Contains(result, "Execution is not acceptance") {
		t.Fatal("result not human-readable or bound", err)
	}
	if _, err := parseResultMetadata(result + "tampered"); err == nil {
		t.Fatal("changed display digest accepted")
	}
}

func TestMarkdownTaskRejectAmbiguity(t *testing.T) {
	_, p, _, head := fixture(t)
	c := comment(p, head)
	raw := testMetadata(t, c.Body, taskMarker)
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["prompt"] = "hidden conflicting goal"
	hidden, _ := json.Marshal(fields)
	for _, bad := range []string{
		"agent-dispatch/v2\n" + string(raw),
		"Ordinary comment\n" + c.Body,
		joinComment(taskMarker, hidden, "visible goal"),
		joinComment(taskMarker, raw, "goal\n<!-- second -->"),
		joinComment(taskMarker, raw, "goal\n-->"),
		joinComment(taskMarker, raw, "   "),
		c.Body + "\n" + c.Body,
	} {
		c.Body = bad
		if _, err := parseTask(c, p, head, time.Now()); err == nil {
			t.Fatal("ambiguous or old task accepted")
		}
	}
}

func TestMarkdownReportDisclosureAndMarkup(t *testing.T) {
	m := resultMetadata{Version: 3, Repo: "example/repo", TaskID: taskID, State: "COMPLETED", Outcome: "GOAL_CLI_OK"}
	report := "## Findings\n- @codex review\n- <!-- hidden -->\n- ![image](https://example.com/a)\n- &#64;claude"
	body, err := m.body(1, true, report)
	if err != nil || !strings.Contains(body, "## Findings") || strings.Contains(body, "@codex") ||
		strings.Contains(body, "<!-- hidden") || strings.Contains(body, "![image]") || strings.Contains(body, "\n- &#64;") {
		t.Fatal("unsafe or unreadable report", err)
	}
	body, err = m.body(1, false, report)
	if err != nil || strings.Contains(body, "Findings") || strings.Contains(body, "hidden") {
		t.Fatal("digest-only disclosure violated", err)
	}
}

func TestMarkdownStatusCanonical(t *testing.T) {
	s := statusSnapshot{Version: 2, Phase: "BLOCKED", Reason: "PR_ADVANCE_FAILED", MaxTasks: 5, Published: 1}
	body, err := s.body()
	if err != nil || !strings.Contains(body, "🛑 Dispatcher") || !strings.Contains(body, "| Published | 1 / 5 |") {
		t.Fatal("missing useful status", err)
	}
	if _, err := parseStatus(body); err != nil {
		t.Fatal(err)
	}
	if _, err := parseStatus(body + "changed visible status"); err == nil {
		t.Fatal("status display mismatch accepted")
	}
}

func TestMarkdownCommandReport(t *testing.T) {
	code := 1
	raw, err := json.Marshal(map[string]any{"exit_code": code, "argv_sha256": digest([]byte("argv")),
		"stdout_bytes": 23, "stdout_sha256": digest([]byte("output")), "stdout_tail": "FAIL: example\n@codex review"})
	if err != nil {
		t.Fatal(err)
	}
	m := resultMetadata{Version: 3, Repo: "example/repo", TaskID: taskID, State: "COMPLETED", Outcome: "COMMAND_EXITED", ExitCode: &code}
	body, err := m.body(1, true, string(raw))
	if err != nil || !strings.Contains(body, "Validation command returned nonzero") ||
		!strings.Contains(body, "| stdout bytes | 23 |") || !strings.Contains(body, "    FAIL: example") ||
		strings.Contains(body, "@codex") || strings.Contains(body, `"stdout_tail"`) {
		t.Fatal("command evidence not rendered safely", err)
	}
}
