package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	verifyPassed = "PASSED"
	verifyFailed = "FAILED"
	// The command ended normally but changed files of its own checkout, so its
	// exit code does not describe the candidate.
	verifyInputChanged = "INPUT_CHANGED"
	// The command was not run: a declared definition file or its source
	// directory is missing or is not an ordinary file.
	verifyNoDefinition = "DEFINITION_UNAVAILABLE"
)

// Evidence of one fixed command run by the Dispatcher on the exact candidate
// commit. It carries no command, path or output.
type candidateVerification struct {
	Profile       string             `json:"profile"`
	State         string             `json:"state"`
	ExitCode      *int               `json:"exit_code,omitempty"`
	ArgvSHA       string             `json:"argv_sha256"`
	DefinitionSHA string             `json:"definition_sha256,omitempty"`
	Diagnostic    *commandDiagnostic `json:"diagnostic,omitempty"`
}

func (v candidateVerification) valid() bool {
	if !profileNameRE.MatchString(v.Profile) || !artifactSHA256RE.MatchString(v.ArgvSHA) {
		return false
	}
	if v.State == verifyNoDefinition {
		return v.ExitCode == nil && v.DefinitionSHA == "" && v.Diagnostic == nil
	}
	if v.ExitCode == nil || *v.ExitCode < 0 || *v.ExitCode > 255 || !artifactSHA256RE.MatchString(v.DefinitionSHA) ||
		(v.Diagnostic != nil && !v.Diagnostic.valid(*v.ExitCode)) {
		return false
	}
	switch v.State {
	case verifyPassed:
		return *v.ExitCode == 0
	case verifyFailed:
		return *v.ExitCode != 0
	}
	return v.State == verifyInputChanged
}

// Adoption needs a passed verification. A denial is publishable only together
// with the verification of its candidate, or when there is nothing to adopt.
func validVerificationResult(m resultMetadata) bool {
	v, d := m.Verification, m.PermissionDenial
	if v == nil && m.Outcome == "DEVELOPMENT_VERIFICATION_FAILED" {
		return false
	}
	if v != nil {
		if !v.valid() || m.Agent != "claude" || m.Candidate == nil || m.Candidate.SHA == "" {
			return false
		}
		if v.State == verifyPassed {
			if m.Outcome != "DEVELOPMENT_READY" {
				return false
			}
		} else if m.Outcome != "DEVELOPMENT_VERIFICATION_FAILED" || m.Advance != nil {
			return false
		}
	}
	return d == nil || (d.valid() && !d.Partial && m.Agent == "claude" &&
		(v != nil || m.Outcome == "DEVELOPMENT_NO_CHANGE"))
}

