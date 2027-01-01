package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The verification reads the candidate's README.md, so the worker's mode also
// selects its result. Its output must never leave the Dispatcher.
const syntheticCheck = `#!/bin/sh
echo private-diff-content
if grep -q bad README.md; then exit 7; fi
if grep -q dirty README.md; then echo x > stray.txt; fi
if grep -q kill README.md; then kill -9 $$; fi
if grep -q stall README.md; then sleep 60; fi
exit 0
`

// Leaves evidence outside every checkout that the verification was started.
const recordingCheck = `#!/bin/sh
: > "$0.ran"
if grep -q stop-during README.md; then (umask 077; echo OWNER_STOP > ../STOP); fi
exit 0
`

func toolUse(id, name, path string) string {
	return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":{"file_path":"` + path + `"}}]}}`
}

func toolResult(id string, failed bool) string {
	isError := "false"
	if failed {
		isError = "true"
	}
	return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":` + isError + `,"content":"text"}]}}`
}

// A local executable stands in for the CLI: it edits README.md, emits an
// accounted event stream and, when asked to, one refused shell request. The
// stream follows the contract this adapter expects; it is not a live capture.
func verifiedPolicy(t *testing.T, p Policy, denied bool) (Policy, string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(p.Workspace, "ci"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(p.Workspace, "ci", "check.sh"), p.Claude + ".check"} {
		if err := os.WriteFile(path, []byte(syntheticCheck), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, p.Workspace, "add", "ci/check.sh")
	runGit(t, p.Workspace, "commit", "-qm", "add verification")
	events := []string{claudeInit("Read", "Glob", "Grep", "Edit", "Write"), toolUse("edit", "Edit", "$W/README.md"), toolResult("edit", false)}
	entries := ""
	if denied {
		events = append(events, toolUse("x", "Bash", ""), toolResult("x", true))
		entries = deniedEntry("Bash")
	}
	events = append(events, `{"type":"result","subtype":"success","is_error":false,"num_turns":3,"result":"private-command was denied","permission_denials":[`+entries+`]}`)
	script := `#!/bin/sh
set -eu
W=$(pwd -P)
mode=good
if [ -f "$0.mode" ]; then mode=$(cat "$0.mode"); fi
echo "$mode" >> README.md
case "$mode" in
outside) W=/private-path ;;
definition) echo : >> ci/check.sh ;;
swap) echo : >> "$0.check" ;;
stop-before) (umask 077; echo OWNER_STOP > ../STOP) ;;
esac
cat <<EOF
` + strings.Join(events, "\n") + "\nEOF\n"
	if err := os.WriteFile(p.Claude, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.Profiles = maps.Clone(p.Profiles)
	develop := p.Profiles["develop"]
	develop.VerifyProfile, develop.VerifyPaths = "check", []string{"ci/"}
	p.Profiles["develop"] = develop
	p.Profiles["check"] = ExecutionProfile{Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/sh", "ci/check.sh"}}
	return p, runGit(t, p.Workspace, "rev-parse", "HEAD")
}

type verifiedFixture struct {
	t        *testing.T
	dir      string
	p        Policy
	j        *Journal
	head     string
	api      *fakePRRemote
	launches int
}

func newVerifiedFixture(t *testing.T, denied bool, tweak func(*Policy)) *verifiedFixture {
	t.Helper()
	dir, p, _, _ := publicationFixture(t)
	p, head := verifiedPolicy(t, p, denied)
	if tweak != nil {
		tweak(&p)
	}
	f := &verifiedFixture{t: t, dir: dir + "-verified", p: p, head: head}
	if err := initState(f.dir, p); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.api = &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true}
	return f
}

// Everything after a restart comes from the durable journal.
func (f *verifiedFixture) restart() {
	f.t.Helper()
	_, j, err := loadState(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	f.j = j
}

func (f *verifiedFixture) task(id, mode string, commentID int64) {
	f.t.Helper()
	if err := os.WriteFile(f.p.Claude+".mode", []byte(mode), 0600); err != nil {
		f.t.Fatal(err)
	}
	f.api.list = append(f.api.list, prTaskComment(f.p, f.api.head, id, "develop", commentID))
}

func (f *verifiedFixture) cycle() (bool, error) {
	return runCycle(context.Background(), f.dir, f.p, f.j, f.api, func(ctx context.Context, p Policy, t Task) (Terminal, error) {
		f.launches++
		return execute(ctx, p, t)
	})
}

func (f *verifiedFixture) journal() string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "journal.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func resultOf(t *testing.T, r Record) resultMetadata {
	t.Helper()
	m, err := parseResultMetadata(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const secondTaskID = "6b90c027-ea3c-4b82-96d7-121220260041"

// Edit, then a refused request. A failed verification is a final, notified
// result that keeps the unpublished candidate; the next task is admitted
// without any Owner action and a passed verification publishes normally.
func TestContainedDenialIsDecidedByVerification(t *testing.T) {
	f := newVerifiedFixture(t, true, nil)
	f.task(taskID, "bad", 101)
	if worked, err := f.cycle(); err != nil || !worked || f.api.posts != 1 || f.api.pushes != 0 || f.api.head != f.head {
		t.Fatal("failed verification was not finalized locally", worked, err, f.api.posts, f.api.pushes)
	}
	f.restart()
	r := f.j.Records[taskID]
	m := resultOf(t, r)
	if r.State != "PUBLISHED" || r.Outcome != "DEVELOPMENT_VERIFICATION_FAILED" || r.Advance != nil ||
		r.PermissionDenial == nil || r.PermissionDenial.Total != 1 || r.PermissionDenial.Tools[denialShell] != 1 || r.PermissionDenial.BaseSHA != f.head ||
		m.Verification == nil || m.Verification.State != verifyFailed || *m.Verification.ExitCode != 7 {
		t.Fatalf("wrong failure record: %+v %+v", r, m.Verification)
	}
	if runGit(t, f.p.Workspace, "rev-parse", m.Candidate.Ref) != m.Candidate.SHA {
		t.Fatal("unpublished candidate not retained")
	}
	if data, err := os.ReadFile(filepath.Join(f.dir, "worktree-"+taskID, "README.md")); err != nil || !strings.Contains(string(data), "bad") {
		t.Fatal("unpublished edit not retained", err)
	}
	requireNoSecrets(t, "result", r.Body)

	f.task(secondTaskID, "good", 102)
	if worked, err := f.cycle(); err != nil || !worked || f.api.posts != 2 || f.api.pushes != 1 {
		t.Fatal("later task not admitted and published", worked, err)
	}
	f.restart()
	r = f.j.Records[secondTaskID]
	m = resultOf(t, r)
	if r.Outcome != "DEVELOPMENT_READY" || r.PermissionDenial == nil || r.Advance == nil || f.api.head != r.Advance.NewSHA ||
		m.Verification == nil || m.Verification.State != verifyPassed || m.Candidate.SHA != r.Advance.NewSHA {
		t.Fatalf("verified candidate not adopted: %+v", r)
	}
	requireNoSecrets(t, "journal", f.journal())
	if worked, err := f.cycle(); err != nil || worked || f.launches != 2 || f.api.pushes != 1 {
		t.Fatal("restart replayed a finished task", worked, err)
	}
	// A record cannot claim a denial its published result does not report.
	r.PermissionDenial = &PermissionDenial{Total: 2, Tools: map[string]int{denialShell: 2}, BaseSHA: r.PermissionDenial.BaseSHA}
	if validPermissionDenial(r) {
		t.Fatal("altered denial evidence accepted")
	}
}

func TestVerificationFinalFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		mode, state string
		tweak       func(*Policy)
	}{
		"checkout changed by the command": {"dirty", verifyInputChanged, nil},
		"definition missing": {"good", verifyNoDefinition, func(p *Policy) {
			develop := p.Profiles["develop"]
			develop.VerifyPaths = []string{"absent/"}
			p.Profiles["develop"] = develop
		}},
		"source directory missing": {"good", verifyNoDefinition, func(p *Policy) {
			check := p.Profiles["check"]
			check.SourcePath = "absent"
			p.Profiles["check"] = check
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t, false, tc.tweak)
			f.task(taskID, tc.mode, 101)
			if worked, err := f.cycle(); err != nil || !worked || f.api.pushes != 0 || f.api.posts != 1 {
				t.Fatal("not a final failure", worked, err)
			}
			f.restart()
			r := f.j.Records[taskID]
			if v := resultOf(t, r).Verification; r.Outcome != "DEVELOPMENT_VERIFICATION_FAILED" || v == nil || v.State != tc.state {
				t.Fatalf("wrong state: %+v %+v", r.Outcome, v)
			}
		})
	}
}

// What is not known to be limited still blocks everything and is never rerun.
func TestUncontainedOrUnknownEffectsStillBlock(t *testing.T) {
	for mode, outcome := range map[string]string{
		"outside":    "PERMISSION_DENIED",   // an edit ran outside the worktree
		"definition": "PERMISSION_DENIED",   // no candidate could be captured
		"swap":       "EXECUTION_UNCERTAIN", // the command's own file was replaced
		"kill":       "EXECUTION_UNCERTAIN", // the verification ended by a signal
		"stall":      "EXECUTION_UNCERTAIN", // the verification reached its time limit
	} {
		t.Run(mode, func(t *testing.T) {
			f := newVerifiedFixture(t, true, func(p *Policy) {
				check := p.Profiles["check"]
				check.Argv = []string{"/bin/sh", p.Claude + ".check"}
				if mode == "stall" {
					check.MaxSeconds = 1
				}
				p.Profiles["check"] = check
			})
			f.task(taskID, mode, 101)
			if worked, err := f.cycle(); err == nil || worked {
				t.Fatal("unknown effect accepted")
			}
			f.restart()
			r := f.j.Records[taskID]
			if r.State != "UNCERTAIN" || r.Outcome != outcome || r.PermissionDenial == nil || r.PermissionDenial.BaseSHA != f.head {
				t.Fatalf("evidence lost: %+v", r)
			}
			f.task(secondTaskID, "good", 102)
			if worked, err := f.cycle(); err == nil || worked || f.launches != 1 || f.api.pushes != 0 || f.api.posts != 0 {
				t.Fatal("unresolved task did not block admission", worked, err)
			}
			requireNoSecrets(t, "journal", f.journal())
		})
	}
}

// Reports a cancellation as soon as a file exists, but never closes Done. Git
// therefore keeps working, and only an explicit check can notice it.
type cancelledByFile struct {
	context.Context
	path string
}

func (c cancelledByFile) Err() error {
	if _, err := os.Lstat(c.path); err == nil {
		return context.Canceled
	}
	return c.Context.Err()
}

// The authorization ends after the agent was launched. No watcher runs here,
// so each case depends on the check made right before the command starts, or,
// for a STOP during the command, on the one before publication.
func TestEndedAuthorizationStopsVerificationAndPush(t *testing.T) {
	past := func() time.Time { return time.Now().Add(-time.Second) }
	for name, tc := range map[string]struct {
		mode   string
		change func(context.Context, *Policy, *Task) context.Context
		ran    bool
		pushes int
	}{
		"still authorized":  {mode: "good", ran: true, pushes: 1},
		"STOP before start": {mode: "stop-before"},
		"STOP during run":   {mode: "stop-during", ran: true},
		"cancelled": {mode: "good", change: func(ctx context.Context, p *Policy, task *Task) context.Context {
			// This ref is the last thing candidate capture writes.
			common := runGit(t, p.Workspace, "rev-parse", "--path-format=absolute", "--git-common-dir")
			return cancelledByFile{ctx, filepath.Join(common, "refs", "agent-dispatcher", "candidates", task.ID)}
		}},
		"task expired": {mode: "good", change: func(ctx context.Context, _ *Policy, task *Task) context.Context {
			task.Expires = past()
			return ctx
		}},
		"grant expired": {mode: "good", change: func(ctx context.Context, p *Policy, _ *Task) context.Context {
			p.Expires = past()
			return ctx
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t, false, func(p *Policy) {
				if err := os.WriteFile(p.Claude+".check", []byte(recordingCheck), 0600); err != nil {
					t.Fatal(err)
				}
				check := p.Profiles["check"]
				check.Argv = []string{"/bin/sh", p.Claude + ".check"}
				p.Profiles["check"] = check
			})
			f.task(taskID, tc.mode, 101)
			worked, err := runCycle(context.Background(), f.dir, f.p, f.j, f.api, func(ctx context.Context, p Policy, task Task) (Terminal, error) {
				if tc.change != nil {
					ctx = tc.change(ctx, &p, &task)
				}
				return execute(ctx, p, task)
			})
			if _, statErr := os.Lstat(f.p.Claude + ".check.ran"); (statErr == nil) != tc.ran {
				t.Fatal("unexpected verification start state", statErr, err)
			}
			if f.api.pushes != tc.pushes {
				t.Fatal("unexpected push count", f.api.pushes, err)
			}
			if tc.pushes != 0 {
				if err != nil || !worked {
					t.Fatal("authorized task not finished", worked, err)
				}
				return
			}
			f.restart()
			r := f.j.Records[taskID]
			if err == nil || worked || f.api.posts != 0 || r.State != "UNCERTAIN" || r.Outcome != "EXECUTION_UNCERTAIN" ||
				r.Advance != nil || r.Failure == nil || r.Failure.Reason != "STOPPED" {
				t.Fatalf("ended authorization not kept uncertain: %v %v %+v %+v", worked, err, r, r.Failure)
			}
		})
	}
}

