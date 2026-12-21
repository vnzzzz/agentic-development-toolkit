package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
	for name, content := range map[string]string{"README.md": "old\n", ".gitignore": "*.log\n"} {
		if err := os.WriteFile(filepath.Join(p.Workspace, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, p.Workspace, "add", "README.md", ".gitignore")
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
	if advice.Reason != "REVIEW_PERMISSION_DENIAL" || !advice.OwnerDecision || len(advice.Commands) != 0 {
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
	if lines := strings.Count(text, "\n"); lines > 18 {
		t.Fatal("normal view is not concise", lines, text)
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
			if !strings.Contains(text, tc.want) || strings.Contains(text, "no changes found") || strings.Contains(text, "tracked.patch") {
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
	// Without a start commit the only honest comparison is with HEAD.
	if !strings.Contains(text, "diff --binary --no-ext-diff --no-textconv HEAD") && strings.Contains(text, "tracked.patch") {
		t.Fatal("legacy procedure compares with an unknown commit", text)
	}
	if strings.Contains(text, "bundle create") {
		t.Fatal("bundle offered without a start commit", text)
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
		"wrong outcome":  with(Record{State: "UNCERTAIN", Outcome: "EXECUTION_UNCERTAIN"}, good),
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

// The shortest procedure is existing Git and tar commands. Run exactly as
// printed, they preserve every unverified category and leave the original
// worktree, its index and all refs untouched.
func TestPermissionDenialPreservationProcedure(t *testing.T) {
	d := deniedFixture(t, "printf 'private-diff-content\\n' > README.md\nprintf 'created\\n' > added.txt\nprintf 'x\\n' > debug.log",
		deniedEntry("Edit"))
	runGit(t, d.work, "add", "added.txt")
	runGit(t, d.work, "commit", "-qm", "worker commit")
	if err := os.Mkdir(filepath.Join(d.work, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	runGit(t, filepath.Join(d.work, "nested"), "init", "-q")
	if err := os.WriteFile(filepath.Join(d.work, "nested", "inner.txt"), []byte("inner\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.work, "staged.txt"), []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, d.work, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(d.work, "loose.txt"), []byte("loose\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diag, _ := d.diagnosis(t)
	steps := diag.preservationSteps()
	if len(steps) != 4 || !strings.HasPrefix(steps[0], "D=$(mktemp -d ") {
		t.Fatal("unexpected procedure", steps)
	}
	text := d.summary(t, "--details")
	for _, step := range steps {
		if !strings.Contains(text, "$ "+step) {
			t.Fatal("printed procedure differs from the tested one", step)
		}
	}
	for _, want := range []string{"Included: commits since the start, staged, unstaged and untracked files.", "Excluded: ignored files, .git and nested repositories.", "Start commit  " + d.head} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	anchor := d.g.Policy.Workspace
	before := fileSnapshot(t, anchor, d.work)
	tmp := t.TempDir()
	cmd := exec.Command("sh", "-ec", strings.Join(steps, "\n")+"\nprintf '%s' \"$D\" > \"$OUT\"")
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "OUT="+filepath.Join(tmp, "dir"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if after := fileSnapshot(t, anchor, d.work); !equalSnapshots(before, after) {
		t.Fatal("preservation changed the original worktree, index or repository")
	}
	dest, err := os.ReadFile(filepath.Join(tmp, "dir"))
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the preserved state from the start commit and compare with the
	// retained worktree: nothing is missing and nothing excluded is present.
	rebuilt := filepath.Join(tmp, "rebuilt")
	runGit(t, anchor, "worktree", "add", "--detach", rebuilt, d.head)
	runGit(t, rebuilt, "apply", filepath.Join(string(dest), "tracked.patch"))
	if out, err := exec.Command("tar", "-xf", filepath.Join(string(dest), "untracked.tar"), "-C", rebuilt).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	for name, want := range map[string]string{"README.md": "private-diff-content\n", "added.txt": "created\n", "staged.txt": "staged\n", "loose.txt": "loose\n"} {
		if got, err := os.ReadFile(filepath.Join(rebuilt, name)); err != nil || string(got) != want {
			t.Fatal("preserved state is missing", name, err)
		}
	}
	for _, name := range []string{"debug.log", "nested/inner.txt", "nested/.git"} {
		if _, err := os.Lstat(filepath.Join(rebuilt, name)); err == nil {
			t.Fatal("excluded path was preserved", name)
		}
	}
	if out := runGit(t, rebuilt, "bundle", "list-heads", filepath.Join(string(dest), "commits.bundle")); !strings.Contains(out, "HEAD") {
		t.Fatal("commits were not preserved", out)
	}
	if out, err := exec.Command("git", "-C", rebuilt, "bundle", "verify", filepath.Join(string(dest), "commits.bundle")).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	info, err := os.Stat(string(dest))
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("preservation directory is not private", err)
	}
}

func TestPermissionDenialCountsPorcelain(t *testing.T) {
	data := "M  staged\x00 M unstaged\x00MM both\x00R  new\x00old\x00?? loose\x00?? other\x00!! ignored.log\x00UU conflict\x00A  added\x00"
	staged, unstaged, untracked, ignored, ok := countPorcelain([]byte(data))
	if !ok || staged != 4 || unstaged != 3 || untracked != 2 || ignored != 1 {
		t.Fatal(staged, unstaged, untracked, ignored, ok)
	}
	if _, _, _, _, ok := countPorcelain([]byte("garbage")); ok {
		t.Fatal("malformed status accepted")
	}
}
