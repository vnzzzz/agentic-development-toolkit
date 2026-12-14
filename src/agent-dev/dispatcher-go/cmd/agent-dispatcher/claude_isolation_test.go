package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeArgsWorkerIsolation(t *testing.T) {
	p := Policy{Profile: "goal-validation", MaxSeconds: 60, ValidationCommands: []string{"make validate"}}
	args, err := claudeArgs(p, Task{Profile: p.Profile, Timeout: 30, Prompt: "Check"})
	if err != nil {
		t.Fatal(err)
	}
	value := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if value("--setting-sources") != "user,project" || value("--permission-mode") != "dontAsk" {
		t.Fatal("settings sources or permission mode changed")
	}
	var settings struct {
		DisableAllHooks           bool `json:"disableAllHooks"`
		EnableAllProjectMCPs      bool `json:"enableAllProjectMcpServers"`
		DisableClaudeAiConnectors bool `json:"disableClaudeAiConnectors"`
	}
	if json.Unmarshal([]byte(value("--settings")), &settings) != nil || !settings.DisableAllHooks || settings.EnableAllProjectMCPs || !settings.DisableClaudeAiConnectors {
		t.Fatal("hooks, project MCP or cloud connectors not disabled by flag settings")
	}
	var mcp struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal([]byte(value("--mcp-config")), &mcp) != nil || mcp.Servers == nil || len(mcp.Servers) != 0 {
		t.Fatal("MCP configuration is not explicitly empty")
	}
	joined := "\n" + strings.Join(args, "\n") + "\n"
	for _, want := range []string{"\n--strict-mcp-config\n", "\n--tools\nRead,Glob,Grep,Bash\n"} {
		if !strings.Contains(joined, want) {
			t.Fatal("missing", want)
		}
	}
	// No blanket bare mode (it drops project instructions and skills), no
	// permission bypass, and nothing that would disable skills or slash commands.
	for _, banned := range []string{"--max-turns", "--bare", "--dangerously-skip-permissions", "--disable-slash-commands", "--allow-dangerously-skip-permissions"} {
		if strings.Contains(joined, "\n"+banned+"\n") {
			t.Fatal("banned flag", banned)
		}
	}
	// A variadic flag must not swallow the prompt: the prompt stays last.
	if !strings.Contains(args[len(args)-1], "Local validation policy") {
		t.Fatal("prompt position changed")
	}
	for i, a := range args {
		if a == "--mcp-config" && args[i+2] != "--strict-mcp-config" {
			t.Fatal("variadic MCP flag may consume following arguments")
		}
	}
}

func TestClaudeEnvUsesDedicatedHome(t *testing.T) {
	got := claudeEnv([]string{"HOME=/h", "CLAUDE_CONFIG_DIR=/interactive", "PATH=/bin"}, "/dedicated")
	count := 0
	for _, v := range got {
		if strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") {
			count++
			if v != "CLAUDE_CONFIG_DIR=/dedicated" {
				t.Fatal("ambient config directory survived")
			}
		}
	}
	if count != 1 {
		t.Fatal("expected exactly one CLAUDE_CONFIG_DIR")
	}
}