// Enabling verification does not reinterpret a denial recorded before it.
func TestOldDenialHistoryStaysUnresolved(t *testing.T) {
	f := newVerifiedFixture(t, true, nil)
	f.task(taskID, "outside", 101)
	if _, err := f.cycle(); err == nil {
		t.Fatal("fixture did not record a denial")
	}
	old := f.j.Records[taskID]
	old.PermissionDenial = nil // as an older version wrote it
	f.j.Records[taskID] = old
	if err := writeJournal(f.dir, f.j); err != nil {
		t.Fatal(err)
	}
	f.restart()
	before := f.journal()
	f.task(secondTaskID, "good", 102)
	if worked, err := f.cycle(); err == nil || worked || f.launches != 1 || f.journal() != before {
		t.Fatal("old uncertain record resolved or rewritten", worked, err)
	}
}

func TestVerifiedTaskUnknownPushOrNotificationBlocks(t *testing.T) {
	for name, tc := range map[string]struct {
		mode, state   string
		push, post    bool
		pushes, posts int
	}{
		"push":         {"good", "ADVANCING", true, false, 1, 0},
		"notification": {"bad", "PUBLISHING", false, true, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t, true, nil)
			f.api.commit, f.api.lost, f.api.fakeRemote.lost = false, tc.push, tc.post
			f.task(taskID, tc.mode, 101)
			if _, err := f.cycle(); err == nil {
				t.Fatal("unknown remote result accepted")
			}
			f.restart()
			if r := f.j.Records[taskID]; r.State != tc.state || r.PermissionDenial == nil {
				t.Fatalf("durable intent or denial lost: %+v", r)
			}
			f.task(secondTaskID, "good", 102)
			if worked, err := f.cycle(); err == nil || worked || f.launches != 1 || f.api.pushes != tc.pushes || f.api.posts != tc.posts {
				t.Fatal("unknown mutation repeated or passed over", worked, err, f.api.pushes, f.api.posts)
			}
		})
	}
}

