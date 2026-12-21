package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Explicit opt-in local executable and dedicated private Codex home. This
// does not configure or elevate the user's ordinary Codex installation.
// The operator must audit effective project/user/managed configuration.
func validateCodexProfile(p Policy, s ExecutionProfile) error {
	if err := validateCodexProfileShape(p, s); err != nil {
		return err
	}
	return validateCodexProfileEnvironment(s)
}

func validateCodexProfileShape(p Policy, s ExecutionProfile) error {
	if !validAgentSelection(s.Model, s.Effort) {
		return errors.New("invalid agent model or effort")
	}
	if s.Agent != "codex" || s.Mode != "goal-development" || validateWritePaths(s.WritePaths) != nil ||
		!validProfileMax(p, s.MaxSeconds) ||
		len(s.ValidationCommands) != 0 || len(s.Argv) != 0 || s.SourcePath != "" ||
		!filepath.IsAbs(s.CodexExecutable) || filepath.Clean(s.CodexExecutable) != s.CodexExecutable {
		return errors.New("invalid Codex development bounds")
	}
	if !filepath.IsAbs(s.CodexHome) || filepath.Clean(s.CodexHome) != s.CodexHome {
		return errors.New("canonical private Codex home required")
	}
	rel, err := filepath.Rel(p.Workspace, s.CodexHome)
	if err != nil || (rel != ".." && !startsOutside(rel)) {
		return errors.New("Codex home must be outside workspace")
	}
	return nil
}

func validateCodexProfileEnvironment(s ExecutionProfile) error {
	info, err := os.Stat(s.CodexExecutable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("invalid trusted Codex executable")
	}
	if err := canonicalDir(s.CodexHome); err != nil {
		return errors.New("canonical private Codex home required")
	}
	return nil
}

func codexArgs(s ExecutionProfile) []string {
	args := []string{"exec", "--json", "--sandbox", "workspace-write", "--ephemeral",
		"-c", `approval_policy="never"`, "-c", "sandbox_workspace_write.network_access=false"}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "-c", `model_reasoning_effort="`+s.Effort+`"`)
	}
	return append(args, "-")
}

func codexEnv(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(v, "CODEX_HOME=") {
			continue
		}
		out = append(out, v)
	}
	return append(out, "CODEX_HOME="+home)
}

func executeCodex(ctx context.Context, p Policy, t Task, s ExecutionProfile, env []string) (Terminal, error) {
	if err := validateCodexProfile(p, s); err != nil || !validTaskTimeout(p, s, t.Timeout) {
		return Terminal{}, errors.New("task outside local Codex profile")
	}
	// Never interpolate a remote prompt into flags or a shell command.
	scope, err := json.Marshal(s.WritePaths)
	if err != nil {
		return Terminal{}, err
	}
	prompt := "Implement the task in this isolated worktree. Local candidate path scope: " + string(scope) +
		". Edit only that scope; leave changes unstaged for Dispatcher capture. Do not stage, commit, push, change refs, use external services, request elevated permissions, or modify other workspaces. Report actual changes, checks and blockers; never claim unperformed work.\n\nTask:\n" + t.Prompt
	if p.CollaborationLanguage != "" {
		prompt = reportLanguage(p.CollaborationLanguage) + "\n\n" + prompt
	}
	data, err := runCommand(ctx, workerTimeout(ctx, p, t), 16<<20,
		p.Workspace, codexEnv(env, s.CodexHome), []byte(prompt), s.CodexExecutable, codexArgs(s)...)
	if err != nil {
		return Terminal{}, err
	}
	return parseCodexTerminal(data)
}

// Strict bounded single-turn completion evidence. Unknown events or
// observed external tools fail closed; candidate capture independently checks
// actual file changes and scope. Transcript inspection
// is not a preventative sandbox or proof no external side effect occurred.
var errCodexNoWorkspaceOperation = errors.New("Codex produced no successful workspace operation")

