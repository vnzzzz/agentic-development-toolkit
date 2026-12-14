package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

type boundedBuffer struct {
	mu     sync.Mutex
	b      bytes.Buffer
	max    int
	cancel context.CancelFunc
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) > b.max-b.b.Len() {
		b.cancel()
		return 0, errors.New("output limit")
	}
	return b.b.Write(p)
}

func runCommand(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, args ...string) ([]byte, error) {
	return runCommandWithNotice(parent, timeout, limit, dir, env, input, path, nil, args...)
}

func runCommandWithNotice(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, onNotice func(), args ...string) ([]byte, error) {
	data, code, err := runCommandExitWithNotice(parent, timeout, limit, dir, env, input, path, onNotice, args...)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New("command failed, timed out or stopped")
	}
	return data, nil
}

// Observe only a fixed wrapper diagnostic, without retaining raw stderr.
const revocationNotice = "AGENT_GITHUB_TOKEN_REVOCATION_UNCONFIRMED"

type revocationNoticeWriter struct {
	out      io.Writer
	onNotice func()
	tail     string
	seen     bool
}

func (w *revocationNoticeWriter) Write(p []byte) (int, error) {
	if !w.seen {
		marker := "\n" + revocationNotice + "\n"
		data := w.tail + string(p)
		if strings.Contains(data, marker) {
			w.seen = true
			_, _ = fmt.Fprintln(w.out, revocationNotice)
			if w.onNotice != nil {
				w.onNotice()
			}
		}
		if len(data) >= len(marker) {
			data = data[len(data)-len(marker)+1:]
		}
		w.tail = data
	}
	return len(p), nil
}

// A normal nonzero exit is evidence, not an ambiguous timeout or signal.
func runCommandExit(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, args ...string) ([]byte, int, error) {
	return runCommandExitWithNotice(parent, timeout, limit, dir, env, input, path, nil, args...)
}

func runCommandExitWithNotice(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, onNotice func(), args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	out := &boundedBuffer{max: limit, cancel: cancel}
	// Own the pipe and observe EOF independently of Cmd.Wait. In particular,
	// a nonzero process exit must not mask an incomplete stdout copy.
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, -1, errors.New("stdout pipe unavailable")
	}
	defer reader.Close()
	defer writer.Close()
	cmd.Stdout = writer
	// Never capture or print raw stderr containing potentially sensitive CLI data.
	// The trusted transport wrappers may emit one fixed advisory diagnostic.
	if path == ghPath || path == appGit {
		cmd.Stderr = &revocationNoticeWriter{out: os.Stderr, onNotice: onNotice, tail: "\n"}
	}
	if err := cmd.Start(); err != nil {
		return nil, -1, errors.New("command start failed")
	}
	_ = writer.Close()
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, reader)
		if err != nil {
			cancel()
		}
		copied <- err
	}()
	err = cmd.Wait()
	abortCopy := func() {
		_ = reader.Close()
		<-copied
	}
	if e := syscall.Kill(-cmd.Process.Pid, 0); !errors.Is(e, syscall.ESRCH) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		abortCopy()
		return nil, -1, errors.New("residual or unknown process group")
	}
	// Detached descendants can keep the pipe open even after the group has
	// gone. Do not claim complete output or wait indefinitely for them.
	timer := time.NewTimer(cmd.WaitDelay)
	defer timer.Stop()
	select {
	case copyErr := <-copied:
		if copyErr != nil {
			return nil, -1, errors.New("stdout collection incomplete")
		}
	case <-timer.C:
		abortCopy()
		return nil, -1, errors.New("stdout collection incomplete")
	case <-ctx.Done():
		abortCopy()
		return nil, -1, errors.New("command timed out or stopped")
	}
	if ctx.Err() != nil {
		return nil, -1, errors.New("command timed out or stopped")
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 {
			return nil, -1, errors.New("command execution uncertain")
		}
		return out.b.Bytes(), exit.ExitCode(), nil
	}
	return out.b.Bytes(), 0, nil
}