// The failed task spends its budget, the next grant is issued without an Owner
// action, and nothing of the failed candidate moves to it.
func TestAutomaticGrantsContinueAfterFailedVerification(t *testing.T) {
	f := newAutoFixture(t, true)
	p, head := verifiedPolicy(t, f.p, true)
	f.p, f.head = p, head
	f.setup(p)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 2, TotalItems: 2})
	apis := map[string]*dynamicTestRemote{}
	submit := func(id, task, mode string, commentID int64) {
		t.Helper()
		if err := os.WriteFile(p.Claude+".mode", []byte(mode), 0600); err != nil {
			t.Fatal(err)
		}
		g := f.grant(id)
		branch := dynamicNamespace(g.Policy) + task
		api := &dynamicTestRemote{
			bootstrapCatalogRemote: bootstrapCatalogRemote{
				catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: g.Policy, postBase: commentID}, heads: map[string]string{}},
				prs:             map[string]int64{},
			},
			dir:  g.Dir,
			base: head,
		}
		api.list = []Comment{catalogPRComment(t, g.Policy, branch, head, task, "develop", commentID)}
		apis[id] = api
	}
	next, launches := 0, 0
	step := func() bool {
		t.Helper()
		worked, _, err := supervisorStep(context.Background(), f.root, nil, f.grants(), &next,
			func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, apis[g.Policy.GrantID],
					func(ctx context.Context, p Policy, task Task) (Terminal, error) {
						launches++
						return execute(ctx, p, task)
					}, nil, prior)
			})
		if err != nil {
			t.Fatal(err)
		}
		return worked
	}
	submit(first, taskID, "bad", 101)
	if !step() || launches != 1 || len(apis[first].pushes) != 0 {
		t.Fatal("first task not finalized")
	}
	if !step() || len(f.grants()) != 2 || launches != 1 {
		t.Fatal("failed verification stopped automatic issuance")
	}
	second := ""
	for _, g := range f.grants() {
		if g.Policy.GrantID != first {
			second = g.Policy.GrantID
		}
	}
	submit(second, secondTaskID, "good", 1001)
	if !step() || launches != 2 || len(apis[second].pushes) != 1 || apis[second].pushes[0].OldSHA != head {
		t.Fatal("independent task did not run on the new grant")
	}
	if r := f.grant(first).Journal.Records[taskID]; r.Outcome != "DEVELOPMENT_VERIFICATION_FAILED" || r.PermissionDenial == nil {
		t.Fatalf("failure evidence changed: %+v", r)
	}
	if s := f.status(deadline()); s.Tasks.Used != 2 || s.Tasks.Unissued != 0 {
		t.Fatalf("failed task returned its budget: %+v", s.Tasks)
	}
}

