package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Synthetic values that must never reach a journal, public status, JSON
// status or the normal terminal view.
var denialSecrets = []string{"private-command", "ghp_privatetoken", "/private-path", "private-diff-content", "private-file-name", "private-prompt"}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(data))
	}
	return strings.TrimSpace(string(data))
}

func denialEvent(entries ...string) string {
	return `{"type":"result","permission_denials":[` + strings.Join(entries, ",") + `]}`
}

func deniedEntry(tool string) string {
	return `{"tool_name":"` + tool + `","tool_use_id":"x","tool_input":{"command":"private-command --token ghp_privatetoken","file_path":"/private-path/secret.txt"}}`
}

type deniedTask struct {
	root, work, head string
	g                retainedGrant
	launches         int
	launch           func(context.Context, Policy, Task) (Terminal, error)
	err              error
}

// A real execute() against a local executable fixture, in a managed grant's
// task worktree. The fixture is not a model: it emits a synthetic terminal
// event after running the given shell commands inside the worktree.
func deniedFixture(t *testing.T, actions string, entries ...string) *deniedTask {
	t.Helper()
	dir, p, _, _ := fixture(t)
	for name, content := range map[string]string{"README.md": "old\n", ".gitignore": "*.log\n", "keep.txt": "keep\n", "gone.txt": "gone\n"} {
		if err := os.WriteFile(filepath.Join(p.Workspace, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, p.Workspace, "add", "README.md", ".gitignore", "keep.txt", "gone.txt")
	runGit(t, p.Workspace, "commit", "-qm", "base")
	d := &deniedTask{head: runGit(t, p.Workspace, "rev-parse", "HEAD")}
	p.ApprovedHeads = []string{d.head}
	p.MaxTasks = 2
	p.StateStorage = "persistent"
	d.root = dir + "-supervisor"
	if _, err := initSupervisor(d.root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(d.root)
	if err != nil {
		t.Fatal(err)
	}
	d.g = grants[0]
	d.work = filepath.Join(d.g.Dir, "worktree-"+taskID)
	worker := filepath.Join(filepath.Dir(dir), "claude-fixture")
	script := "#!/bin/sh\nset -eu\n" + actions + "\nprintf '%s\\n' '" + claudeInit("Read") + "'\nprintf '%s\\n' '" + denialEvent(entries...) + "'\n"
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	d.launch = func(ctx context.Context, w Policy, task Task) (Terminal, error) {
		d.launches++
		w.Claude = worker
		task.Prompt = "private-prompt"
		return execute(ctx, w, task)
	}
	api := &fakeRemote{p: d.g.Policy, list: []Comment{grantComment(d.g.Policy, d.head, taskID, 101)}}
	worked, err := runCycleWithHistory(context.Background(), d.g.Dir, d.g.Policy, d.g.Journal, api, d.launch, nil, nil)
	if worked || err == nil || d.launches != 1 || api.posts != 0 {
		t.Fatal("expected one denied launch and no publication", err)
	}
	d.err = err
	return d
}

func (d *deniedTask) summary(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := summaryCLI(append([]string{"--state", d.root, "--plain"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func (d *deniedTask) diagnosis(t *testing.T) (*permissionDiagnosis, recoveryAdvice) {
	t.Helper()
	report, err := supervisorStatusSnapshot(d.root)
	if err != nil {
		t.Fatal(err)
	}
	advice := report["recovery_advice"].([]recoveryAdvice)
	if len(advice) != 1 || advice[0].PermissionDenial == nil {
		t.Fatal("no permission diagnosis", advice)
	}
	return advice[0].PermissionDenial, advice[0]
}

func counts(c workspaceChanges) [5]int {
	var out [5]int
	for i, n := range []*int{c.Commits, c.Staged, c.Unstaged, c.Untracked, c.Ignored} {
		if n == nil {
			out[i] = -1
		} else {
			out[i] = *n
		}
	}
	return out
}

func requireNoSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, secret := range denialSecrets {
		if strings.Contains(text, secret) {
			t.Fatalf("%s exposes %q:\n%s", what, secret, text)
		}
	}
}

func TestPermissionDenialClassificationIsFixed(t *testing.T) {
	entries := []string{deniedEntry("Bash"), deniedEntry("Bash"), deniedEntry("Edit"), deniedEntry("Write"), deniedEntry("Read"),
		deniedEntry("WebFetch"), deniedEntry("mcp__private-server__tool"), deniedEntry("SomeFutureTool"),
		`{"tool_input":{"command":"private-command"}}`, `"private-command"`, `42`}
	data := []byte(claudeInit("Read") + "\n" + denialEvent(entries...))
	_, err := parseTerminal(data)
	var denied *permissionDenialError
	if !errors.Is(err, errPermissionDenied) || !errors.As(err, &denied) {
		t.Fatal("denial did not carry evidence", err)
	}
	e := denied.evidence
	want := map[string]int{denialShell: 2, denialEdit: 2, denialRead: 1, denialWeb: 1, denialMCP: 1, denialUnknown: 4}
	if e.Total != 11 || len(e.Tools) != len(want) || e.Partial {
		t.Fatal("wrong evidence", e)
	}
	for class, n := range want {
		if e.Tools[class] != n {
			t.Fatal("wrong count", class, e)
		}
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	requireNoSecrets(t, "evidence", string(raw))
	for _, name := range []string{"SomeFutureTool", "private-server", "Bash", "Edit"} {
		if strings.Contains(string(raw), name) {
			t.Fatal("tool name persisted", name)
		}
	}
	// Exit code 0 is not required for classification; the parser sees only the
	// stream. A stream with no denial list is unchanged.
	if _, err := parseTerminal([]byte(claudeInit("Read") + "\n" + denialEvent())); errors.Is(err, errPermissionDenied) {
		t.Fatal("empty denial list treated as a denial")
	}
	codex := strings.Replace(codexGood, `"status":"completed"`, `"status":"declined"`, 1)
	if _, err := parseCodexTerminal([]byte(codex)); !errors.As(err, &denied) || !denied.evidence.Partial ||
		denied.evidence.Total != 1 || denied.evidence.Tools[denialShell] != 1 || !errors.Is(err, errPermissionDenied) {
		t.Fatal("Codex denial lost its lower-bound evidence", err)
	}
}

func TestPermissionDenialBeforeEdit(t *testing.T) {
	d := deniedFixture(t, ":", deniedEntry("Bash"))
	r := d.g.Journal.Records[taskID]
	if r.State != "UNCERTAIN" || r.Outcome != "PERMISSION_DENIED" || r.Failure == nil || r.Failure.Reason != "PERMISSION_DENIED" ||
		r.PermissionDenial == nil || r.PermissionDenial.Total != 1 || r.PermissionDenial.Tools[denialShell] != 1 || r.PermissionDenial.BaseSHA != d.head {
		t.Fatal("denial evidence not durable", r)
	}
	diag, advice := d.diagnosis(t)
	if diag.Workspace.State != workspaceNoChanges || counts(diag.Workspace) != [5]int{0, 0, 0, 0, 0} || !diag.Denied.Recorded {
		t.Fatal("clean worktree not reported as unchanged", diag)
	}
	// The diagnosis itself resolves nothing: the only command is the reviewed
	// recover, which asks the Owner. No revoke, abandon or recover-supervisor
	// command is ever offered on its own.
	if advice.Reason != "REVIEW_PERMISSION_DENIAL" || !advice.OwnerDecision ||
		!reflect.DeepEqual(advice.Commands, [][]string{{"agent-dispatcher", "recover", "--state", d.root}}) {
		t.Fatal("denial advice grants authority or lacks Owner decision", advice)
	}
	text := d.summary(t)
	for _, want := range []string{"Unresolved task history", "Admission blocked", "Owner decision required", "A tool request was denied",
		"Denied requests: 1 — shell 1", "no changes found — commits 0 · staged 0 · unstaged 0 · untracked 0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Preserve") {
		t.Fatal("preservation offered with nothing to preserve", text)
	}
	// 17 lines plus the two that offer the reviewed recover (a sentence and the
	// command). Nothing else was added to the normal view.
	if lines := strings.Count(text, "\n"); lines > 19 {
		t.Fatal("normal view is not concise", lines, text)
	}
	if !strings.Contains(text, "$ agent-dispatcher recover --state "+d.root) || !strings.Contains(text, "[y/N]; Enter cancels") {
		t.Fatal("recoverable denial does not point to the reviewed recover", text)
	}
	// The supervisor halts on an unresolved task with this fixed cause. The
	// halt cause and the denial diagnosis complement each other in one view.
	i, _, err := snapshotInventory(d.root)
	if err != nil {
		t.Fatal(err)
	}
	halted := daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: time.Now().UTC(), EndedAt: time.Now().UTC(),
		HaltCause: &haltCause{Stage: "TASK", Reason: "UNRESOLVED"}}
	if err := saveLifecycle(d.root, halted); err != nil {
		t.Fatal(err)
	}
	text = d.summary(t)
	for _, want := range []string{"Halted at: task (unresolved record) — UNRESOLVED", "Review the retained task history before recovery.", "Denied requests: 1 — shell 1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
}

func TestPermissionDenialAfterEdit(t *testing.T) {
	d := deniedFixture(t, "printf 'private-diff-content\\n' > README.md\nprintf 'private-diff-content\\n' > private-file-name.txt\nprintf 'x\\n' > debug.log",
		deniedEntry("Bash"), deniedEntry("Bash"), deniedEntry("Edit"))
	diag, _ := d.diagnosis(t)
	if diag.Denied.Total != 3 || diag.Denied.Tools[denialShell] != 2 || diag.Denied.Tools[denialEdit] != 1 || diag.Denied.Partial {
		t.Fatal("wrong denied tools", diag.Denied)
	}
	if diag.Workspace.State != workspaceChangesRetained || counts(diag.Workspace) != [5]int{0, 0, 1, 1, 1} {
		t.Fatal("edit before denial not retained", diag.Workspace)
	}
	// Each category is distinguished, and edits alone are never proof of
	// anything the worker validated or intended.
	runGit(t, d.work, "add", "README.md")
	runGit(t, d.work, "commit", "-qm", "worker commit")
	if err := os.WriteFile(filepath.Join(d.work, "README.md"), []byte("again\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, d.work, "add", "README.md")
	if err := os.WriteFile(filepath.Join(d.work, "README.md"), []byte("again and again\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diag, _ = d.diagnosis(t)
	if counts(diag.Workspace) != [5]int{1, 1, 1, 1, 1} {
		t.Fatal("categories not distinguished", counts(diag.Workspace))
	}
	text := d.summary(t)
	for _, want := range []string{"Denied requests: 3 — edit 1 · shell 2", "unverified changes retained — commits 1 · staged 1 · unstaged 1 · untracked 1", "rerun summary with --details"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "git ") || strings.Contains(text, d.work) {
		t.Fatal("normal view carries commands or a worktree path", text)
	}
}

func TestPermissionDenialMultipleAndUnknownClasses(t *testing.T) {
	d := deniedFixture(t, ":", deniedEntry("Bash"), deniedEntry("Write"), deniedEntry("SomeFutureTool"), `{}`)
	diag, _ := d.diagnosis(t)
	want := map[string]int{denialShell: 1, denialEdit: 1, denialUnknown: 2}
	if diag.Denied.Total != 4 || len(diag.Denied.Tools) != len(want) {
		t.Fatal(diag.Denied)
	}
	for class, n := range want {
		if diag.Denied.Tools[class] != n {
			t.Fatal("wrong class count", class, diag.Denied)
		}
	}
	if text := d.summary(t); !strings.Contains(text, "Denied requests: 4 — edit 1 · shell 1 · unknown 2") {
		t.Fatal("unknown not shown as unknown", text)
	}
}

func TestPermissionDenialWorkspaceMissingAndUnverifiable(t *testing.T) {
	d := deniedFixture(t, "printf 'x\\n' > new.txt", deniedEntry("Edit"))
	for _, tc := range []struct {
		name, state string
		damage      func()
		want        string
	}{
		{"missing", workspaceMissing, func() { os.RemoveAll(d.work) }, "Task worktree: missing. Retained changes cannot be inspected or preserved from here."},
		{"not a checkout", workspaceUnverifiable, func() {
			os.RemoveAll(d.work)
			if err := os.Mkdir(d.work, 0700); err != nil {
				t.Fatal(err)
			}
		}, "could not be fully inspected — commits ? · staged ? · unstaged ? · untracked ?"},
		{"symlink", workspaceUnverifiable, func() {
			os.RemoveAll(d.work)
			if err := os.Symlink(d.root, d.work); err != nil {
				t.Fatal(err)
			}
		}, "Do not treat it as unchanged."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.damage()
			diag, _ := d.diagnosis(t)
			if diag.Workspace.State != tc.state {
				t.Fatal("wrong state", diag.Workspace)
			}
			if tc.state == workspaceMissing && counts(diag.Workspace) != [5]int{-1, -1, -1, -1, -1} {
				t.Fatal("missing workspace reported counts", diag.Workspace)
			}
			text := d.summary(t, "--details")
			if !strings.Contains(text, tc.want) || strings.Contains(text, "no changes found") || strings.Contains(text, "preserved in") {
				t.Fatalf("missing %q:\n%s", tc.want, text)
			}
		})
	}
}

// A journal written before denial evidence existed stays readable. It shows
// what is unknown as unknown and never invents a start commit.
func TestPermissionDenialLegacyJournal(t *testing.T) {
	d := deniedFixture(t, "printf 'x\\n' > new.txt", deniedEntry("Bash"))
	j := d.g.Journal
	r := j.Records[taskID]
	r.PermissionDenial = nil
	j.Records[taskID] = r
	if err := writeJournal(d.g.Dir, j); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.g.Dir, "journal.json"))
	if err != nil || strings.Contains(string(raw), "permission_denial") {
		t.Fatal("fixture is not a legacy journal", err)
	}
	if _, _, err := loadHistory(d.g.Dir); err != nil {
		t.Fatal("legacy journal rejected", err)
	}
	diag, _ := d.diagnosis(t)
	if diag.Denied.Recorded || diag.Workspace.State != workspaceChangesRetained || counts(diag.Workspace) != [5]int{-1, 0, 0, 1, 0} {
		t.Fatal("legacy record misreported", diag)
	}
	text := d.summary(t, "--details")
	for _, want := range []string{"tool classes not recorded (older record)", "commits ? · staged 0 · unstaged 0 · untracked 1", "Start commit  not recorded"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	// Nothing is bundled or compared with an unknown commit.
	if strings.Contains(text, "bundle create") || strings.Contains(text, "index.patch") || !strings.Contains(text, "untracked.tar") ||
		!strings.Contains(text, "The start commit is unavailable") {
		t.Fatal("legacy procedure assumes a start commit", text)
	}
}

func TestPermissionDenialEvidenceValidation(t *testing.T) {
	good := PermissionDenial{Total: 2, Tools: map[string]int{denialShell: 1, denialUnknown: 1}, BaseSHA: strings.Repeat("a", 40)}
	denied := Record{State: "UNCERTAIN", Outcome: "PERMISSION_DENIED"}
	with := func(r Record, d PermissionDenial) Record { r.PermissionDenial = &d; return r }
	if !validPermissionDenial(denied) || !validPermissionDenial(with(denied, good)) {
		t.Fatal("valid evidence rejected")
	}
	bad := map[string]Record{
		"wrong outcome":  with(Record{State: "UNCERTAIN", Outcome: "GOAL_CLI_OK"}, good),
		"no result":      with(Record{State: "PUBLISHED", Outcome: "DEVELOPMENT_READY", Body: "result"}, good),
		"in flight":      with(Record{State: "RESERVED"}, good),
		"published":      with(Record{State: "PUBLISHED", Outcome: "PERMISSION_DENIED"}, good),
		"zero":           with(denied, PermissionDenial{}),
		"sum mismatch":   with(denied, PermissionDenial{Total: 3, Tools: map[string]int{denialShell: 1, denialUnknown: 1}}),
		"unknown class":  with(denied, PermissionDenial{Total: 1, Tools: map[string]int{"Bash": 1}}),
		"zero count":     with(denied, PermissionDenial{Total: 1, Tools: map[string]int{denialShell: 1, denialEdit: 0}}),
		"bad commit":     with(denied, PermissionDenial{Total: 1, Tools: map[string]int{denialShell: 1}, BaseSHA: "main"}),
		"negative class": with(denied, PermissionDenial{Total: 1, Tools: map[string]int{denialShell: 2, denialEdit: -1}}),
	}
	for name, r := range bad {
		if validPermissionDenial(r) {
			t.Fatal("invalid evidence accepted:", name)
		}
	}
}

// The diagnosis is local and read-only. It leaves the unresolved record, the
// admission block, every ref and every file exactly as they were, and exposes
// no raw input, command, path, diff or credential.
func TestPermissionDenialDiagnosisIsReadOnlyAndPrivate(t *testing.T) {
	d := deniedFixture(t, "printf 'private-diff-content\\n' > README.md\nprintf 'private-diff-content\\n' > private-file-name.txt\nprintf 'x\\n' > debug.log",
		deniedEntry("Bash"), deniedEntry("Edit"))
	anchor := d.g.Policy.Workspace
	before := fileSnapshot(t, anchor, d.work, d.g.Dir)
	refs := runGit(t, anchor, "for-each-ref", "--format=%(refname) %(objectname)") + runGit(t, d.work, "rev-parse", "HEAD")
	sha, err := grantJournalDigest(d.g)
	if err != nil {
		t.Fatal(err)
	}
	var human, details, plainJSON, detailsJSON bytes.Buffer
	for _, run := range []struct {
		out  *bytes.Buffer
		args []string
	}{{&human, nil}, {&details, []string{"--details"}}, {&plainJSON, []string{"--json"}}, {&detailsJSON, []string{"--json", "--details"}}} {
		if err := summaryCLI(append([]string{"--state", d.root, "--plain"}, run.args...), run.out); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(plainJSON.Bytes(), detailsJSON.Bytes()) {
		t.Fatal("--details changed the JSON output")
	}
	if after := fileSnapshot(t, anchor, d.work, d.g.Dir); !equalSnapshots(before, after) {
		t.Fatal("diagnosis changed the worktree, repository or state")
	}
	if got := runGit(t, anchor, "for-each-ref", "--format=%(refname) %(objectname)") + runGit(t, d.work, "rev-parse", "HEAD"); got != refs {
		t.Fatal("diagnosis changed history")
	}
	_, grants, err := snapshotInventory(d.root)
	if err != nil || len(grants) != 1 {
		t.Fatal(err)
	}
	if after, err := grantJournalDigest(grants[0]); err != nil || after != sha || grants[0].Abandoned {
		t.Fatal("journal changed or the grant was retired", err)
	}
	// Normal, details and JSON views and the durable journal stay free of raw data.
	journal, err := os.ReadFile(filepath.Join(d.g.Dir, "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"summary": human.String(), "details": details.String(), "json": plainJSON.String(), "journal": string(journal), "error": d.err.Error()} {
		requireNoSecrets(t, what, text)
	}
	for what, text := range map[string]string{"summary": human.String(), "json": plainJSON.String(), "journal": string(journal)} {
		if strings.Contains(text, "worktree-") || strings.Contains(text, d.root) {
			t.Fatal(what, "exposes a path")
		}
	}
	// The approved catalog is existing status; the start commit is shown only on request.
	if strings.Contains(human.String(), d.head) || !strings.Contains(details.String(), "Start commit  "+d.head) {
		t.Fatal("start commit not limited to --details")
	}
	if !strings.Contains(plainJSON.String(), `"tools":{"EDIT":1,"SHELL":1}`) {
		t.Fatal("JSON lost the fixed classification", plainJSON.String())
	}
	// Still unresolved: admission stays blocked and the worker is not rerun.
	api := &fakeRemote{p: d.g.Policy, list: []Comment{grantComment(d.g.Policy, d.head, "6b90c027-ea3c-4b82-96d7-121220260011", 102)}}
	if worked, err := runCycleWithHistory(context.Background(), d.g.Dir, d.g.Policy, grants[0].Journal, api, d.launch, nil, nil); worked || err == nil || d.launches != 1 || api.posts != 0 {
		t.Fatal("unresolved denial did not block admission", err)
	}
	if !strings.Contains(human.String(), "Admission blocked until the task history is resolved.") {
		t.Fatal("admission block not shown", human.String())
	}
}

func fileSnapshot(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			files[path] = info.Mode().String() + info.ModTime().String()
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				files[path] += digest(data)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

type preserved struct {
	dir, stdout string
	code        int
}

// Runs the script in a plain shell with neither -e nor pipefail, exactly as a
// pasted sequence would run, so only the chain itself can stop on a failure.
func runShell(t *testing.T, script string, env ...string) preserved {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	cmd.Env = append(cmd.Env, env...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	out := preserved{stdout: stdout.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		out.code = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	out.dir = strings.TrimSpace(strings.TrimPrefix(out.stdout, "preserved in "))
	return out
}

func runPreservation(t *testing.T, plan preservationPlan, env ...string) preserved {
	t.Helper()
	return runShell(t, strings.Join(plan.steps, "\n"), env...)
}

// Rebuilds the preserved state the way the documentation says: in a clean
// checkout of the start commit, index layer first, then worktree layer.
func restorePreserved(t *testing.T, d *deniedTask, dir, onto string) string {
	t.Helper()
	rebuilt := filepath.Join(t.TempDir(), "rebuilt")
	runGit(t, d.g.Policy.Workspace, "worktree", "add", "--detach", rebuilt, onto)
	for _, layer := range []struct {
		file string
		args []string
	}{{"index.patch", []string{"apply", "--index"}}, {"worktree.patch", []string{"apply"}}} {
		path := filepath.Join(dir, layer.file)
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			runGit(t, rebuilt, append(layer.args, path)...)
		}
	}
	if tarball := filepath.Join(dir, "untracked.tar"); fileExists(tarball) {
		if out, err := exec.Command("tar", "-xf", tarball, "-C", rebuilt).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	return rebuilt
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The index (mode, blob and path of every entry) and the content of every
// path outside the ignored set must match, layer by layer.
func requireSameLayers(t *testing.T, original, rebuilt string) {
	t.Helper()
	if a, b := runGit(t, original, "--no-optional-locks", "ls-files", "-s"), runGit(t, rebuilt, "ls-files", "-s"); a != b {
		t.Fatalf("index layer differs\noriginal:\n%s\nrestored:\n%s", a, b)
	}
	names := runGit(t, original, "--no-optional-locks", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	for _, name := range strings.Split(names, "\x00") {
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		want, werr := os.ReadFile(filepath.Join(original, name))
		got, gerr := os.ReadFile(filepath.Join(rebuilt, name))
		if (werr == nil) != (gerr == nil) || string(want) != string(got) {
			t.Fatal("worktree layer differs at", name, werr, gerr)
		}
	}
}

// Every layer holds something: a commit of the task's own, a staged new file,
// a file staged and then edited back in the worktree (MM), an unstaged edit
// and deletion, untracked files, an ignored file and a nested repository.
func layeredFixture(t *testing.T) *deniedTask {
	t.Helper()
	d := deniedFixture(t, "printf 'private-diff-content\\n' > README.md\nprintf 'created\\n' > added.txt\nprintf 'x\\n' > debug.log", deniedEntry("Edit"))
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(d.work, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, d.work, "add", "added.txt")
	runGit(t, d.work, "commit", "-qm", "worker commit")
	write("staged.txt", "staged\n")
	write("keep.txt", "changed\n")
	runGit(t, d.work, "add", "staged.txt", "keep.txt")
	write("keep.txt", "keep\n")
	if err := os.Remove(filepath.Join(d.work, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write("loose.txt", "loose\n")
	if err := os.Mkdir(filepath.Join(d.work, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	runGit(t, filepath.Join(d.work, "nested"), "init", "-q")
	write("nested/inner.txt", "inner\n")
	return d
}

// The procedure is existing Git and tar commands. Run exactly as printed, they
// preserve every unverified layer and leave the original worktree, its index
// and all refs untouched.
func TestPermissionDenialPreservationProcedure(t *testing.T) {
	d := layeredFixture(t)
	diag, _ := d.diagnosis(t)
	if counts(diag.Workspace) != [5]int{1, 2, 3, 2, 1} || *diag.Workspace.Behind != 0 {
		t.Fatal("unexpected layers", counts(diag.Workspace))
	}
	plan := diag.preservation()
	if len(plan.steps) != 7 || !strings.HasPrefix(plan.steps[0], "D=$(mktemp -d ") || plan.steps[6] != `echo "preserved in $D"` {
		t.Fatal("unexpected procedure", plan.steps)
	}
	for i, step := range plan.steps[:len(plan.steps)-1] {
		if !strings.HasSuffix(step, " &&") {
			t.Fatal("step", i, "is not chained to the next")
		}
	}
	text := d.summary(t, "--details")
	for _, want := range append([]string{"it stops at the first failure", "Not kept      ignored files, .git and nested repositories.", "Start commit  " + d.head}, plan.steps[1:]...) {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "$ "+plan.steps[0]) || strings.Contains(text, "tracked.patch") {
		t.Fatal("printed procedure differs from the tested one", text)
	}
	anchor := d.g.Policy.Workspace
	before := fileSnapshot(t, anchor, d.work)
	got := runPreservation(t, plan)
	if got.code != 0 || got.stdout != "preserved in "+got.dir+"\n" {
		t.Fatal("procedure failed", got)
	}
	if after := fileSnapshot(t, anchor, d.work); !equalSnapshots(before, after) {
		t.Fatal("preservation changed the original worktree, index or repository")
	}
	if info, err := os.Stat(got.dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("preservation directory is not private", err)
	}
	rebuilt := restorePreserved(t, d, got.dir, d.head)
	requireSameLayers(t, d.work, rebuilt)
	for _, name := range []string{"debug.log", "nested/inner.txt", "nested/.git"} {
		if fileExists(filepath.Join(rebuilt, name)) {
			t.Fatal("excluded path was preserved", name)
		}
	}
	bundle := filepath.Join(got.dir, "commits.bundle")
	if out := runGit(t, rebuilt, "bundle", "list-heads", bundle); !strings.Contains(out, "HEAD") {
		t.Fatal("commits were not preserved", out)
	}
	runGit(t, rebuilt, "bundle", "verify", bundle)
}

// A file staged with one content and edited back in the worktree is MM, yet
// the start commit and the worktree agree. A single diff against the start
// commit is empty and loses the staged edit, so the layers are kept apart.
func TestPermissionDenialPreservesIndexAndWorktreeSeparately(t *testing.T) {
	d := deniedFixture(t, "printf 'edited\\n' > README.md", deniedEntry("Edit"))
	runGit(t, d.work, "add", "README.md")
	if err := os.WriteFile(filepath.Join(d.work, "README.md"), []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, d.work, "status", "--porcelain"); got != "MM README.md" {
		t.Fatal("fixture is not MM", got)
	}
	if runGit(t, d.work, "diff", "--binary", d.head) != "" {
		t.Fatal("fixture does not reproduce the cancelled-out diff")
	}
	diag, _ := d.diagnosis(t)
	plan := diag.preservation()
	got := runPreservation(t, plan)
	if got.code != 0 {
		t.Fatal("procedure failed", got)
	}
	for _, name := range []string{"index.patch", "worktree.patch"} {
		if info, err := os.Stat(filepath.Join(got.dir, name)); err != nil || info.Size() == 0 {
			t.Fatal("layer not preserved:", name, err)
		}
	}
	if fileExists(filepath.Join(got.dir, "untracked.tar")) || fileExists(filepath.Join(got.dir, "commits.bundle")) {
		t.Fatal("artifact written for an empty layer")
	}
	rebuilt := restorePreserved(t, d, got.dir, d.head)
	requireSameLayers(t, d.work, rebuilt)
	if runGit(t, rebuilt, "status", "--porcelain") != "MM README.md" || runGit(t, rebuilt, "show", ":README.md") != "edited" {
		t.Fatal("restored layers differ from the retained MM state")
	}
	if data, err := os.ReadFile(filepath.Join(rebuilt, "README.md")); err != nil || string(data) != "old\n" {
		t.Fatal("restored worktree layer differs", err)
	}
}

// Each command is its own failure point. A failure anywhere stops the chain,
// exits nonzero, prints no success line and runs nothing after it, whereas a
// bare `git ls-files | tar` would leave an empty archive and exit 0.
func TestPermissionDenialPreservationStopsAtFirstFailure(t *testing.T) {
	d := layeredFixture(t)
	diag, _ := d.diagnosis(t)
	plan := diag.preservation()
	shim := t.TempDir()
	logPath := filepath.Join(shim, "log")
	for name, failure := range map[string]string{
		"git": "if [ -n \"$FAIL_GIT\" ]; then case \" $* \" in $FAIL_GIT) echo injected >&2; exit 3;; esac; fi\n",
		"tar": "[ -z \"$FAIL_TAR\" ] || { echo injected >&2; exit 2; }\n",
	} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\necho \"" + name + " $*\" >> \"$SHIM_LOG\"\n" + failure + "exec " + real + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(shim, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	order := []string{" diff --cached ", " diff --binary ", " ls-files ", "tar -cf ", " bundle "}
	anchor := d.g.Policy.Workspace
	before := fileSnapshot(t, anchor, d.work)
	for _, tc := range []struct {
		name   string
		env    string
		failed int // last index into order that may run, -1 when none may
	}{
		{"mktemp", "TMPDIR=" + filepath.Join(shim, "missing"), -1},
		{"index diff", "FAIL_GIT=* diff --cached *", 0},
		{"worktree diff", "FAIL_GIT=* diff --binary *", 1},
		{"ls-files", "FAIL_GIT=* ls-files *", 2},
		{"tar", "FAIL_TAR=1", 3},
		{"bundle", "FAIL_GIT=* bundle *", 4},
		{"none", "UNUSED=1", len(order) - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			os.Remove(logPath)
			got := runPreservation(t, plan, tc.env, "PATH="+shim+":"+os.Getenv("PATH"), "SHIM_LOG="+logPath)
			log, _ := os.ReadFile(logPath)
			for i, marker := range order {
				if ran := strings.Contains(string(log), marker); ran != (i <= tc.failed) {
					t.Fatalf("%q ran=%v with last allowed step %d\n%s", marker, ran, tc.failed, log)
				}
			}
			if tc.name == "none" {
				if got.code != 0 || !strings.HasPrefix(got.stdout, "preserved in ") {
					t.Fatal("control run failed", got)
				}
				return
			}
			if got.code == 0 || strings.Contains(got.stdout, "preserved in") {
				t.Fatal("failure reported as success", got)
			}
		})
	}
	t.Run("a bare pipeline masks the failure", func(t *testing.T) {
		work := shellQuote(d.work)
		pipeline := "git --no-optional-locks -C " + work + " ls-files -z --others --exclude-standard | tar -cf \"$TMPDIR/out.tar\" -C " + work + " --null --no-recursion -T -"
		if got := runShell(t, pipeline, "FAIL_GIT=* ls-files *", "PATH="+shim+":"+os.Getenv("PATH"), "SHIM_LOG="+logPath); got.code != 0 {
			t.Fatal("control pipeline did not reproduce the masked failure", got)
		}
	})
	if after := fileSnapshot(t, anchor, d.work); !equalSnapshots(before, after) {
		t.Fatal("a failed run changed the original worktree, index or repository")
	}
}

// A bundle holds the commits of HEAD that the start commit lacks. HEAD may
// descend from the start commit, sit behind it or diverge from it, and the
// plan, the display and the bundle must agree in each case. No empty bundle is
// ever offered.
func TestPermissionDenialHeadRelationToStartCommit(t *testing.T) {
	commitOwn := func(t *testing.T, d *deniedTask) {
		if err := os.WriteFile(filepath.Join(d.work, "own.txt"), []byte("own\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, d.work, "add", "own.txt")
		runGit(t, d.work, "commit", "-qm", "own")
	}
	for _, tc := range []struct {
		name          string
		setup         func(*testing.T, *deniedTask)
		ahead, behind int
		limit         string
	}{
		{"descendant", commitOwn, 1, 0, ""},
		{"behind the start", func(t *testing.T, d *deniedTask) { runGit(t, d.work, "reset", "-q", "--hard", "HEAD~1") }, 0, 1,
			"HEAD lacks 1 start commit and has no commit of its own: there is nothing to bundle."},
		{"diverged", func(t *testing.T, d *deniedTask) {
			runGit(t, d.work, "reset", "-q", "--hard", "HEAD~1")
			commitOwn(t, d)
		}, 1, 1, "HEAD lacks 1 start commit: the bundle holds only the 1 commit of HEAD itself."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := deniedFixture(t, "printf 'scratch\\n' > scratch.txt", deniedEntry("Bash"))
			tc.setup(t, d)
			diag, _ := d.diagnosis(t)
			c := diag.Workspace
			if c.State != workspaceChangesRetained || c.Commits == nil || c.Behind == nil || *c.Commits != tc.ahead || *c.Behind != tc.behind {
				t.Fatal("wrong relation", c)
			}
			plan := diag.preservation()
			if hasBundle := strings.Contains(strings.Join(plan.steps, "\n"), "bundle create"); hasBundle != (tc.ahead > 0) {
				t.Fatal("bundle offered or withheld wrongly", plan.steps)
			}
			text := d.summary(t, "--details")
			head := runGit(t, d.work, "rev-parse", "HEAD")
			for _, want := range []string{"HEAD          " + head, "Restore       in a clean checkout of the start commit"} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q:\n%s", want, text)
				}
			}
			if tc.behind > 0 && !strings.Contains(text, "HEAD lacks 1 start commit") {
				t.Fatal("HEAD behind the start commit not shown", text)
			}
			if tc.limit != "" && !strings.Contains(text, tc.limit) {
				t.Fatalf("missing %q:\n%s", tc.limit, text)
			}
			got := runPreservation(t, plan)
			if got.code != 0 {
				t.Fatal("procedure failed", got)
			}
			if bundle := filepath.Join(got.dir, "commits.bundle"); fileExists(bundle) != (tc.ahead > 0) {
				t.Fatal("bundle presence differs from the plan")
			} else if tc.ahead > 0 {
				runGit(t, d.g.Policy.Workspace, "bundle", "verify", bundle)
			}
			requireSameLayers(t, d.work, restorePreserved(t, d, got.dir, d.head))
		})
	}
}

// Without a usable start commit only the layers relative to HEAD exist.
// Commits made by the task cannot be told apart, and that is said, not guessed.
func TestPermissionDenialPreservationWithoutUsableStartCommit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record func(*Record)
		want   string
	}{
		{"not recorded", func(r *Record) { r.PermissionDenial = nil }, "Start commit  not recorded (older record)"},
		{"unreadable", func(r *Record) { r.PermissionDenial.BaseSHA = strings.Repeat("a", 40) }, "(could not be compared with HEAD)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := deniedFixture(t, "printf 'edited\\n' > README.md\nprintf 'scratch\\n' > scratch.txt", deniedEntry("Edit"))
			runGit(t, d.work, "add", "README.md")
			if err := os.WriteFile(filepath.Join(d.work, "README.md"), []byte("old\n"), 0600); err != nil {
				t.Fatal(err)
			}
			r := d.g.Journal.Records[taskID]
			tc.record(&r)
			d.g.Journal.Records[taskID] = r
			if err := writeJournal(d.g.Dir, d.g.Journal); err != nil {
				t.Fatal(err)
			}
			diag, _ := d.diagnosis(t)
			if diag.Workspace.Commits != nil || diag.Workspace.Behind != nil || diag.Workspace.State != workspaceChangesRetained {
				t.Fatal("commit relation invented", diag.Workspace)
			}
			plan := diag.preservation()
			joined := strings.Join(plan.steps, "\n")
			if strings.Contains(joined, "bundle create") || !strings.Contains(joined, ` HEAD > "$D/index.patch"`) {
				t.Fatal("procedure assumes a start commit", plan.steps)
			}
			text := d.summary(t, "--details")
			for _, want := range []string{tc.want, "The start commit is unavailable: commits made by the task cannot be told apart or bundled.", "in a clean checkout of the HEAD"} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q:\n%s", want, text)
				}
			}
			got := runPreservation(t, plan)
			if got.code != 0 {
				t.Fatal("procedure failed", got)
			}
			requireSameLayers(t, d.work, restorePreserved(t, d, got.dir, runGit(t, d.work, "rev-parse", "HEAD")))
		})
	}
}

func TestPermissionDenialCountsPorcelain(t *testing.T) {
	data := "M  staged\x00 M unstaged\x00MM both\x00R  new\x00old\x00?? loose\x00?? other\x00!! ignored.log\x00UU conflict\x00DU gone\x00AA both-added\x00A  added\x00"
	staged, unstaged, untracked, ignored, unmerged, ok := countPorcelain([]byte(data))
	if !ok || staged != 4 || unstaged != 2 || untracked != 2 || ignored != 1 || unmerged != 3 {
		t.Fatal(staged, unstaged, untracked, ignored, unmerged, ok)
	}
	if _, _, _, _, _, ok := countPorcelain([]byte("garbage")); ok {
		t.Fatal("malformed status accepted")
	}
}

func gitErr(t *testing.T, dir string, args ...string) error {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
	_, err := cmd.CombinedOutput()
	return err
}

// Raw bytes: a patch must not be trimmed before it is judged.
func gitOutput(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A real conflicting merge or cherry-pick: HEAD gains a commit of its own and
// the index then holds unmerged entries for README.md.
func conflictedFixture(t *testing.T, operation string) *deniedTask {
	t.Helper()
	d := deniedFixture(t, "printf 'scratch\\n' > scratch.txt", deniedEntry("Bash"))
	commit := func(content string) {
		if err := os.WriteFile(filepath.Join(d.work, "README.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, d.work, "add", "README.md")
		runGit(t, d.work, "commit", "-qm", content)
	}
	commit("theirs\n")
	theirs := runGit(t, d.work, "rev-parse", "HEAD")
	runGit(t, d.work, "checkout", "-q", "--detach", d.head)
	commit("ours\n")
	args := map[string][]string{"cherry-pick": {"cherry-pick", theirs}, "merge": {"merge", "--no-edit", theirs}}[operation]
	if gitErr(t, d.work, args...) == nil {
		t.Fatal("fixture did not conflict")
	}
	if status := runGit(t, d.work, "status", "--porcelain"); !strings.Contains(status, "UU README.md") {
		t.Fatal("index is not unmerged", status)
	}
	return d
}

// An unmerged index has no single staged content: a patch cannot represent
// it and `git apply --index` could not restore it. No partial procedure is
// offered; the display says that manual review is required and mutates nothing.
func TestPermissionDenialConflictedWorktreeNeedsManualReview(t *testing.T) {
	for _, operation := range []string{"cherry-pick", "merge"} {
		t.Run(operation, func(t *testing.T) {
			d := conflictedFixture(t, operation)
			anchor := d.g.Policy.Workspace
			// Why the guard is needed: Git itself does not put the conflict in a patch.
			if cached := gitOutput(t, d.work, "--no-optional-locks", "diff", "--cached", "--no-color", d.head); !bytes.Contains(cached, []byte("* Unmerged path README.md")) {
				t.Fatal("fixture does not show the limit of a patch", string(cached))
			}
			before := fileSnapshot(t, anchor, d.work)
			diag, _ := d.diagnosis(t)
			c := diag.Workspace
			if c.State != workspaceChangesRetained || c.Unmerged == nil || *c.Unmerged != 1 || count(c.Unstaged) != 0 || count(c.Commits) != 1 {
				t.Fatal("conflict not reported as retained and unmerged", c)
			}
			if plan := diag.preservation(); len(plan.steps) != 0 || len(plan.writes) != 0 {
				t.Fatal("a patch procedure was offered for a conflict", plan)
			}
			text := d.summary(t)
			for _, want := range []string{"untracked 1 · unmerged 1", "manual review required", "No preservation steps are offered."} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q:\n%s", want, text)
				}
			}
			if strings.Contains(text, "rerun summary with --details") {
				t.Fatal("normal view promises steps that do not exist", text)
			}
			details := d.summary(t, "--details")
			if !strings.Contains(details, "Preserve      not offered: 1 unmerged path.") || !strings.Contains(details, "Nothing here resolves it") {
				t.Fatal("details do not explain the conflict", details)
			}
			for _, forbidden := range []string{"mktemp", "preserved in", "index.patch", "git apply", "bundle create"} {
				if strings.Contains(details, forbidden) {
					t.Fatal("details offer", forbidden, details)
				}
			}
			var out bytes.Buffer
			if err := summaryCLI([]string{"--state", d.root, "--json"}, &out); err != nil || !strings.Contains(out.String(), `"unmerged":1`) {
				t.Fatal("JSON lost the unmerged count", err)
			}
			if after := fileSnapshot(t, anchor, d.work); !equalSnapshots(before, after) {
				t.Fatal("diagnosing a conflict changed the worktree, index or repository")
			}
		})
	}
}

// The patches must restore the same state whatever the Owner's Git settings
// are. With these settings, ordinary `git diff` output carries terminal
// escapes, has no a/ and b/ prefixes, records a copy or rename, calls an
// external program and drops all context, and `git apply` cannot read it.
func TestPermissionDenialPatchesIgnoreGitConfiguration(t *testing.T) {
	d := layeredFixture(t)
	anchor := d.g.Policy.Workspace
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	multi := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(d.work, "multi.txt"), []byte(multi), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, d.work, "add", "multi.txt")
	// Two distant unstaged hunks, and a staged rename whose content is also edited.
	edited := strings.Replace(strings.Replace(multi, "line 3\n", "three\n", 1), "line 17\n", "seventeen\n", 1)
	if err := os.WriteFile(filepath.Join(d.work, "multi.txt"), []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, d.work, "mv", "README.md", "README2.md")
	for _, kv := range [][2]string{
		{"diff.noprefix", "true"}, {"diff.mnemonicPrefix", "true"}, {"diff.srcPrefix", "X/"}, {"diff.dstPrefix", "Y/"},
		{"color.ui", "always"}, {"color.diff", "always"}, {"diff.renames", "copies"}, {"diff.external", "/bin/false"},
		{"diff.algorithm", "patience"}, {"diff.context", "0"}, {"diff.interHunkContext", "4"},
	} {
		runGit(t, anchor, "config", kv[0], kv[1])
	}
	if runGit(t, d.work, "config", "diff.noprefix") != "true" {
		t.Fatal("configuration does not reach the task worktree")
	}
	diag, _ := d.diagnosis(t)
	if counts(diag.Workspace)[1] == 0 || counts(diag.Workspace)[2] == 0 {
		t.Fatal("both layers must hold changes", diag.Workspace)
	}
	// The hostile configuration really breaks a patch made with only the former options.
	naive := gitOutput(t, d.work, "--no-optional-locks", "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", d.head)
	naivePath := filepath.Join(t.TempDir(), "naive.patch")
	if err := os.WriteFile(naivePath, naive, 0600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(t.TempDir(), "probe")
	runGit(t, anchor, "worktree", "add", "--detach", probe, d.head)
	if !bytes.Contains(naive, []byte("\x1b[")) || gitErr(t, probe, "apply", "--index", "--check", naivePath) == nil {
		t.Fatal("fixture configuration does not break a plain patch", string(naive))
	}
	plan := diag.preservation()
	got := runPreservation(t, plan)
	if got.code != 0 {
		t.Fatal("procedure failed", got)
	}
	for _, name := range []string{"index.patch", "worktree.patch"} {
		patch, err := os.ReadFile(filepath.Join(got.dir, name))
		if err != nil || len(patch) == 0 || bytes.Contains(patch, []byte("\x1b")) || !bytes.Contains(patch, []byte("diff --git a/")) ||
			!bytes.Contains(patch, []byte("--- a/")) && !bytes.Contains(patch, []byte("--- /dev/null")) || !bytes.Contains(patch, []byte("+++ b/")) {
			t.Fatal("patch is not in standard form:", name, err, string(patch))
		}
	}
	if worktree, _ := os.ReadFile(filepath.Join(got.dir, "worktree.patch")); strings.Count(string(worktree), "\n@@ ") < 2 {
		t.Fatal("worktree patch lost its hunks")
	}
	requireSameLayers(t, d.work, restorePreserved(t, d, got.dir, d.head))
}
