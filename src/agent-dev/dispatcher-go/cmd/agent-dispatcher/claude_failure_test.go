package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeFailureDiagnostics(t *testing.T) {
	init := claudeInit("Read") + "\n"
	result := `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"private-output"}`
	// The raw tool input is private and must not reach the journal or status.
	denied := `{"type":"result","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"private-command","file_path":"/private-path"}}]}`
	for _, tc := range []struct {
		name, stream, action, reason string
	}{
		{"start", "", "", "CLAUDE_START_FAILED"},
		{"exit", "private-output", "exit 7", "CLAUDE_CLI_EXIT"},
		{"signal", "private-output", "kill -KILL $$", "FAILED"},
		{"malformed", init + "private-output", "exit 0", "CLAUDE_EVENT_INVALID"},
		{"missing type", init + "{}", "exit 0", "CLAUDE_EVENT_INVALID"},
		{"missing result", init, "exit 0", "CLAUDE_RESULT_INVALID"},
		{"misplaced", init + result + "\n" + result, "exit 0", "CLAUDE_RESULT_INVALID"},
		{"invalid result", init + `{"type":"result"}`, "exit 0", "CLAUDE_RESULT_INVALID"},
		{"permission", init + denied, "exit 0", "PERMISSION_DENIED"},
		// The terminal event is not parsed after a nonzero exit, so no denial evidence exists.
		{"permission with nonzero exit", init + denied, "exit 3", "CLAUDE_CLI_EXIT"},
		{"config", claudeInit("Bash") + "\n" + result, "exit 0", "CLAUDE_CONFIG_UNEXPECTED"},
		{"missing init", result, "exit 0", "CLAUDE_CONFIG_UNEXPECTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p, j, head := observedFixture(t)
			ctx := context.Background()
			api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
			o, err := openLiveObserver(ctx, dir, p, j, api)
			if err != nil {
				t.Fatal(err)
			}
			api.list = append(api.list, comment(p, head))
			path := filepath.Join(t.TempDir(), "private-worker-path")
			if tc.action != "" {
				script := "#!/bin/sh\necho private-stderr >&2\nprintf '%s\\n' '" + tc.stream + "'\n" + tc.action + "\n"
				if err := os.WriteFile(path, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			launch := func(ctx context.Context, worker Policy, task Task) (Terminal, error) {
				calls++
				worker.Claude = path
				task.Prompt = "private-prompt"
				return execute(ctx, worker, task)
			}
			worked, runErr := runObservedCycle(ctx, dir, p, j, api, launch, o)
			if worked || runErr == nil || calls != 1 {
				t.Fatal("expected one uncertain launch", runErr)
			}
			if err := o.finish(j, runErr, false); err != nil {
				t.Fatal(err)
			}
			_, j, err = loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			r := j.Records[taskID]
			if r.State != "UNCERTAIN" || r.Failure == nil || r.Failure.Stage != "EXECUTE" || r.Failure.Reason != tc.reason {
				t.Fatal("unexpected journal", r.State, r.Failure)
			}
			// Only a denial carries fixed evidence; no other failure gains any.
			if (tc.reason == "PERMISSION_DENIED") != (r.PermissionDenial != nil) ||
				(r.PermissionDenial != nil && (r.PermissionDenial.Total != 1 || r.PermissionDenial.Tools[denialShell] != 1 || r.PermissionDenial.BaseSHA != head)) {
				t.Fatal("unexpected denial evidence", r.PermissionDenial)
			}
			status := api.list[0].Body
			if api.posts != 1 || !strings.Contains(status, `"phase":"BLOCKED"`) || !strings.Contains(status, "EXECUTE_"+tc.reason) {
				t.Fatal("unexpected status", status)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "journal.json"))
			if err != nil || strings.Contains(string(raw)+status+runErr.Error(), "private-") {
				t.Fatal("missing journal or private data exposed")
			}
			if _, err := runCycle(ctx, dir, p, j, api, launch); err == nil || calls != 1 {
				t.Fatal("uncertain launch retried")
			}
		})
	}
}

func TestClaudeFailureBoundaries(t *testing.T) {
	for cause, want := range map[error]string{context.Canceled: "STOPPED", context.DeadlineExceeded: "DEADLINE"} {
		if f := classifyTaskFailure("EXECUTE", claudeCLIExit, cause, 0); f.Reason != want {
			t.Fatal(f)
		}
	}
	for _, err := range []error{errors.New("CLAUDE_CLI_EXIT"), claudeFailure("private-text"), errCommandStart} {
		if f := classifyTaskFailure("EXECUTE", err, nil, 0); f.Reason != "FAILED" {
			t.Fatal(f)
		}
	}
	r := Record{State: "UNCERTAIN"}
	if !validTaskFailure(r) {
		t.Fatal("legacy record rejected")
	}
	r.Failure = &TaskFailure{Stage: "EXECUTE", Reason: "FAILED"}
	if !validTaskFailure(r) {
		t.Fatal("legacy failure rejected")
	}
	r.Failure.Reason = "private-text"
	if validTaskFailure(r) {
		t.Fatal("unknown reason accepted")
	}
	r.Failure.Stage, r.Failure.Reason = "WORKTREE", string(claudeCLIExit)
	if validTaskFailure(r) {
		t.Fatal("Claude reason accepted outside execution")
	}
}