func TestDenialContainmentConditions(t *testing.T) {
	work := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(work, "src")); err != nil {
		t.Fatal(err)
	}
	offered := []string{"Read", "Glob", "Grep", "Edit", "Write"}
	denied := []any{map[string]any{"tool_name": "Bash", "tool_use_id": "x"}}
	edit := func(path string) []string { return []string{toolUse("e", "Edit", path), toolResult("e", false)} }
	refused := []string{toolUse("x", "Bash", ""), toolResult("x", true)}
	good := append(edit(work+"/README.md"), refused...)
	contained := func(events []string, denied []any) bool {
		return deniedBeforeExecution([]byte(strings.Join(events, "\n")), work, offered, []string{"README.md", "src/", "docs/"}, denied)
	}
	if !contained(good, denied) || !contained(append([]string{toolUse("r", "Read", "/etc/hostname"), toolResult("r", false)}, good...), denied) {
		t.Fatal("accounted session not contained")
	}
	assistant := func(content string) string {
		return `{"type":"assistant","message":{"content":` + content + `}}`
	}
	if !contained(append([]string{claudeInit(offered...), assistant(`[{"type":"thinking"},{"type":"text","text":"x"}]`), `{"type":"rate_limit_event"}`}, good...), denied) {
		t.Fatal("ordinary events not accepted")
	}
	// A tool that was not offered needs its own denial entry. The failure
	// answer alone is not evidence that it did not run.
	mixed := append([]string{toolUse("b", "WebFetch", ""), toolResult("b", true)}, good...)
	second := map[string]any{"tool_name": "WebFetch", "tool_use_id": "b"}
	if !contained(mixed, []any{denied[0], second}) {
		t.Fatal("individually denied requests not contained")
	}
	for name, list := range map[string][]any{
		"no entry":              denied,
		"entry for another ID":  {denied[0], map[string]any{"tool_name": "WebFetch", "tool_use_id": "c"}},
		"entry of another name": {denied[0], map[string]any{"tool_name": "Bash", "tool_use_id": "b"}},
	} {
		if contained(mixed, list) {
			t.Fatal("contained a failed tool that was not offered:", name)
		}
	}
	for name, events := range map[string][]string{
		"denied request returned a result": {toolUse("x", "Bash", ""), toolResult("x", false)},
		"denied request unanswered":        {toolUse("x", "Bash", "")},
		"denied request not in the stream": edit(work + "/README.md"),
		"another tool under that id":       {toolUse("x", "Edit", work+"/README.md"), toolResult("x", true)},
		"edit without a result":            append([]string{toolUse("e", "Edit", work+"/README.md")}, refused...),
		"tool that was not offered ran":    append([]string{toolUse("b", "Bash", ""), toolResult("b", false)}, refused...),
		"result without a request":         append([]string{toolResult("e", false)}, refused...),
		"repeated id":                      append([]string{toolUse("x", "Bash", "")}, refused...),
		"edit outside the worktree":        append(edit("/private-path/x"), refused...),
		"edit through a parent":            append(edit(work+"/docs/../../x"), refused...),
		"edit by a relative path":          append(edit("README.md"), refused...),
		"edit outside the write paths":     append(edit(work+"/Makefile"), refused...),
		"edit through a symlink":           append(edit(work+"/src/x"), refused...),
		"hook ran":                         append([]string{`{"type":"system","subtype":"hook_started"}`}, good...),
		"unfamiliar system event":          append([]string{`{"type":"system","subtype":"unfamiliar"}`}, good...),
		"system event without a subtype":   append([]string{`{"type":"system"}`}, good...),
		"no message":                       append([]string{`{"type":"assistant"}`}, good...),
		"no content":                       append([]string{`{"type":"assistant","message":{}}`}, good...),
		"null content":                     append([]string{assistant(`null`)}, good...),
		"empty content":                    append([]string{assistant(`[]`)}, good...),
		"text instead of blocks":           append([]string{assistant(`"text"`)}, good...),
		"answer without content":           append(edit(work+"/README.md"), toolUse("x", "Bash", ""), `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","is_error":true}]}}`),
		"unfamiliar event":                 append([]string{`{"type":"stream_event"}`}, good...),
		"unfamiliar block":                 append([]string{`{"type":"assistant","message":{"content":[{"type":"server_tool_use"}]}}`}, good...),
		"unreadable event":                 append([]string{"text"}, good...),
	} {
		if contained(events, denied) {
			t.Fatal("contained:", name)
		}
	}
	for name, list := range map[string][]any{
		"repeated denial":   {denied[0], denied[0]},
		"denial without id": {map[string]any{"tool_name": "Bash"}},
		"malformed denial":  {"Bash"},
	} {
		if contained(good, list) {
			t.Fatal("contained:", name)
		}
	}
}

