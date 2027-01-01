package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// A catalog is local immutable authorization, not an instruction supplied by
// a task. The wire profile field selects one exact name; no remote arguments.
type ExecutionProfile struct {
	DiagnosticStdout       bool                `json:"diagnostic_stdout,omitempty"`
	FileArtifactMaxBytes   int64               `json:"file_artifact_max_bytes,omitempty"`
	FileFromProfiles       []string            `json:"file_from_profiles,omitempty"`
	StdoutArtifactMaxBytes int64               `json:"stdout_artifact_max_bytes,omitempty"`
	StdinFromProfiles      []string            `json:"stdin_from_profiles,omitempty"`
	Mode                   string              `json:"mode"`
	Agent                  string              `json:"agent,omitempty"`
	Model                  string              `json:"model,omitempty"`
	Effort                 string              `json:"effort,omitempty"`
	MaxSeconds             int64               `json:"max_seconds,omitempty"`
	ValidationCommands     []string            `json:"validation_commands,omitempty"`
	Argv                   []string            `json:"argv,omitempty"`
	CommandVariants        map[string][]string `json:"command_variants,omitempty"`
	SourcePath             string              `json:"source_path,omitempty"`
	CodexExecutable        string              `json:"codex_executable,omitempty"`
	CodexHome              string              `json:"codex_home,omitempty"`
	WritePaths             []string            `json:"write_paths,omitempty"`
	// The command profile the Dispatcher runs on each candidate, and the
	// repository paths defining it, which no write path may reach.
	VerifyProfile string   `json:"verify_profile,omitempty"`
	VerifyPaths   []string `json:"verify_paths,omitempty"`
}

var profileNameRE = regexp.MustCompile("^[a-z][a-z0-9-]{0,63}$")

func (s ExecutionProfile) legacy(p Policy) Policy {
	p.Profiles = nil
	p.Profile = s.Mode
	p.Model, p.Effort = s.Model, s.Effort
	p.MaxSeconds = s.MaxSeconds
	p.ValidationCommands = s.ValidationCommands
	return p
}

func (s ExecutionProfile) engine() string {
	if s.Mode == "command" {
		return "command"
	}
	if s.Agent == "codex" {
		return "codex"
	}
	return "claude"
}

func (s ExecutionProfile) seconds() int64 {
	if s.Mode == "command" || s.Agent == "codex" {
		return s.MaxSeconds
	}
	return profileSeconds(s.legacy(Policy{}))
}

func resolveProfile(p Policy, name string) (ExecutionProfile, error) {
	if len(p.Profiles) == 0 {
		if name != policyProfile(p) {
			return ExecutionProfile{}, errors.New("unknown profile")
		}
		return ExecutionProfile{Mode: policyProfile(p), MaxSeconds: p.MaxSeconds,
			ValidationCommands: p.ValidationCommands, Model: p.Model, Effort: p.Effort}, nil
	}
	s, ok := p.Profiles[name]
	if !ok {
		return ExecutionProfile{}, errors.New("unknown profile")
	}
	return s, nil
}

func displayedProfile(p Policy) string {
	if len(p.Profiles) != 0 {
		return "catalog"
	}
	return policyProfile(p)
}

func profileNames(p Policy) []string {
	if len(p.Profiles) == 0 {
		return []string{policyProfile(p)}
	}
	names := make([]string, 0, len(p.Profiles))
	for name := range p.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// commandOnly is used after validateCatalog has accepted the complete policy.
// It does not grant any additional execution or publication capability.
func commandOnly(p Policy) bool {
	if len(p.Profiles) == 0 {
		return false
	}
	for _, s := range p.Profiles {
		if s.Mode != "command" {
			return false
		}
	}
	return true
}

func validateCatalog(p Policy) error {
	if err := validateCatalogShape(p); err != nil {
		return err
	}
	return validateCatalogEnvironment(p)
}

func validateCatalogShape(p Policy) error {
	if p.Profiles == nil {
		if policyProfile(p) == "goal-development" {
			return errors.New("development requires a bounded named catalog")
		}
		return validateProfile(p)
	}
	if len(p.Profiles) == 0 {
		return errors.New("empty execution catalog")
	}
	if !sessionMode(p) || len(p.Profiles) > 32 || p.Profile != "" ||
		p.MaxSeconds != 0 || len(p.ValidationCommands) != 0 || p.Model != "" || p.Effort != "" {
		return errors.New("catalog requires bounded worktree session and no legacy profile")
	}
	if err := validateArtifactCatalog(p); err != nil {
		return err
	}
	if err := validateDiagnosticCatalog(p); err != nil {
		return err
	}
	variantCount := 0
	for name, s := range p.Profiles {
		if !profileNameRE.MatchString(name) {
			return errors.New("invalid local profile name")
		}
		if s.SourcePath != "" && (filepath.IsAbs(s.SourcePath) || filepath.Clean(s.SourcePath) != s.SourcePath ||
			s.SourcePath == ".." || startsOutside(s.SourcePath) || len(s.SourcePath) > 256 ||
			strings.ContainsAny(s.SourcePath, "\x00\r\n:")) {
			return errors.New("invalid worktree source path")
		}
		if s.Mode == "goal-development" {
			if err := validateWritePaths(s.WritePaths); err != nil {
				return err
			}
		} else if len(s.WritePaths) != 0 {
			return errors.New("write paths require development mode")
		}
		if s.Agent != "" && s.Agent != "claude" && s.Agent != "codex" {
			return errors.New("unknown local agent")
		}
		if err := validateVerification(p, s); err != nil {
			return err
		}
		if err := validateCommandVariants(s); err != nil {
			return err
		}
		if err := validateFileArtifactArgv(s); err != nil {
			return err
		}
		variantCount += len(s.CommandVariants)
		if variantCount > maxCatalogVariants {
			return errors.New("command variant catalog exceeds limit")
		}
		if s.Agent == "codex" {
			if err := validateCodexProfileShape(p, s); err != nil {
				return err
			}
			continue
		}
		if s.CodexExecutable != "" || s.CodexHome != "" {
			return errors.New("Codex fields require Codex development agent")
		}
		if s.Mode != "command" {
			if len(s.Argv) != 0 {
				return errors.New("argv only allowed for direct command profile")
			}
			if err := validateProfile(s.legacy(p)); err != nil {
				return err
			}
			// An omitted mode must not silently become read-only.
			if s.Mode == "" {
				return errors.New("catalog mode required")
			}
			continue
		}
		if s.Model != "" || s.Effort != "" || s.Agent != "" {
			return errors.New("agent, model and effort require an agent profile")
		}
		if !validProfileMax(p, s.MaxSeconds) ||
			len(s.ValidationCommands) != 0 || len(s.Argv) < 1 || len(s.Argv) > 32 ||
			!filepath.IsAbs(s.Argv[0]) || filepath.Clean(s.Argv[0]) != s.Argv[0] {
			return errors.New("invalid direct command bounds")
		}
		for _, arg := range s.Argv {
			if len(arg) > 1024 || strings.ContainsRune(arg, 0) {
				return errors.New("invalid direct command argument")
			}
		}
	}
	return nil
}

func validateCatalogEnvironment(p Policy) error {
	for _, s := range p.Profiles {
		if s.Agent == "codex" {
			if err := validateCodexProfileEnvironment(s); err != nil {
				return err
			}
		} else if s.Mode == "command" {
			info, err := os.Stat(s.Argv[0])
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
				return errors.New("invalid trusted command executable")
			}
		}
	}
	return nil
}