func agentEnv() []string {
	var env []string
	for _, key := range []string{"HOME", "PATH", "CLAUDE_CONFIG_DIR", "LANG", "LC_ALL", "USER", "LOGNAME", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_AUTOUPDATER"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func gitRead(ctx context.Context, p Policy, args ...string) ([]byte, error) {
	if sessionMode(p) {
		return sessionGit(ctx, p.Workspace, args...)
	}
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	return runCommand(ctx, 20*time.Second, 16<<20, p.Workspace, agentEnv(), nil, path, append([]string{"--no-optional-locks", "-C", p.Workspace}, args...)...)
}

func workspaceState(ctx context.Context, p Policy) (string, string, error) {
	root, err := gitRead(ctx, p, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(string(root)) != p.Workspace {
		return "", "", errors.New("wrong workspace")
	}
	origin, err := gitRead(ctx, p, "remote", "get-url", "origin")
	if err != nil {
		return "", "", err
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(origin)), ".git")
	if url != "https://github.com/"+p.Repo && url != "git@github.com:"+p.Repo && url != "ssh://git@github.com/"+p.Repo {
		return "", "", errors.New("origin mismatch")
	}
	head, err := gitRead(ctx, p, "rev-parse", "HEAD")
	h := strings.TrimSpace(string(head))
	if err != nil || !shaRE.MatchString(h) {
		return "", "", errors.New("invalid HEAD")
	}
	var hashes []string
	for _, args := range [][]string{
		{"status", "--porcelain=v1", "-z", "--untracked-files=all"},
		{"diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"},
		{"diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"},
	} {
		data, err := gitRead(ctx, p, args...)
		if err != nil {
			return "", "", err
		}
		hashes = append(hashes, digest(data))
	}
	return h, strings.Join(hashes, ":"), nil
}

var errPermissionDenied = errors.New("CLI reported permission denial")

type Terminal struct {
	Type        string     `json:"type"`
	Subtype     string     `json:"subtype"`
	Error       *bool      `json:"is_error"`
	Turns       int        `json:"num_turns"`
	Result      string     `json:"result"`
	Denied      []any      `json:"permission_denials"`
	CommandExit *int       `json:"-"`
	Candidate   *Candidate `json:"-"`
}

func execute(ctx context.Context, p Policy, t Task) (Terminal, error) {
	before, signature, err := workspaceState(ctx, p)
	if err != nil || before != t.BaseSHA {
		return Terminal{}, errors.New("workspace changed before launch")
	}
	spec, err := resolveProfile(p, t.Profile)
	if err != nil || t.Timeout < 1 || t.Timeout > spec.seconds() {
		return Terminal{}, errors.New("task outside local profile")
	}
	env, err := profileEnv(p.Workspace, spec.SourcePath)
	if err != nil {
		return Terminal{}, err
	}
	var result Terminal
	if spec.Mode == "command" {
		result, err = executeCommand(ctx, p, t, spec, env)
	} else if spec.Agent == "codex" {
		result, err = executeCodex(ctx, p, t, spec, env)
	} else {
		worker := spec.legacy(p)
		t.Profile = spec.Mode
		var args []string
		if spec.Mode == "goal-development" {
			scope, e := json.Marshal(spec.WritePaths)
			if e != nil {
				return Terminal{}, e
			}
			t.Prompt = "Local candidate path scope: " + string(scope) + "\n\n" + t.Prompt
		}
		args, err = claudeArgs(worker, t)
		if err == nil {
			var data []byte
			data, err = runCommand(ctx, time.Duration(t.Timeout)*time.Second, 16<<20, p.Workspace, claudeEnv(env, p.ClaudeConfigDir), nil, p.Claude, args...)
			if err == nil {
				err = verifyClaudeInit(data, claudeToolList(args))
			}
			if err == nil {
				result, err = parseTerminal(data)
			}
		}
	}
	if err != nil {
		return Terminal{}, err
	}
	after, signatureAfter, err := workspaceState(ctx, p)
	if err != nil || before != after {
		return Terminal{}, errors.New("workspace drift")
	}
	if spec.Mode == "goal-development" {
		candidate, err := buildCandidate(ctx, p, t, spec.WritePaths)
		if err != nil {
			return Terminal{}, err
		}
		result.Candidate = &candidate
	} else if signature != signatureAfter {
		return Terminal{}, errors.New("workspace drift")
	}
	return result, nil
}

func parseTerminal(data []byte) (Terminal, error) {
	var terminal Terminal
	count := 0
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	for i, line := range lines {
		var e Terminal
		if err := decodeJSON(line, &e); err != nil || e.Type == "" {
			return terminal, errors.New("invalid event stream")
		}
		if e.Type == "result" {
			count++
			if i != len(lines)-1 {
				return terminal, errors.New("nonterminal result")
			}
			terminal = e
		}
	}
	if count == 1 && len(terminal.Denied) > 0 {
		return terminal, errPermissionDenied
	}
	if count != 1 || terminal.Subtype != "success" || terminal.Error == nil || *terminal.Error ||
		terminal.Turns < 1 ||
		len(terminal.Result) > 16384 || strings.TrimSpace(terminal.Result) == "" {
		return terminal, fmt.Errorf("invalid CLI result")
	}
	return terminal, nil
}

func policyProfile(p Policy) string {
	if p.Profile == "" {
		return "goal-readonly"
	}
	return p.Profile
}

func profileSeconds(p Policy) int64 {
	if p.MaxSeconds != 0 {
		return p.MaxSeconds
	}
	return 120
}

func validateProfile(p Policy) error {
	if !validAgentSelection(p.Model, p.Effort) {
		return errors.New("invalid agent model or effort")
	}
	switch policyProfile(p) {
	case "goal-readonly":
		if len(p.ValidationCommands) != 0 {
			return errors.New("read-only profile cannot authorize validation commands")
		}
		if p.MaxSeconds < 0 || p.MaxSeconds > 14400 {
			return errors.New("invalid read-only bounds")
		}
	case "goal-validation", "goal-development":
		if p.MaxSeconds < 1 || p.MaxSeconds > 14400 ||
			(policyProfile(p) == "goal-validation" && len(p.ValidationCommands) < 1) || len(p.ValidationCommands) > 32 {
			return errors.New("invalid validation bounds")
		}
		// Literal locally authored rules, not an independent shell sandbox.
		for _, cmd := range p.ValidationCommands {
			if len(cmd) > 256 || strings.TrimSpace(cmd) != cmd || cmd == "" ||
				strings.ContainsAny(cmd, "*?[](){}|;&<>$\\\r\n\x00") || strings.ContainsRune(cmd, 96) {
				return errors.New("invalid literal validation command")
			}
		}
	default:
		return errors.New("unknown profile")
	}
	return nil
}

func claudeArgs(p Policy, t Task) ([]string, error) {
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	if t.Profile != policyProfile(p) || t.Timeout < 1 || t.Timeout > profileSeconds(p) {
		return nil, errors.New("task outside local profile")
	}
	tools := "Read"
	allowed := []string{"Read"}
	prompt := "/goal " + t.Prompt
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
		if decodeJSON(line, &e) != nil {
			return errClaudeConfig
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