func pathsOverlap(a, b string) bool {
	a, b = strings.TrimSuffix(a, "/")+"/", strings.TrimSuffix(b, "/")+"/"
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// Editing and verification are separate authorities: the agent gets no shell,
// and the files that define the verification are outside its candidate scope.
func validateVerification(p Policy, s ExecutionProfile) error {
	if s.VerifyProfile == "" && len(s.VerifyPaths) == 0 {
		return nil
	}
	if s.Mode != "goal-development" || s.engine() != "claude" || len(s.ValidationCommands) != 0 {
		return errors.New("candidate verification requires a Claude development profile without validation commands")
	}
	check, ok := p.Profiles[s.VerifyProfile]
	if !ok || check.Mode != "command" || len(check.CommandVariants) != 0 || artifactOutputLimit(check) != 0 ||
		len(check.StdinFromProfiles) != 0 || len(check.FileFromProfiles) != 0 {
		return errors.New("candidate verification requires a fixed command profile without variants or artifacts")
	}
	if validateWritePaths(s.VerifyPaths) != nil {
		return errors.New("candidate verification requires the repository paths that define it")
	}
	for _, definition := range s.VerifyPaths {
		for _, scope := range s.WritePaths {
			if pathsOverlap(definition, scope) {
				return fmt.Errorf("verification definition %q is inside or above write path %q; the agent could replace it", definition, scope)
			}
		}
	}
	return nil
}

func verificationCommand(p Policy, s ExecutionProfile) (ExecutionProfile, []string, error) {
	check, err := resolveProfile(p, s.VerifyProfile)
	if err != nil {
		return check, nil, err
	}
	argv, err := selectedCommandArgv(check, "")
	return check, argv, err
}

// Content digest of the executable and every argument that is an absolute path
// to a regular file. Such files are outside the candidate, so they are compared
// before the agent starts, before the command runs and after it.
func commandFileDigest(argv []string) (string, error) {
	total := sha256.New()
	for i, arg := range argv {
		if !filepath.IsAbs(arg) {
			continue
		}
		info, err := os.Stat(arg)
		if err != nil || !info.Mode().IsRegular() {
			if i == 0 {
				return "", errors.New("verification executable unavailable")
			}
			fmt.Fprintf(total, "%d:-\n", i)
			continue
		}
		f, err := os.Open(arg)
		if err != nil {
			return "", errors.New("verification command file unreadable")
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", errors.New("verification command file unreadable")
		}
		fmt.Fprintf(total, "%d:%x\n", i, h.Sum(nil))
	}
	return hex.EncodeToString(total.Sum(nil)), nil
}

// The committed mode, blob and path of every definition file. False when a
// path is absent or reaches a symlink or submodule, which could lead to
// content outside the definition.
func verificationDefinition(ctx context.Context, workspace, sha string, paths []string) (string, bool, error) {
	var all []byte
	for _, path := range paths {
		data, err := sessionGit(ctx, workspace, "ls-tree", "-r", "-z", "--full-tree", "--", sha, strings.TrimSuffix(path, "/"))
		if err != nil {
			return "", false, err
		}
		entries, err := nulPaths(data)
		if err != nil {
			return "", false, err
		}
		if len(entries) == 0 {
			return "", false, nil
		}
		for _, entry := range entries {
			if mode, _, _ := strings.Cut(entry, " "); mode != "100644" && mode != "100755" {
				return "", false, nil
			}
		}
		all = append(all, data...)
	}
	return digest(all), true, nil
}

// Run the locally approved command on the candidate commit itself, in its own
// checkout. A normal exit is a known result. An error means that the effects
// are not known to be limited to that checkout, and the task stays uncertain.
func verifyCandidate(ctx context.Context, p Policy, t Task, s ExecutionProfile, c Candidate, files string) (candidateVerification, error) {
	out := candidateVerification{Profile: s.VerifyProfile, State: verifyNoDefinition}
	check, argv, err := verificationCommand(p, s)
	if err != nil {
		return out, err
	}
	encoded, err := json.Marshal(argv)
	if err != nil {
		return out, err
	}
	out.ArgvSHA = digest(encoded)
	if now, err := commandFileDigest(argv); err != nil || now != files {
		return out, errors.New("verification command file changed during the task")
	}
	definition, ok, err := verificationDefinition(ctx, p.Workspace, t.BaseSHA, s.VerifyPaths)
	if err != nil || !ok {
		return out, err
	}
	// Capture already refuses changes outside the write scope. Compare the
	// committed definition as well, so adoption never rests on that alone.
	if now, ok, err := verificationDefinition(ctx, p.Workspace, c.SHA, s.VerifyPaths); err != nil || !ok || now != definition {
		return out, errors.New("candidate changed the verification definition")
	}
	head, taskState, err := workspaceState(ctx, p)
	if err != nil || head != t.BaseSHA {
		return out, errors.New("task worktree changed before verification")
	}
	q := p
	q.Workspace = filepath.Join(filepath.Dir(p.Workspace), "verify-"+t.ID)
	if _, err := os.Lstat(q.Workspace); !errors.Is(err, os.ErrNotExist) {
		return out, errors.New("verification checkout already exists or unavailable")
	}
	if _, err := sessionGit(ctx, p.Workspace, "worktree", "add", "--detach", "--", q.Workspace, c.SHA); err != nil {
		return out, errors.New("verification checkout failed")
	}
	head, clean, err := workspaceState(ctx, q)
	if err != nil || head != c.SHA {
		return out, errors.New("verification checkout identity mismatch")
	}
	status, err := sessionGit(ctx, q.Workspace, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil || len(status) != 0 {
		return out, errors.New("verification checkout is not clean")
	}
	env, err := profileEnv(q.Workspace, check.SourcePath)
	if err != nil {
		return out, nil
	}
	timeout := workerTimeout(ctx, p, t)
	if check.MaxSeconds > 0 {
		timeout = min(timeout, time.Duration(check.MaxSeconds)*time.Second)
	}
	// The agent's launch was authorized, this process is another one. Nothing
	// else notices an Owner STOP set since then before the command starts. The
	// state directory is the parent of the task worktree (see buildCandidate).
	if ctx.Err() != nil || !allowed(filepath.Dir(p.Workspace), p) || !time.Now().Before(taskDeadline(p, t)) {
		return out, errStopped
	}
	data, code, err := runCommandExit(ctx, timeout, 16<<20, q.Workspace, fixedCommandEnv(env), nil, argv[0], argv[1:]...)
	if err != nil {
		return out, err
	}
	head, after, err := workspaceState(ctx, q)
	if err != nil || head != c.SHA {
		return out, errors.New("verification moved its checkout")
	}
	if head, state, err := workspaceState(ctx, p); err != nil || head != t.BaseSHA || state != taskState {
		return out, errors.New("verification changed the task worktree")
	}
	if err := verifyAdvanceCandidate(ctx, p, t, c); err != nil {
		return out, err
	}
	if now, err := commandFileDigest(argv); err != nil || now != files {
		return out, errors.New("verification command file changed during verification")
	}
	out.DefinitionSHA, out.ExitCode = definition, &code
	if check.DiagnosticStdout {
		out.Diagnostic = collectCommandDiagnostic(data, code)
	}
	switch {
	case after != clean:
		out.State = verifyInputChanged
	case code == 0:
		out.State = verifyPassed
	default:
		out.State = verifyFailed
	}
	return out, nil
}

func (v candidateVerification) markdown(language string) string {
	exit := "—"
	if v.ExitCode != nil {
		exit = fmt.Sprint(*v.ExitCode)
	}
	out := fmt.Sprintf(tr(language, "| Dispatcher verification | `%s` (profile `%s`, exit code %s) |\n", "| Dispatcherによる検証 | `%s`（プロファイル `%s`、終了コード %s） |\n"), v.State, v.Profile, exit)
	if v.Diagnostic != nil {
		out += v.Diagnostic.markdown(language)
	}
	return out
}

// Bind the development profile of a project setup to its fixed check.
func bindVerification(p Policy, definitions []string) error {
	if len(definitions) == 0 {
		return nil
	}
	develop, ok := p.Profiles["develop"]
	if _, check := p.Profiles["check"]; !ok || !check {
		return errors.New("--verify-path requires --write-path and a fixed check given with --command-arg")
	}
	develop.VerifyProfile, develop.VerifyPaths = "check", definitions
	p.Profiles["develop"] = develop
	return validateVerification(p, develop)
}

func verificationReview(p Policy) (string, error) {
	var b strings.Builder
	for _, name := range profileNames(p) {
		s, ok := p.Profiles[name]
		if !ok || s.Mode != "goal-development" || s.engine() != "claude" {
			continue
		}
		if s.VerifyProfile == "" {
			fmt.Fprintf(&b, "Verify    %q candidates are NOT verified by the Dispatcher before a push.\n", name)
			continue
		}
		definitions, err := json.Marshal(s.VerifyPaths)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "Verify    the Dispatcher runs %q on every %q candidate, in a separate checkout.\n", s.VerifyProfile, name)
		b.WriteString("          Only a zero exit can be pushed. The agent gets no shell.\n")
		fmt.Fprintf(&b, "          Definition the agent cannot change: %s\n", definitions)
	}
	return b.String(), nil
}