func TestVerifyClaudeInit(t *testing.T) {
	tools := []string{"Read", "Glob"}
	good := claudeInit("Read", "Glob")
	result := `{"type":"result"}`
	if err := verifyClaudeInit([]byte(good+"\n"+result), tools); err != nil {
		t.Fatal(err)
	}
	// Reconstruct the safe plugin projection from the reported real
	// Claude Code 2.1.346 init (not a retained full event).
	builtin := `{"type":"system","subtype":"init","tools":["Read","Glob"],"mcp_servers":[],"plugins":[{"name":"cc-plugin-agents-md","path":"builtin","source":"cc-plugin-agents-md@builtin"},{"name":"cc-plugin-privacy","path":"builtin","source":"cc-plugin-privacy@builtin"},{"name":"cc-plugin-plugin-authoring","path":"builtin","source":"cc-plugin-plugin-authoring@builtin"},{"name":"cc-plugin-verbs","path":"builtin","source":"cc-plugin-verbs@builtin"}]}`
	if err := verifyClaudeInit([]byte(builtin+"\n"+result), tools); err != nil {
		t.Fatal("observed builtin projection rejected", err)
	}
	for name, stream := range map[string]string{
		"mcp server":       `{"type":"system","subtype":"init","tools":["Read"],"mcp_servers":[{"name":"x","status":"connected"}]}`,
		"mcp tool":         claudeInit("Read", "mcp__synthetic__read"),
		"extra tool":       claudeInit("Read", "WebFetch"),
		"plugin":           `{"type":"system","subtype":"init","tools":["Read"],"mcp_servers":[],"plugins":[{"name":"p"}]}`,
		"external path":    strings.Replace(builtin, `"path":"builtin"`, `"path":"/external/plugin"`, 1),
		"external source":  strings.Replace(builtin, "cc-plugin-agents-md@builtin", "cc-plugin-agents-md@marketplace", 1),
		"wrong name":       strings.Replace(builtin, `"name":"cc-plugin-agents-md"`, `"name":"other"`, 1),
		"duplicate plugin": strings.Replace(builtin, "cc-plugin-privacy", "cc-plugin-agents-md", 2),
		"no plugins":       `{"type":"system","subtype":"init","tools":["Read"],"mcp_servers":[]}`,
		"null plugins":     `{"type":"system","subtype":"init","tools":["Read"],"mcp_servers":[],"plugins":null}`,
		"no tools key":     `{"type":"system","subtype":"init","mcp_servers":[]}`,
		"no mcp key":       `{"type":"system","subtype":"init","tools":["Read"]}`,
		"no init":          result,
		"duplicate":        good + "\n" + good,
		"undecodable":      good + "\nnot json",
		"mcp not empty":    `{"type":"system","subtype":"init","tools":[],"mcp_servers":["x"]}`,
	} {
		if err := verifyClaudeInit([]byte(stream), tools); !errors.Is(err, errClaudeConfig) {
			t.Fatal("accepted", name)
		}
	}
	if classifyTaskFailure("EXECUTE", errClaudeConfig, nil, 0).Reason != "CLAUDE_CONFIG_UNEXPECTED" {
		t.Fatal("fixed reason missing")
	}
}

// Actual adapter against a local executable: the dedicated home and hardened
// flags reach the process, ambient values do not, and effective configuration
// reported by the CLI is enforced. This is not a model-permission test.
func TestExecuteClaudeWorkerContract(t *testing.T) {
	dir, p, _, head := fixture(t)
	p.Claude = filepath.Join(filepath.Dir(dir), "contract-claude")
	write := func(init string) {
		script := "#!/bin/sh\nset -eu\n" +
			"test \"$CLAUDE_CONFIG_DIR\" = '" + p.ClaudeConfigDir + "'\n" +
			"seen=0; for a in \"$@\"; do case \"$a\" in --strict-mcp-config) seen=$((seen+1));; esac; done; test \"$seen\" = 1\n" +
			"printf '%s\\n' '" + init + "'\n" +
			"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":1,\"result\":\"ok\"}'\n"
		if err := os.WriteFile(p.Claude, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/interactive-home")
	task := Task{Profile: "goal-readonly", BaseSHA: head, Timeout: 10, Prompt: "Read"}
	write(claudeInit("Read"))
	if _, err := execute(context.Background(), p, task); err != nil {
		t.Fatal(err)
	}
	for name, init := range map[string]string{
		"mcp server": `{"type":"system","subtype":"init","tools":["Read"],"mcp_servers":[{"name":"x"}],"plugins":[]}`,
		"extra tool": claudeInit("Read", "Bash"),
	} {
		write(init)
		if _, err := execute(context.Background(), p, task); !errors.Is(err, errClaudeConfig) {
			t.Fatal("unexpected effective configuration accepted", name, err)
		}
	}
}

func TestCodexKeepsSandboxApprovalAndNetworkConstraints(t *testing.T) {
	args := strings.Join(codexArgs(ExecutionProfile{}), "\n")
	for _, want := range []string{"--sandbox\nworkspace-write", `approval_policy="never"`, "sandbox_workspace_write.network_access=false", "--ephemeral"} {
		if !strings.Contains(args, want) {
			t.Fatal("missing", want)
		}
	}
	for _, banned := range []string{"danger-full-access", "--dangerously-bypass-approvals-and-sandbox", "--full-auto", "network_access=true"} {
		if strings.Contains(args, banned) {
			t.Fatal("banned", banned)
		}
	}
	for _, v := range codexEnv([]string{"CLAUDE_CONFIG_DIR=/x", "CODEX_HOME=/ambient", "PATH=/bin"}, "/dedicated") {
		if strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") || v == "CODEX_HOME=/ambient" {
			t.Fatal("ambient configuration reached Codex")
		}
	}
}