func parseCodexTerminal(data []byte) (Terminal, error) {
	var terminal Terminal
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	thread, turn, completed := false, false, false
	pending := map[string]string{}
	seen := map[string]bool{}
	answer := ""
	workspaceOperation := false
	for i, line := range lines {
		var e struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Item     struct {
				ID      string `json:"id"`
				Type    string `json:"type"`
				Text    string `json:"text"`
				Status  string `json:"status"`
				Exit    *int   `json:"exit_code"`
				Changes []struct {
					Path string `json:"path"`
					Kind string `json:"kind"`
				} `json:"changes"`
			} `json:"item"`
			Usage json.RawMessage `json:"usage"`
		}
		if err := decodeJSON(line, &e); err != nil || completed {
			return terminal, errors.New("invalid Codex event stream")
		}
		switch e.Type {
		case "thread.started":
			if i != 0 || e.ThreadID == "" {
				return terminal, errors.New("invalid Codex thread")
			}
			thread = true
		case "turn.started":
			if !thread || turn {
				return terminal, errors.New("invalid Codex turn")
			}
			turn = true
		case "turn.failed", "error":
			return terminal, errors.New("Codex reported failure")
		case "turn.completed":
			var usage struct {
				Input  *int64 `json:"input_tokens"`
				Output *int64 `json:"output_tokens"`
			}
			if !turn || i != len(lines)-1 || len(pending) != 0 ||
				json.Unmarshal(e.Usage, &usage) != nil || usage.Input == nil || usage.Output == nil ||
				*usage.Input < 0 || *usage.Output < 0 ||
				len(answer) > 16384 || strings.TrimSpace(answer) == "" {
				return terminal, errors.New("incomplete Codex turn")
			}
			completed = true
		case "item.started", "item.updated", "item.completed":
			if !turn || e.Item.ID == "" || seen[e.Item.ID] {
				return terminal, errors.New("invalid Codex item")
			}
			switch e.Item.Type {
			case "agent_message", "reasoning", "todo_list", "command_execution", "file_change":
			default:
				return terminal, errors.New("unsupported or external Codex item")
			}
			if old, ok := pending[e.Item.ID]; ok && old != e.Item.Type {
				return terminal, errors.New("Codex item identity changed")
			}
			if e.Type == "item.started" {
				if _, ok := pending[e.Item.ID]; ok {
					return terminal, errors.New("duplicate Codex item start")
				}
				pending[e.Item.ID] = e.Item.Type
			} else if e.Type == "item.updated" {
				if _, ok := pending[e.Item.ID]; !ok {
					return terminal, errors.New("Codex update without start")
				}
			} else {
				if e.Item.Type == "command_execution" {
					if e.Item.Status == "declined" {
						// Parsing stops here, so later denials are not counted.
						return terminal, &permissionDenialError{PermissionDenial{
							Total: 1, Tools: map[string]int{denialShell: 1}, Partial: true}}
					}
					if _, ok := pending[e.Item.ID]; !ok || e.Item.Exit == nil ||
						(e.Item.Status != "completed" && e.Item.Status != "failed") {
						return terminal, errors.New("incomplete Codex command evidence")
					}
					if *e.Item.Exit == 0 && e.Item.Status == "completed" {
						workspaceOperation = true
					}
				}
				if e.Item.Type == "file_change" {
					if e.Item.Status != "completed" || len(e.Item.Changes) == 0 {
						return terminal, errors.New("incomplete Codex file change evidence")
					}
					for _, change := range e.Item.Changes {
						if change.Path == "" || (change.Kind != "add" && change.Kind != "update" && change.Kind != "delete") {
							return terminal, errors.New("invalid Codex file change evidence")
						}
					}
					workspaceOperation = true
				}
				delete(pending, e.Item.ID)
				seen[e.Item.ID] = true
				if e.Item.Type == "agent_message" {
					answer = e.Item.Text
				}
			}
		default:
			return terminal, errors.New("unknown Codex event")
		}
	}
	if !completed {
		return terminal, errors.New("missing Codex terminal turn")
	}
	if !workspaceOperation {
		return terminal, errCodexNoWorkspaceOperation
	}
	return Terminal{Turns: 1, Result: answer}, nil
}