// Only an explicitly approved, canonical path under the actual task checkout
// may become PYTHONPATH. No ambient PYTHONPATH or arbitrary environment map.
func profileEnv(workspace, source string) ([]string, error) {
	env := agentEnv()
	if source == "" {
		return env, nil
	}
	path := filepath.Join(workspace, source)
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path || (path != workspace && !strings.HasPrefix(path, workspace+string(os.PathSeparator))) {
		return nil, errors.New("invalid task source directory")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return nil, errors.New("task source directory missing")
	}
	return append(env, "PYTHONPATH="+path), nil
}

// A fixed command does not need either agent's configuration. Keep the
// existing trusted-command boundary; this is not an OS sandbox.
func fixedCommandEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, v := range env {
		if !strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") && !strings.HasPrefix(v, "CODEX_HOME=") {
			out = append(out, v)
		}
	}
	return out
}

func executeCommand(ctx context.Context, p Policy, t Task, s ExecutionProfile, env []string) (Terminal, error) {
	argv, err := selectedCommandArgv(s, t.CommandVariant)
	if err != nil || t.Prompt != commandPrompt(t) || !validArtifactSelection(s, t) ||
		(t.ArtifactTaskID != "" && (!t.artifactReady || digest([]byte(t.artifactStdin)) != t.ArtifactSHA)) {
		return Terminal{}, errors.New("direct command requires fixed run request")
	}
	argv, stdin, err := fileArtifactCommandInput(t, s, argv)
	if err != nil {
		return Terminal{}, err
	}
	data, code, err := runCommandExit(ctx, workerTimeout(ctx, p, t), 16<<20,
		p.Workspace, fixedCommandEnv(env), stdin, argv[0], argv[1:]...)
	if err != nil {
		return Terminal{}, err
	}
	encodedArgv, err := json.Marshal(argv)
	if err != nil {
		return Terminal{}, err
	}
	tail := data
	if len(tail) > 1024 {
		tail = tail[len(tail)-1024:]
	}
	evidence := map[string]any{
		"exit_code": code, "argv_sha256": digest(encodedArgv),
		"stdout_bytes": len(data), "stdout_sha256": digest(data),
		"stdout_tail": strings.ToValidUTF8(string(tail), "\uFFFD"),
	}
	result := Terminal{CommandExit: &code}
	if s.DiagnosticStdout {
		result.commandDiagnostic = collectCommandDiagnostic(data, code)
		evidence["command_diagnostic"] = result.commandDiagnostic
		// Keep only the bounded safe projection and full stdout digest
		// for this opt-in mode. Never retain arbitrary diagnostic text.
		evidence["stdout_tail"] = ""
	}
	if s.FileArtifactMaxBytes > 0 && code == 0 {
		a, err := captureFileArtifact(t.artifactIODir, s.FileArtifactMaxBytes)
		if err != nil {
			return result, err
		}
		result.artifactFile = &a
		evidence["file_artifact"] = a
	}
	report, err := json.Marshal(evidence)
	if err != nil {
		return result, err
	}
	result.Result = string(report)
	if s.StdoutArtifactMaxBytes > 0 && code == 0 {
		if int64(len(data)) > s.StdoutArtifactMaxBytes {
			return Terminal{}, errors.New("stdout artifact exceeds authorized size")
		}
		result.artifactStdout = &data
	}
	return result, nil
}

func completedOutcome(outcome string) bool {
	return outcome == "GOAL_CLI_OK" || outcome == "COMMAND_EXITED" ||
		outcome == "DEVELOPMENT_READY" || outcome == "DEVELOPMENT_NO_CHANGE" ||
		outcome == "DEVELOPMENT_VERIFICATION_FAILED"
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
		if !validProfileMax(p, p.MaxSeconds) ||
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