func TestVerificationPolicyIsLocalAndSeparate(t *testing.T) {
	_, p, _, _ := publicationFixture(t)
	p, _ = verifiedPolicy(t, p, false)
	if err := validateCatalog(p); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(develop, check *ExecutionProfile){
		"unknown profile":             func(d, _ *ExecutionProfile) { d.VerifyProfile = "absent" },
		"agent as the check":          func(d, _ *ExecutionProfile) { d.VerifyProfile = "develop" },
		"no definition":               func(d, _ *ExecutionProfile) { d.VerifyPaths = nil },
		"definition without a check":  func(d, _ *ExecutionProfile) { d.VerifyProfile = "" },
		"definition in a write path":  func(d, _ *ExecutionProfile) { d.VerifyPaths = []string{"src/check.sh"} },
		"write path in a definition":  func(d, _ *ExecutionProfile) { d.WritePaths = []string{"ci/tests/"} },
		"definition is a write path":  func(d, _ *ExecutionProfile) { d.VerifyPaths = []string{"README.md"} },
		"agent shell beside it":       func(d, _ *ExecutionProfile) { d.ValidationCommands = []string{"make test"} },
		"task-selected variant":       func(_, c *ExecutionProfile) { c.CommandVariants = map[string][]string{"a": {"x"}} },
		"verification of a command":   func(_, c *ExecutionProfile) { c.VerifyProfile, c.VerifyPaths = "check", []string{"ci/"} },
		"definition leaves the repo":  func(d, _ *ExecutionProfile) { d.VerifyPaths = []string{"../ci/"} },
		"definition given as a glob":  func(d, _ *ExecutionProfile) { d.VerifyPaths = []string{"ci/*"} },
		"definition given repeatedly": func(d, _ *ExecutionProfile) { d.VerifyPaths = []string{"ci/", "ci/"} },
	} {
		q := p
		q.Profiles = maps.Clone(p.Profiles)
		develop, check := q.Profiles["develop"], q.Profiles["check"]
		change(&develop, &check)
		q.Profiles["develop"], q.Profiles["check"] = develop, check
		if validateCatalog(q) == nil {
			t.Fatal("accepted:", name)
		}
	}
	args, err := claudeArgs(p.Profiles["develop"].legacy(p), Task{Profile: "goal-development", Timeout: 10, Prompt: "Edit"})
	if err != nil || strings.Join(claudeToolList(args), ",") != "Read,Glob,Grep,Edit,Write" || strings.Contains(strings.Join(args, "\n"), "Bash") {
		t.Fatal("the agent of a verified profile has a shell", err, args)
	}
	// The same guidance reaches profiles whose candidates nobody verifies.
	if strings.Contains(args[len(args)-1], "erification") {
		t.Fatal("guidance promises a verification")
	}
}

// What `setup --verify-path` stores and what the Owner confirms.
func TestVerificationSetupAndReview(t *testing.T) {
	_, p, _, _ := publicationFixture(t)
	review := func() string {
		t.Helper()
		text, err := verificationReview(p)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if err := bindVerification(p, nil); err != nil || !strings.Contains(review(), `"develop" candidates are NOT verified`) {
		t.Fatal("missing verification not shown", err, review())
	}
	if bindVerification(p, []string{"src/Makefile"}) == nil {
		t.Fatal("replaceable definition accepted")
	}
	if err := bindVerification(p, []string{"Makefile", "ci/"}); err != nil {
		t.Fatal(err)
	}
	if err := validateCatalog(p); err != nil || p.Profiles["develop"].VerifyProfile != "check" {
		t.Fatal("setup did not bind the check", err)
	}
	for _, want := range []string{`runs "check" on every "develop" candidate`, `["Makefile","ci/"]`, "no shell"} {
		if !strings.Contains(review(), want) {
			t.Fatalf("missing %q:\n%s", want, review())
		}
	}
	delete(p.Profiles, "check")
	if bindVerification(p, []string{"Makefile"}) == nil {
		t.Fatal("verification without a fixed check accepted")
	}
}
