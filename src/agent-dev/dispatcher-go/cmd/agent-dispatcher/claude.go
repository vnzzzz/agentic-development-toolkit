package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

func parseTerminal(data []byte) (Terminal, error) {
	var terminal Terminal
	count := 0
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	for i, line := range lines {
		var e Terminal
		if err := decodeJSON(line, &e); err != nil || e.Type == "" {
			return terminal, claudeEventInvalid
		}
		if e.Type == "result" {
			count++
			if i != len(lines)-1 {
				return terminal, claudeResultInvalid
			}
			terminal = e
		}
	}
	if count == 1 && len(terminal.Denied) > 0 {
		return terminal, claudeDenial(terminal.Denied)
	}
	if count != 1 || !terminal.completed() {
		return terminal, claudeResultInvalid
	}
	return terminal, nil
}

func (t Terminal) completed() bool {
	return t.Subtype == "success" && t.Error != nil && !*t.Error && t.Turns >= 1 &&
		len(t.Result) <= 16384 && strings.TrimSpace(t.Result) != ""
}

func claudeArgs(p Policy, t Task) ([]string, error) {
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	if t.Profile != policyProfile(p) || !validTaskTimeout(p, ExecutionProfile{Mode: policyProfile(p), MaxSeconds: p.MaxSeconds}, t.Timeout) {
		return nil, errors.New("task outside local profile")
	}
	tools := "Read"
	allowed := []string{"Read"}
	// Goal loops require hooks, which are disabled for every worker profile.
	prompt := "Use only Read to inspect files in this workspace. Do not modify files or run commands. " +
		"Report findings and any blockers, then stop.\n\nTask:\n" + t.Prompt
	if t.Profile == "goal-validation" || t.Profile == "goal-development" {
		tools = "Read,Glob,Grep"
		allowed = append(allowed, "Glob", "Grep")
		if t.Profile == "goal-development" {
			tools += ",Edit,Write"
			allowed = append(allowed, "Edit", "Write")
		}
		if len(p.ValidationCommands) > 0 {
			tools += ",Bash"
		}
		for _, cmd := range p.ValidationCommands {
			allowed = append(allowed, "Bash("+cmd+")")
		}
		// A bounded validation is a normal print request, not a Goal hook loop.
		// This guidance is supplementary to the CLI's actual permission rules.
		commands, err := json.Marshal(p.ValidationCommands)
		if err != nil {
			return nil, err
		}
		prompt = "Local validation policy: explicitly approved validation commands are " + string(commands) +
			". Issue each requested command verbatim and alone in a separate Bash call. " +
			"Do not add redirects, pipes, semicolons, &&, echo, wrappers, or other commands to validation invocations. " +
			"Prefer Read/Glob/Grep for inspection. If Bash is available, use only CLI-native read-only inspection within this worktree or the explicitly approved validation commands. " +
			"Use tool results to report success or failure; do not retry a denied command or claim unperformed work. " +
			"Finish with a bounded report, including any blockers.\n\nTask:\n" + t.Prompt
		if len(p.ValidationCommands) == 0 {
			// Also used by profiles without verify_profile: promise no later check.
			prompt = "No shell is available in this session, and no command can be run. " +
				"Use only Read, Glob, Grep, Edit and Write. Do not retry a denied request, and do not claim unperformed work or that the changes were tested. " +
				"Finish with a bounded report, including any blockers.\n\nTask:\n" + t.Prompt
		}
	}
	if t.Profile == "goal-development" {
		prompt = "Develop only inside this isolated task worktree and the locally specified candidate path scope. Do not stage, commit, push, change refs, use external services, or modify other workspaces. Leave edits for Dispatcher candidate capture. No production operations.\n\n" + prompt
	}
	args := []string{"--print", "--permission-mode", "dontAsk", "--tools", tools}
	if p.Model != "" {
		args = append(args, "--model", p.Model)
	}
	if p.Effort != "" {
		args = append(args, "--effort", p.Effort)
	}
	if p.CollaborationLanguage != "" {
		args = append(args, "--append-system-prompt", reportLanguage(p.CollaborationLanguage))
	}
	// Native controls only. User settings come from the dedicated
	// CLAUDE_CONFIG_DIR; project settings, CLAUDE.md and skills of the trusted
	// repository stay loaded; local settings are not. The inline flag settings
	// request hook/project MCP disabling and explicitly disable cloud connectors.
	// Managed settings still take precedence where the CLI specifies.
	args = append(args, "--setting-sources", "user,project", "--settings", claudeWorkerSettings)
	args = append(args, "--allowedTools")
	args = append(args, allowed...)
	return append(args, "--mcp-config", claudeNoMCP, "--strict-mcp-config",
		"--output-format", "stream-json", "--verbose", prompt), nil
}

