package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const codexGood = `{"type":"thread.started","thread_id":"fixture"}
{"type":"turn.started"}
{"type":"item.started","item":{"id":"cmd","type":"command_execution","status":"in_progress"}}
{"type":"item.completed","item":{"id":"cmd","type":"command_execution","status":"completed","exit_code":0}}
{"type":"item.completed","item":{"id":"msg","type":"agent_message","text":"verified fixture"}}
{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`

func TestCodexTerminalEvidence(t *testing.T) {
	got, err := parseCodexTerminal([]byte(codexGood))
	if err != nil || !got.Codex || got.Turns != 1 || got.Result != "verified fixture" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{
		strings.Replace(codexGood, "turn.completed", "turn.failed", 1),
		strings.Replace(codexGood, `"status":"completed"`, `"status":"declined"`, 1),
		strings.Replace(codexGood, "command_execution", "mcp_tool_call", 1),
		strings.Replace(codexGood, "command_execution", "file_change", 1),
		strings.Replace(codexGood, "command_execution", "unknown", 1),
		strings.Replace(codexGood, `"exit_code":0`, `"unused":0`, 1),
		codexGood[:strings.LastIndex(codexGood, "\n")],
		codexGood + "\n" + `{"type":"error","message":"late"}`,
		strings.Replace(codexGood, "verified fixture", strings.Repeat("x", 16385), 1),
	} {
		if _, err := parseCodexTerminal([]byte(bad)); err == nil {
			t.Fatal("invalid Codex evidence accepted")
		}
	}
}

func TestCodexReadOnlyCatalogExecution(t *testing.T) {
	old, p, _, head := fixture(t)
	home := filepath.Join(filepath.Dir(old), "private-codex")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	// A local fixture executable checks exact CLI arguments, explicit
	// config home, absence of ambient auth tokens and stdin prompt.
	path := filepath.Join(filepath.Dir(old), "codex-fixture")
	script := "#!/bin/sh\nset -eu\n" +
		"test \"$#\" = 8\n" +
		"test \"$1\" = exec; test \"$2\" = --json; test \"$3\" = --sandbox; test \"$4\" = read-only\n" +
		"test \"$5\" = --ephemeral; test \"$6\" = -c; test \"$7\" = 'approval_policy=\"never\"'\n" +
		"test \"$8\" = -\n"
	script += "test \"$CODEX_HOME\" = '" + home + "'\n" +
		"test -z \"\${GH_TOKEN+x}\"; test -z \"\${OPENAI_API_KEY+x}\"; test -z \"\${CLAUDE_CONFIG_DIR+x}\"\n" +
		"cat | grep -Fq 'Read README'\n" +
		"cat <<'EOF'\n" + codexGood + "\nEOF\n"
	// Consume the full stdin before exiting; grep runs against a small prompt.
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	p.Profiles = map[string]ExecutionProfile{
		"review": {Mode: "codex-readonly", MaxSeconds: 30, CodexExecutable: path, CodexHome: home},
	}
	t.Setenv("GH_TOKEN", "synthetic")
	t.Setenv("OPENAI_API_KEY", "synthetic")
	t.Setenv("CODEX_HOME", "/wrong")
	t.Setenv("CLAUDE_CONFIG_DIR", "/wrong-claude")
	dir := old + "-codex"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := catalogComment(p, head, "review", "Read README")
	api := &fakeRemote{p: p, list: []Comment{c}}
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].Outcome != "CODEX_CLI_OK" ||
		j.Records[taskID].Result != "verified fixture" {
		t.Fatal("Codex terminal not retained", err)
	}
	bad := p.Profiles["review"]
	bad.CodexHome = p.Workspace
	p.Profiles["review"] = bad
	if validateCatalog(p) == nil {
		t.Fatal("workspace Codex home accepted")
	}
}
