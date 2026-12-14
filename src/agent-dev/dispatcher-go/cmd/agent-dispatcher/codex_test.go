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
	if err != nil || got.Turns != 1 || got.Result != "verified fixture" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{
		strings.Replace(codexGood, "turn.completed", "turn.failed", 1),
		strings.Replace(codexGood, `"status":"completed"`, `"status":"declined"`, 1),
		strings.Replace(codexGood, "command_execution", "mcp_tool_call", 1),
		strings.Replace(codexGood, "command_execution", "file_change", 1),
		strings.Replace(codexGood, `"exit_code":0`, `"exit_code":1`, 1),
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

func TestCodexDevelopmentCatalogExecution(t *testing.T) {
	old, p, _, head := candidateFixture(t)
	home := filepath.Join(filepath.Dir(old), "private-codex")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(old), "codex-fixture")
	script := "#!/bin/sh\nset -eu\n" +
		"test \"$#\" = 14\n" +
		"test \"$1\" = exec; test \"$2\" = --json; test \"$3\" = --sandbox; test \"$4\" = workspace-write\n" +
		"test \"$5\" = --ephemeral; test \"$6\" = -c; test \"$7\" = 'approval_policy=\"never\"'\n" +
		"test \"$8\" = -c; test \"$9\" = sandbox_workspace_write.network_access=false\n" +
		"test \"${10}\" = --model; test \"${11}\" = test-model; test \"${12}\" = -c; test \"${13}\" = 'model_reasoning_effort=\"high\"'; test \"${14}\" = -\n" +
		"test \"$CODEX_HOME\" = '" + home + "'\n" +
		"test -z \"${GH_TOKEN+x}\"; test -z \"${OPENAI_API_KEY+x}\"; test -z \"${CLAUDE_CONFIG_DIR+x}\"\n" +
		"prompt=$(cat); printf '%s' \"$prompt\" | grep -Fq '日本語'; printf '%s' \"$prompt\" | grep -Fq 'Change README'\n" +
		"printf 'new\\n' > README.md\n" +
		"cat <<'EOF'\n" + codexGood + "\nEOF\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.CollaborationLanguage = "ja"
	p.Profiles = map[string]ExecutionProfile{
		"develop": {Mode: "goal-development", Agent: "codex", Model: "test-model", Effort: "high", MaxSeconds: 30, CodexExecutable: path, CodexHome: home, WritePaths: []string{"README.md"}},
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
	c := catalogComment(p, head, "develop", "Change README")
	api := &fakeRemote{p: p, list: []Comment{c}}
	worked, err := runCycle(context.Background(), dir, p, j, api, execute)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal(worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].Outcome != "DEVELOPMENT_READY" {
		t.Fatal("Codex candidate not retained", err)
	}
	m, err := parseResultMetadata(j.Records[taskID].Body)
	if err != nil || m.Agent != "codex" || m.RequestedModel != "test-model" || m.RequestedEffort != "high" ||
		m.Language != "ja" || m.Candidate == nil || m.Candidate.Files != 1 || !strings.Contains(j.Records[taskID].Body, "エージェント実行完了") {
		t.Fatal("missing candidate or requested model/language evidence", err)
	}
	bad := p.Profiles["develop"]
	bad.CodexHome = p.Workspace
	p.Profiles["develop"] = bad
	if validateCatalog(p) == nil {
		t.Fatal("workspace Codex home accepted")
	}
}

func TestCodexFileChangeEvidence(t *testing.T) {
	stream := strings.Replace(codexGood,
		"{\"type\":\"item.started\",\"item\":{\"id\":\"cmd\",\"type\":\"command_execution\",\"status\":\"in_progress\"}}\n{\"type\":\"item.completed\",\"item\":{\"id\":\"cmd\",\"type\":\"command_execution\",\"status\":\"completed\",\"exit_code\":0}}",
		`{"type":"item.completed","item":{"id":"patch","type":"file_change","status":"completed","changes":[{"path":"README.md","kind":"update"}]}}`, 1)
	if _, err := parseCodexTerminal([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseCodexTerminal([]byte(strings.Replace(stream, `"status":"completed"`, `"status":"failed"`, 1))); err == nil {
		t.Fatal("failed patch accepted")
	}
}