const (
	claudeWorkerSettings = `{"disableAllHooks":true,"enableAllProjectMcpServers":false,"disableClaudeAiConnectors":true}`
	// Explicitly empty: with --strict-mcp-config no MCP server is configured.
	claudeNoMCP = `{"mcpServers":{}}`
)

// The worker uses the dedicated Claude home from local policy, never the
// ambient or interactive CLAUDE_CONFIG_DIR, and no credential is copied.
func claudeEnv(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if !strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") {
			out = append(out, v)
		}
	}
	return append(out, "CLAUDE_CONFIG_DIR="+home)
}

func claudeToolList(args []string) []string {
	for i, a := range args {
		if a == "--tools" && i+1 < len(args) {
			return strings.Split(args[i+1], ",")
		}
	}
	return nil
}

var errClaudeConfig = errors.New("effective Claude configuration outside worker contract")

// Observed, not assumed: the CLI's own init event reports the effective tool,
// MCP and plugin set. Any surprise fails closed. This is evidence for this CLI
// version's reporting after the CLI returns, not a preventive sandbox. The
// dedicated configuration is trusted; hooks are switched off by flags.
func verifyClaudeInit(data []byte, tools []string) error {
	allowed := map[string]bool{}
	for _, tool := range tools {
		allowed[tool] = true
	}
	inits := 0
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e struct {
			Type    string             `json:"type"`
			Subtype string             `json:"subtype"`
			Tools   *[]string          `json:"tools"`
			MCP     *[]json.RawMessage `json:"mcp_servers"`
			Plugins *[]struct {
				Name   string `json:"name"`
				Path   string `json:"path"`
				Source string `json:"source"`
			} `json:"plugins"`
		}
		if decodeJSON(line, &e) != nil || e.Type == "" {
			// Malformed events are distinct from a valid stream with missing
			// or unexpected init evidence. Both block publication.
			return claudeEventInvalid
		}
		if e.Type != "system" || e.Subtype != "init" {
			continue
		}
		inits++
		if e.Tools == nil || e.MCP == nil || len(*e.MCP) != 0 || e.Plugins == nil {
			return errClaudeConfig
		}
		// Claude 2.1.346 reports CLI-bundled plugins with both origin
		// markers. Do not pin the changing list of builtin names, accept
		// a name alone, or treat this metadata as cryptographic provenance.
		seen := map[string]bool{}
		for _, plugin := range *e.Plugins {
			if plugin.Name == "" || strings.TrimSpace(plugin.Name) != plugin.Name ||
				strings.ContainsAny(plugin.Name, "@/\\\r\n\x00") ||
				plugin.Path != "builtin" || plugin.Source != plugin.Name+"@builtin" || seen[plugin.Name] {
				return errClaudeConfig
			}
			seen[plugin.Name] = true
		}
		for _, tool := range *e.Tools {
			if !allowed[tool] {
				return errClaudeConfig
			}
		}
	}
	if inits != 1 {
		return errClaudeConfig
	}
	return nil
}

func executeClaude(ctx context.Context, p Policy, t Task, spec ExecutionProfile, env []string) (Terminal, error) {
	var result Terminal
	worker := spec.legacy(p)
	t.Profile = spec.Mode
	if spec.Mode == "goal-development" {
		scope, e := json.Marshal(spec.WritePaths)
		if e != nil {
			return Terminal{}, e
		}
		t.Prompt = "Local candidate path scope: " + string(scope) + "\n\n" + t.Prompt
	}
	args, err := claudeArgs(worker, t)
	if err != nil {
		return result, err
	}
	data, code, err := runCommandExit(ctx, workerTimeout(ctx, p, t), 16<<20, p.Workspace, claudeEnv(env, p.ClaudeConfigDir), nil, p.Claude, args...)
	if errors.Is(err, errCommandStart) {
		return result, claudeStartFailed
	}
	if err != nil {
		return result, err
	}
	if code != 0 {
		return result, claudeCLIExit
	}
	if err := verifyClaudeInit(data, claudeToolList(args)); err != nil {
		return result, err
	}
	result, err = parseTerminal(data)
	var denied *permissionDenialError
	if spec.VerifyProfile != "" && errors.As(err, &denied) && result.completed() &&
		deniedBeforeExecution(data, p.Workspace, claudeToolList(args), spec.WritePaths, result.Denied) {
		result.denial = &denied.evidence
		// The agent may quote the denied input in its report.
		result.Result = tr(p.CollaborationLanguage, "Agent report withheld: the session contained denied requests.", "拒否された要求があるため、エージェントの報告本文は保存も公開もしない。")
		return result, nil
	}
	return result, err
}
