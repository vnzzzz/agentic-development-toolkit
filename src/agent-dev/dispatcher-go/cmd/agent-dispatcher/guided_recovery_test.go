package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The Owner's typed answer, delivered after the preview was written and before
// it is read. `before` is where a test changes the state during the review.
type answerReader struct {
	text   string
	before func()
	read   bool
}

func (r *answerReader) Read(p []byte) (int, error) {
	if r.read || r.text == "" {
		return 0, io.EOF
	}
	r.read = true
	if r.before != nil {
		r.before()
	}
	return copy(p, r.text), nil
}

const secondTask = "6b90c027-ea3c-4b82-96d7-121220260013"

// A denied task in a real managed grant (see deniedFixture), a HALTED
// lifecycle as the supervisor leaves it, and a recover environment that never
// starts a process.
type guidedFixture struct {
	*deniedTask
	containerLock string
	starts        int
}

func guided(t *testing.T, d *deniedTask) *guidedFixture {
	t.Helper()
	f := &guidedFixture{deniedTask: d, containerLock: filepath.Join(t.TempDir(), "container-lock")}
	i, _, err := snapshotInventory(d.root)
	if err != nil {
		t.Fatal(err)
	}
	halted := daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: time.Now().UTC().Add(-time.Minute), EndedAt: time.Now().UTC(),
		HaltCause: &haltCause{Stage: "TASK", Reason: "UNRESOLVED"}}
	if err := saveLifecycle(d.root, halted); err != nil {
		t.Fatal(err)
	}
	return f
}

func guidedDenied(t *testing.T) *guidedFixture {
	t.Helper()
	return guided(t, deniedFixture(t, ":", deniedEntry("Bash")))
}

func (f *guidedFixture) grant(t *testing.T, id string) retainedGrant {
	t.Helper()
	_, grants, err := snapshotInventory(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		if g.Policy.GrantID == id {
			return g
		}
	}
	t.Fatal("unknown grant", id)
	return retainedGrant{}
}

// Another authorized grant under the same supervisor, for a different Issue.
func (f *guidedFixture) addGrant(t *testing.T) retainedGrant {
	t.Helper()
	p := f.g.Policy
	p.GrantID = ""
	p.Issue++
	id, err := enrollGrant(f.root, p)
	if err != nil {
		t.Fatal(err)
	}
	return f.grant(t, id)
}

type recoverResult struct {
	out string
	err error
}

func (f *guidedFixture) run(t *testing.T, answer string, before func(), step func(string) error, start func() error) recoverResult {
	t.Helper()
	var out bytes.Buffer
	err := runGuidedRecovery(f.root, recoverEnv{
		in: &answerReader{text: answer, before: before}, out: &out,
		lockContainer: func() (*os.File, error) { return lockDispatcherAt(f.containerLock) },
		start: func(string) error {
			f.starts++
			if start != nil {
				return start()
			}
			return nil
		},
		beforeStep: step,
	})
	return recoverResult{out.String(), err}
}

type retirement struct {
	grantStop, abandoned bool
	phase                string
	rootStop             bool
	audits               int
}

func (f *guidedFixture) state(t *testing.T) retirement {
	t.Helper()
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	i, _, err := snapshotInventory(f.root)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := readLifecycle(f.root, i.Identity)
	if err != nil {
		t.Fatal(err)
	}
	phase := "none"
	if lifecycle != nil {
		phase = lifecycle.Phase
	}
	audits, err := filepath.Glob(filepath.Join(f.root, "recovery-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return retirement{exists(filepath.Join(f.g.Dir, "STOP")), exists(filepath.Join(f.g.Dir, "abandoned.json")), phase,
		exists(filepath.Join(f.root, "STOP")), len(audits)}
}

var (
	untouched = retirement{false, false, "HALTED", false, 0}
	retired   = retirement{true, true, "EXITED", false, 1}
)

func (f *guidedFixture) everything(t *testing.T) map[string]string {
	t.Helper()
	return fileSnapshot(t, f.root, f.g.Policy.Workspace)
}

// The state a preview or refusal must leave exactly as it found it.
func (f *guidedFixture) requireUnchanged(t *testing.T, before map[string]string) {
	t.Helper()
	if !equalSnapshots(before, f.everything(t)) {
		t.Fatal("state, journal or worktree changed")
	}
}

func TestGuidedRecoveryRetiresTheDeniedGrantAndResumesOthers(t *testing.T) {
	f := guidedDenied(t)
	other := f.addGrant(t)
	journalBefore, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	worktreeBefore := fileSnapshot(t, f.work)

	// summary points to the reviewed command and offers nothing that mutates.
	_, advice := f.diagnosis(t)
	if !reflect.DeepEqual(advice.Commands, [][]string{{"agent-dispatcher", "recover", "--state", f.root}}) || !advice.OwnerDecision {
		t.Fatal("summary does not offer exactly the reviewed recover", advice)
	}
	if text := f.summary(t); !strings.Contains(text, "$ agent-dispatcher recover --state "+f.root) {
		t.Fatal("summary does not guide the Owner", text)
	}

	res := f.run(t, "y\n", nil, nil, nil)
	if res.err != nil {
		t.Fatal(res.err, res.out)
	}
	t.Logf("Synthetic recover (confirmed)\n%s", res.out)
	for _, want := range []string{
		"Dispatcher recovery  example/repo",
		"Target     grant " + f.g.Policy.GrantID + " · Issue #50",
		"Task       " + taskID + " · permission denied at EXECUTE",
		"Denied requests: 1 — shell 1",
		"Task worktree: no changes found — commits 0 · staged 0 · unstaged 0 · untracked 0",
		"Effects    unknown: the task is retired as unknown and never rerun",
		"Kept       journal, task identities and worktree; no authorization is added",
		"Forfeits   1 unused task of this grant",
		"Resumes    Issue #51 · grant " + other.Policy.GrantID,
		"2/2 tasks left · expires ",
		"1. revoke the grant", "2. retire its task as unknown", "3. recover the supervisor (an Owner STOP is never cleared)",
		"4. start the supervisor for the 1 grant above",
		"Proceed? [y/N] ",
		"Done         revoked the grant; retired its task as unknown; recovered the supervisor; requested the supervisor start.",
		"Next         agent-dispatcher summary --state " + f.root,
	} {
		if !strings.Contains(res.out, want) {
			t.Fatalf("missing %q:\n%s", want, res.out)
		}
	}
	requireNoSecrets(t, "recover output", res.out)
	if strings.Contains(res.out, f.work) {
		t.Fatal("worktree path printed", res.out)
	}
	if f.starts != 1 || f.state(t) != retired {
		t.Fatal("wrong outcome", f.starts, f.state(t))
	}

	// The original history and worktree are kept byte for byte.
	journalAfter, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json"))
	if err != nil || !bytes.Equal(journalBefore, journalAfter) {
		t.Fatal("journal rewritten", err)
	}
	if !equalSnapshots(worktreeBefore, fileSnapshot(t, f.work)) {
		t.Fatal("worktree changed")
	}
	g := f.grant(t, f.g.Policy.GrantID)
	if !g.Abandoned || len(g.Journal.Records) != 1 || g.Journal.Records[taskID].Outcome != "PERMISSION_DENIED" {
		t.Fatal("history not retained as unknown", g.Abandoned)
	}
	audits, _ := filepath.Glob(filepath.Join(f.root, "recovery-*.json"))
	raw, err := os.ReadFile(audits[0])
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Previous daemonLifecycle `json:"previous"`
		Guided   bool            `json:"guided"`
	}
	if err := json.Unmarshal(raw, &audit); err != nil || !audit.Guided || audit.Previous.Phase != "HALTED" || audit.Previous.HaltCause == nil {
		t.Fatal("recovery audit lost the previous lifecycle", err, string(raw))
	}
	abandoned, err := os.ReadFile(filepath.Join(f.g.Dir, "abandoned.json"))
	if err != nil {
		t.Fatal(err)
	}
	requireNoSecrets(t, "abandonment record", string(abandoned))
	requireNoSecrets(t, "recovery audit", string(raw))

	report := summaryJSON(t, f.root)
	if report["next_action"] != "START_SUPERVISOR" || report["admission_blocked_by_history"] != false || report["stopped"] != false {
		t.Fatal("history not resolved for the supervisor", report["next_action"])
	}
	if i, grants, err := snapshotInventory(f.root); err != nil || supervisorReady(f.root, i, grants) != nil {
		t.Fatal("supervisor start conditions not met after recovery", err)
	}

	// Only the other grant resumes. The retired grant is never cycled and the
	// denied identity cannot run again, not even when re-posted to another grant.
	apis := map[string]*fakeRemote{other.Policy.GrantID: {p: other.Policy, postBase: 299,
		list: []Comment{grantComment(other.Policy, f.head, taskID, 301)}}}
	otherLaunches, next := 0, 0
	pass := func() (bool, error) {
		_, grants, err := snapshotInventory(f.root)
		if err != nil {
			t.Fatal(err)
		}
		worked, _, err := supervisorPass(context.Background(), grants, &next,
			func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
				if g.Policy.GrantID == f.g.Policy.GrantID {
					t.Fatal("retired grant was cycled")
				}
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, apis[g.Policy.GrantID],
					func(ctx context.Context, p Policy, task Task) (Terminal, error) {
						otherLaunches++
						return success(ctx, p, task)
					}, nil, prior)
			})
		return worked, err
	}
	if worked, err := pass(); worked || err == nil || !strings.Contains(err.Error(), "task identity reused across grants") || otherLaunches != 0 || f.launches != 1 {
		t.Fatal("the denied task identity was replayed", worked, err, otherLaunches, f.launches)
	}
	apis[other.Policy.GrantID].list = []Comment{grantComment(other.Policy, f.head, secondTask, 302)}
	if worked, err := pass(); err != nil || !worked || otherLaunches != 1 || f.launches != 1 || apis[other.Policy.GrantID].posts != 1 {
		t.Fatal("the other grant did not resume", worked, err, otherLaunches, f.launches)
	}
}

func TestGuidedRecoveryCancelAndAnythingButYesChangeNothing(t *testing.T) {
	f := guidedDenied(t)
	f.addGrant(t)
	before := f.everything(t)
	for _, answer := range []string{"\n", " \n", "n\n", "N\n", "no\n", "yes please\n", "ys\n", "y", "", "1\n", "\x1b\n"} {
		res := f.run(t, answer, nil, nil, nil)
		if res.err == nil || !strings.Contains(res.err.Error(), "cancelled without approval; nothing was changed") || !strings.Contains(res.out, "Proceed? [y/N] ") {
			t.Fatalf("answer %q was not a cancellation: %v\n%s", answer, res.err, res.out)
		}
		if f.starts != 0 || f.state(t) != untouched {
			t.Fatalf("answer %q changed state", answer)
		}
	}
	t.Logf("Synthetic recover (Enter cancels)\n%s", f.run(t, "\n", nil, nil, nil).out)
	f.requireUnchanged(t, before)
	// The same fixture still recovers once the Owner does confirm.
	for _, answer := range []string{"yes\n", "Y\n"} {
		g := guidedDenied(t)
		if res := g.run(t, answer, nil, nil, nil); res.err != nil || g.state(t) != retired {
			t.Fatalf("answer %q did not confirm: %v", answer, res.err)
		}
	}
	if f.state(t) != untouched {
		t.Fatal("a cancelled run left a mark")
	}
}

func TestGuidedRecoveryDoesNotProceedWhenTheStateChangesAfterTheReview(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(t *testing.T, f *guidedFixture, other retainedGrant)
		stop       bool
	}{
		{"work appears in the worktree", "changes remain in the task worktree", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			if err := os.WriteFile(filepath.Join(f.work, "late.txt"), []byte("late\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the worktree disappears", "the task worktree is missing", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			if err := os.RemoveAll(f.work); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the Owner sets STOP", "an Owner STOP is set", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			if err := stopState(f.root); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"another grant becomes unresolved", "more than one grant has unresolved history", func(t *testing.T, f *guidedFixture, other retainedGrant) {
			r := Record{TaskID: "6b90c027-ea3c-4b82-96d7-121220260099", CommentID: 150, TaskSHA: digest([]byte("task")), State: "UNCERTAIN"}
			if err := transition(other.Dir, other.Journal, r); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the denial evidence changes", "the state changed after the review", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			r := f.g.Journal.Records[taskID]
			e := *r.PermissionDenial
			e.Total, e.Tools = 2, map[string]int{denialShell: 2}
			r.PermissionDenial = &e
			if err := transition(f.g.Dir, f.g.Journal, r); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the lifecycle changes", "the state changed after the review", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			i, _, err := snapshotInventory(f.root)
			if err != nil {
				t.Fatal(err)
			}
			l := daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: time.Now().UTC().Add(-time.Hour), EndedAt: time.Now().UTC(),
				HaltCause: &haltCause{Stage: "INVENTORY", Reason: "FAILED"}}
			if err := saveLifecycle(f.root, l); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the resumed grant is revoked", "the state changed after the review", func(t *testing.T, f *guidedFixture, other retainedGrant) {
			if err := revokeGrant(f.root, other.Policy.GrantID); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a new grant is enrolled", "the state changed after the review", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			f.addGrant(t)
		}, false},
		{"the supervisor takes the root lock", "lock unavailable", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			lock, err := lockState(f.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { lock.Close() })
		}, false},
		{"another Dispatcher holds the container lock", "already active", func(t *testing.T, f *guidedFixture, _ retainedGrant) {
			lock, err := lockDispatcherAt(f.containerLock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { lock.Close() })
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := guidedDenied(t)
			other := f.addGrant(t)
			res := f.run(t, "y\n", func() { tc.change(t, f, other) }, nil, nil)
			if res.err == nil || !strings.Contains(res.err.Error(), tc.want) || !strings.Contains(res.err.Error(), "nothing was changed") {
				t.Fatalf("expected %q, got %v\n%s", tc.want, res.err, res.out)
			}
			// The target is untouched. An Owner STOP that appeared stays set.
			want := untouched
			want.rootStop = tc.stop
			if f.starts != 0 || f.state(t) != want {
				t.Fatalf("state moved after a voided review: starts=%d %+v", f.starts, f.state(t))
			}
			requireNoSecrets(t, "output", res.out)
		})
	}
}

// Two runs at once, or one after the other, never retire twice or start twice.
func TestGuidedRecoveryIsNotRepeatedByADuplicate(t *testing.T) {
	f := guidedDenied(t)
	f.addGrant(t)
	var inner recoverResult
	outer := f.run(t, "y\n", func() { inner = f.run(t, "y\n", nil, nil, nil) }, nil, nil)
	if inner.err != nil {
		t.Fatal(inner.err, inner.out)
	}
	if outer.err == nil || !strings.Contains(outer.err.Error(), "no grant has unresolved history") || !strings.Contains(outer.err.Error(), "nothing was changed") {
		t.Fatal("the run that was overtaken went on", outer.err, outer.out)
	}
	if f.starts != 1 || f.state(t) != retired {
		t.Fatal("retired or started twice", f.starts, f.state(t))
	}
	again := f.run(t, "y\n", nil, nil, nil)
	if again.err == nil || strings.Contains(again.out, "Proceed?") || f.starts != 1 || f.state(t) != retired {
		t.Fatal("a repeated run was offered", again.err)
	}
}

func TestGuidedRecoveryRefusesWhatItDoesNotCover(t *testing.T) {
	denied := func(t *testing.T) *guidedFixture { return guidedDenied(t) }
	rewrite := func(t *testing.T, f *guidedFixture, edit func(*Record)) {
		t.Helper()
		r := f.g.Journal.Records[taskID]
		edit(&r)
		if err := transition(f.g.Dir, f.g.Journal, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, want string
		build      func(t *testing.T) *guidedFixture
		shown      []string
	}{
		{"commits, staged, unstaged and untracked changes", "changes remain in the task worktree; preserve them first",
			func(t *testing.T) *guidedFixture { return guided(t, layeredFixture(t)) },
			[]string{"unverified changes retained — commits 1 · staged 2 · unstaged 3 · untracked 2", "Preserve them before any cleanup: rerun summary with --details",
				"Guided recovery stops here, before anything changes. The manual steps stay available"}},
		{"unmerged conflict", "changes remain in the task worktree",
			func(t *testing.T) *guidedFixture { return guided(t, conflictedFixture(t, "cherry-pick")) },
			[]string{"unmerged 1", "manual review required"}},
		{"worktree that cannot be verified", "the task worktree could not be fully inspected",
			func(t *testing.T) *guidedFixture {
				f := denied(t)
				os.RemoveAll(f.work)
				if err := os.Mkdir(f.work, 0700); err != nil {
					t.Fatal(err)
				}
				return f
			}, []string{"could not be fully inspected", "Do not treat it as unchanged."}},
		{"worktree that is missing", "the task worktree is missing, so changes it may have held cannot be ruled out; check it by hand first",
			func(t *testing.T) *guidedFixture {
				f := denied(t)
				if err := os.RemoveAll(f.work); err != nil {
					t.Fatal(err)
				}
				return f
			}, []string{"Task worktree: missing. Retained changes cannot be inspected or preserved from here.", "Do not recreate it or rerun the task.",
				"Guided recovery stops here, before anything changes. The manual steps stay available"}},
		{"Owner STOP", "an Owner STOP is set and guided recovery never clears it", func(t *testing.T) *guidedFixture {
			f := denied(t)
			if err := stopState(f.root); err != nil {
				t.Fatal(err)
			}
			return f
		}, nil},
		{"two unresolved grants", "more than one grant has unresolved history", func(t *testing.T) *guidedFixture {
			f := denied(t)
			other := f.addGrant(t)
			r := Record{TaskID: "6b90c027-ea3c-4b82-96d7-121220260099", CommentID: 150, TaskSHA: digest([]byte("task")), State: "UNCERTAIN"}
			if err := transition(other.Dir, other.Journal, r); err != nil {
				t.Fatal(err)
			}
			return f
		}, nil},
		{"unknown effect that is not a denial", "the unresolved task is not a permission denial at EXECUTE", func(t *testing.T) *guidedFixture {
			f := denied(t)
			rewrite(t, f, func(r *Record) {
				r.Outcome, r.PermissionDenial = "", nil
				r.Failure = &TaskFailure{Stage: "EXECUTE", Reason: "CLAUDE_CLI_EXIT"}
			})
			return f
		}, nil},
		{"denial recorded outside EXECUTE", "the unresolved task is not a permission denial at EXECUTE", func(t *testing.T) *guidedFixture {
			f := denied(t)
			rewrite(t, f, func(r *Record) { r.Failure = &TaskFailure{Stage: "SECRET_SCAN", Reason: "PERMISSION_DENIED"} })
			return f
		}, nil},
		{"record without a failure stage", "the unresolved task is not a permission denial at EXECUTE", func(t *testing.T) *guidedFixture {
			f := denied(t)
			rewrite(t, f, func(r *Record) { r.Failure, r.PermissionDenial = nil, nil })
			return f
		}, nil},
		{"result ready to publish", "the unresolved task is not a permission denial at EXECUTE", func(t *testing.T) *guidedFixture {
			f := denied(t)
			rewrite(t, f, func(r *Record) {
				r.State, r.Outcome, r.PermissionDenial, r.Failure, r.Body = "READY", "GOAL_CLI_OK", nil, nil, "result"
			})
			return f
		}, nil},
		{"the supervisor holds the root lock", "the supervisor is running or another recovery holds the state root", func(t *testing.T) *guidedFixture {
			f := denied(t)
			lock, err := lockState(f.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { lock.Close() })
			return f
		}, nil},
		{"nothing is unresolved", "no grant has unresolved history", func(t *testing.T) *guidedFixture {
			f := denied(t)
			if res := f.run(t, "y\n", nil, nil, nil); res.err != nil {
				t.Fatal(res.err)
			}
			f.starts = 0
			return f
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.build(t)
			before := f.everything(t)
			res := f.run(t, "y\n", nil, nil, nil)
			if res.err == nil || !strings.Contains(res.err.Error(), "guided recovery is not offered: "+tc.want) || !strings.Contains(res.err.Error(), "nothing was changed") {
				t.Fatalf("expected a refusal %q, got %v\n%s", tc.want, res.err, res.out)
			}
			t.Logf("Synthetic refusal: %v\n%s", res.err, res.out)
			if strings.Contains(res.out, "Proceed?") || strings.Contains(res.out, "This will, in order") || f.starts != 0 {
				t.Fatal("a refused case was offered or acted on", res.out)
			}
			for _, want := range tc.shown {
				if !strings.Contains(res.out, want) {
					t.Fatalf("missing %q:\n%s", want, res.out)
				}
			}
			requireNoSecrets(t, "refusal", res.out)
			if strings.Contains(res.out, f.work) {
				t.Fatal("worktree path printed", res.out)
			}
			f.requireUnchanged(t, before)
			// summary offers recover exactly where recover would proceed.
			if text := f.summary(t); strings.Contains(text, "recover --state") {
				t.Fatal("summary offers a command that would refuse", text)
			}
		})
	}
}

// The existing commands, with the container lock supplied by the test: a live
// Dispatcher in the same container holds the real one.
func (f *guidedFixture) manualRoute(t *testing.T) {
	t.Helper()
	lock := func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }
	sha, err := grantJournalDigest(f.grant(t, f.g.Policy.GrantID))
	if err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(f.root, f.g.Policy.GrantID); err != nil {
		t.Fatal("grant-revoke", err)
	}
	if err := abandonGrantUsing(f.root, f.g.Policy.GrantID, sha, lock); err != nil {
		t.Fatal("grant-abandon", err)
	}
	if err := recoverSupervisorMode(f.root, false, lock); err != nil {
		t.Fatal("supervisor-recover", err)
	}
}

// Changes and unverifiable worktrees stop at the preservation guidance, but the
// manual route stays what it was: revoke, abandon, then recover explicitly.
func TestGuidedRecoveryLeavesTheManualRouteIntact(t *testing.T) {
	f := guided(t, layeredFixture(t))
	if res := f.run(t, "y\n", nil, nil, nil); res.err == nil || f.state(t) != untouched {
		t.Fatal("changes were not refused", res.err)
	}
	sha, err := grantJournalDigest(f.grant(t, f.g.Policy.GrantID))
	if err != nil {
		t.Fatal(err)
	}
	// The exact values the manual commands need are still in the JSON advice.
	_, advice := f.diagnosis(t)
	if advice.GrantID != f.g.Policy.GrantID || advice.JournalSHA != sha || len(advice.Commands) != 0 {
		t.Fatal("manual route lost its inputs", advice)
	}
	f.manualRoute(t)
	if f.state(t) != retired {
		t.Fatal("manual route did not complete", f.state(t))
	}
}

// Same end state as the three existing commands, which run the same checks.
func TestGuidedRecoveryEndsWhereTheManualRouteEnds(t *testing.T) {
	manual := guidedDenied(t)
	manual.addGrant(t)
	manual.manualRoute(t)
	auto := guidedDenied(t)
	auto.addGrant(t)
	if res := auto.run(t, "y\n", nil, nil, nil); res.err != nil {
		t.Fatal(res.err)
	}
	if manual.state(t) != auto.state(t) || auto.state(t) != retired {
		t.Fatal("different end state", manual.state(t), auto.state(t))
	}
	a, b := summaryJSON(t, manual.root), summaryJSON(t, auto.root)
	for _, key := range []string{"next_action", "stopped", "admission_blocked_by_history", "eligible_grants", "lock"} {
		if !reflect.DeepEqual(a[key], b[key]) {
			t.Fatal("status differs", key, a[key], b[key])
		}
	}
	states := func(f *guidedFixture) []string {
		var out []string
		for _, row := range summaryJSON(t, f.root)["grants"].([]any) {
			m := row.(map[string]any)
			out = append(out, m["authorization_state"].(string))
		}
		return out
	}
	if !reflect.DeepEqual(states(manual), states(auto)) || !reflect.DeepEqual(states(auto), []string{"ABANDONED_UNKNOWN", "ELIGIBLE"}) {
		t.Fatal("authorization states differ", states(manual), states(auto))
	}
}

func TestGuidedRecoveryWithoutAnotherGrant(t *testing.T) {
	f := guidedDenied(t)
	res := f.run(t, "y\n", nil, nil, nil)
	if res.err != nil {
		t.Fatal(res.err, res.out)
	}
	t.Logf("Synthetic recover (no other grant)\n%s", res.out)
	for _, want := range []string{"Task worktree: no changes found",
		"Resumes    nothing: no other grant is authorized, so the supervisor is not started",
		"Not started  no other grant is authorized"} {
		if !strings.Contains(res.out, want) {
			t.Fatalf("missing %q:\n%s", want, res.out)
		}
	}
	if strings.Contains(res.out, "4. start") || f.starts != 0 || f.state(t) != retired {
		t.Fatal("started with nothing to resume", f.starts, f.state(t))
	}
	// Recovery resolves the history, so an Owner can authorize or renew again.
	if report := summaryJSON(t, f.root); report["next_action"] != "ADD_OR_RENEW_GRANT" {
		t.Fatal("not ready for a new authorization", report["next_action"])
	}
}

// A missing worktree cannot show that nothing was left in it, so it is handled
// like one that cannot be verified: the Owner checks by hand, and neither
// `recover` nor `summary` offers the shortcut. The manual route is unchanged.
func TestGuidedRecoveryRefusesAMissingWorktree(t *testing.T) {
	f := guidedDenied(t)
	other := f.addGrant(t)
	if err := os.RemoveAll(f.work); err != nil {
		t.Fatal(err)
	}
	before := f.everything(t)

	diag, advice := f.diagnosis(t)
	if diag.Workspace.State != workspaceMissing {
		t.Fatal("the fixture did not produce a missing worktree", diag.Workspace.State)
	}
	if len(advice.Commands) != 0 || advice.GrantID != f.g.Policy.GrantID {
		t.Fatal("summary offers a command for a missing worktree", advice.Commands)
	}
	text := f.summary(t)
	for _, want := range []string{"Task worktree: missing. Retained changes cannot be inspected or preserved from here.", "Do not recreate it or rerun the task."} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary does not guide the manual check, missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"recover --state", "[y/N]"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("summary offers the shortcut (%q):\n%s", unwanted, text)
		}
	}
	if raw := summaryJSON(t, f.root)["recovery_advice"]; strings.Contains(fmt.Sprint(raw), "recover") && strings.Contains(fmt.Sprint(raw), "--state") {
		t.Fatal("JSON advice carries a recover command", raw)
	}

	res := f.run(t, "y\n", nil, nil, nil)
	if res.err == nil || !strings.Contains(res.err.Error(), "guided recovery is not offered: the task worktree is missing") ||
		!strings.Contains(res.err.Error(), "check it by hand first") || !strings.Contains(res.err.Error(), "nothing was changed") {
		t.Fatal("a missing worktree was not refused", res.err, res.out)
	}
	t.Logf("Synthetic refusal (worktree missing): %v\n%s", res.err, res.out)
	for _, want := range []string{"Task worktree: missing. Retained changes cannot be inspected or preserved from here.",
		"Do not recreate it or rerun the task.", "Guided recovery stops here, before anything changes. The manual steps stay available"} {
		if !strings.Contains(res.out, want) {
			t.Fatalf("missing %q:\n%s", want, res.out)
		}
	}
	if strings.Contains(res.out, "Proceed?") || strings.Contains(res.out, "This will, in order") || f.starts != 0 {
		t.Fatal("a missing worktree was offered or acted on", res.out)
	}
	requireNoSecrets(t, "refusal", res.out)
	f.requireUnchanged(t, before)
	if f.state(t) != untouched {
		t.Fatal("state moved", f.state(t))
	}
	if _, err := os.Lstat(f.work); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the worktree was recreated")
	}

	// The Owner's own steps are unchanged and reach the usual end state, and
	// the other grant resumes after them.
	f.manualRoute(t)
	if f.state(t) != retired {
		t.Fatal("manual route did not complete", f.state(t))
	}
	if g := f.grant(t, other.Policy.GrantID); !allowed(g.Dir, g.Policy) {
		t.Fatal("the other grant did not stay authorized")
	}
}

func TestGuidedRecoveryReportsAPartialFailureAndWhatToDoNext(t *testing.T) {
	fail := errors.New("injected failure")
	for _, tc := range []struct {
		step     string
		state    retirement
		done     string
		next     string
		followUp func(t *testing.T, f *guidedFixture)
	}{
		{"revoke", untouched, "Done       nothing", "run recover again: agent-dispatcher recover --state ",
			func(t *testing.T, f *guidedFixture) {
				if res := f.run(t, "y\n", nil, nil, nil); res.err != nil || f.state(t) != retired {
					t.Fatal("recover again did not finish", res.err)
				}
			}},
		{"retire", retirement{true, false, "HALTED", false, 0}, "Done       revoked the grant\n", "run recover again; it accepts a grant that is already revoked: agent-dispatcher recover --state ",
			func(t *testing.T, f *guidedFixture) {
				res := f.run(t, "y\n", nil, nil, nil)
				if res.err != nil || f.state(t) != retired || f.starts != 1 {
					t.Fatal("recover again did not finish", res.err, res.out)
				}
			}},
		{"recover", retirement{true, true, "HALTED", false, 0}, "Done       revoked the grant; retired its task as unknown\n", "review summary, then agent-dispatcher supervisor-recover --state ",
			func(t *testing.T, f *guidedFixture) {
				// The printed command is the existing explicit recovery.
				if err := recoverSupervisorMode(f.root, false, func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }); err != nil {
					t.Fatal(err)
				}
				if f.state(t) != retired {
					t.Fatal("explicit recovery did not complete", f.state(t))
				}
			}},
		{"start", retired, "Done       revoked the grant; retired its task as unknown; recovered the supervisor\n", "agent-dispatcher supervisor-start --state ",
			func(t *testing.T, f *guidedFixture) {
				i, grants, err := snapshotInventory(f.root)
				if err != nil || supervisorReady(f.root, i, grants) != nil {
					t.Fatal("the printed next step is not viable", err)
				}
			}},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := guidedDenied(t)
			f.addGrant(t)
			journalBefore, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json"))
			if err != nil {
				t.Fatal(err)
			}
			worktreeBefore := fileSnapshot(t, f.work)
			res := f.run(t, "y\n", nil, func(step string) error {
				if step == tc.step {
					return fail
				}
				return nil
			}, nil)
			if res.err == nil || !strings.Contains(res.err.Error(), "recovery incomplete: "+tc.step+" failed") {
				t.Fatalf("failure not reported: %v\n%s", res.err, res.out)
			}
			t.Logf("Synthetic partial failure at %s\n%s", tc.step, res.out)
			for _, want := range []string{"Recovery stopped part-way. Nothing was undone and nothing was retried.", tc.done,
				"Failed     " + tc.step + ": injected failure", "Next       " + tc.next} {
				if !strings.Contains(res.out, want) {
					t.Fatalf("missing %q:\n%s", want, res.out)
				}
			}
			if f.state(t) != tc.state {
				t.Fatalf("completed work not as reported: %+v", f.state(t))
			}
			requireNoSecrets(t, "failure report", res.out)
			// Whatever stopped, the original history and worktree are intact and
			// the denied task has not run again.
			if data, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json")); err != nil || !bytes.Equal(data, journalBefore) {
				t.Fatal("journal rewritten", err)
			}
			if !equalSnapshots(worktreeBefore, fileSnapshot(t, f.work)) || f.launches != 1 {
				t.Fatal("worktree changed or the task ran again")
			}
			startsBefore := f.starts
			tc.followUp(t, f)
			if tc.step == "revoke" || tc.step == "retire" {
				if f.starts != startsBefore+1 {
					t.Fatal("start not requested after the second run")
				}
			}
		})
	}
}

func TestGuidedRecoveryReportsAFailedStartAfterRecovery(t *testing.T) {
	f := guidedDenied(t)
	f.addGrant(t)
	res := f.run(t, "y\n", nil, nil, func() error { return errors.New("dedicated App session required") })
	if res.err == nil || f.state(t) != retired || f.starts != 1 {
		t.Fatal("a failed start undid or hid the recovery", res.err, f.state(t))
	}
	for _, want := range []string{"Done       revoked the grant; retired its task as unknown; recovered the supervisor\n",
		"Failed     start: dedicated App session required", "Next       agent-dispatcher supervisor-start --state " + f.root + " --detach"} {
		if !strings.Contains(res.out, want) {
			t.Fatalf("missing %q:\n%s", want, res.out)
		}
	}
	// The recovered, stopped-for-no-reason state is exactly what start accepts.
	if report := summaryJSON(t, f.root); report["next_action"] != "START_SUPERVISOR" {
		t.Fatal("next action after a failed start", report["next_action"])
	}
}

// Recovery by an Owner command clears the Owner STOP. The guided route never
// does, even when the STOP appears between the review and the recovery step.
func TestGuidedRecoveryNeverClearsAnOwnerStop(t *testing.T) {
	f := guidedDenied(t)
	f.addGrant(t)
	res := f.run(t, "y\n", nil, func(step string) error {
		if step == "recover" {
			return stopState(f.root)
		}
		return nil
	}, nil)
	if res.err == nil || !strings.Contains(res.out, "Failed     recover: owner STOP is set; guided recovery never clears it") {
		t.Fatal("recovery went on under a STOP", res.err, res.out)
	}
	want := retirement{true, true, "HALTED", true, 0}
	if f.state(t) != want || f.starts != 0 {
		t.Fatal("the STOP was cleared, or recovery wrote anyway", f.state(t))
	}

	// The unit seam: guided refuses before writing; the explicit command is unchanged.
	lock := func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }
	containerLock, err := lock()
	if err != nil {
		t.Fatal(err)
	}
	defer containerLock.Close()
	rootLock, err := lockState(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer rootLock.Close()
	if err := recoverSupervisorLocked(f.root, recoverGuided); err == nil || f.state(t) != want {
		t.Fatal("guided recovery wrote under a STOP", err)
	}
	if err := recoverSupervisorLocked(f.root, recoverExplicit); err != nil {
		t.Fatal(err)
	}
	if got := f.state(t); got.rootStop || got.phase != "EXITED" || got.audits != 1 {
		t.Fatal("explicit recovery changed", got)
	}
}

// The Owner can set the STOP at any moment after the review, so it is read again
// right before every step that changes state. A STOP that appears before a step
// stops that step and every later one, is never cleared, and the report lists
// exactly what had been done and what to run next.
func TestGuidedRecoveryStopsAtAnOwnerStopBeforeEachStep(t *testing.T) {
	const clearsOnlyByHand = "review why the Owner STOP was set; it was not cleared and recover refuses while it is set. "
	for _, tc := range []struct {
		step    string
		seen    []string
		state   retirement
		done    string
		next    string
		byHand  func(t *testing.T, f *guidedFixture)
		audited int
	}{
		{"revoke", []string{"revoke"}, retirement{false, false, "HALTED", true, 0}, "Done       nothing\n",
			clearsOnlyByHand + "Continue by hand: grant-revoke, grant-abandon, then supervisor-recover",
			func(t *testing.T, f *guidedFixture) { f.manualRoute(t) }, 1},
		{"retire", []string{"revoke", "retire"}, retirement{true, false, "HALTED", true, 0}, "Done       revoked the grant\n",
			clearsOnlyByHand + "The grant is already revoked; continue by hand: grant-abandon, then supervisor-recover",
			func(t *testing.T, f *guidedFixture) {
				lock := func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }
				sha, err := grantJournalDigest(f.grant(t, f.g.Policy.GrantID))
				if err != nil {
					t.Fatal(err)
				}
				if err := abandonGrantUsing(f.root, f.g.Policy.GrantID, sha, lock); err != nil {
					t.Fatal("grant-abandon", err)
				}
				if err := recoverSupervisorMode(f.root, false, lock); err != nil {
					t.Fatal("supervisor-recover", err)
				}
			}, 1},
		{"recover", []string{"revoke", "retire", "recover"}, retirement{true, true, "HALTED", true, 0},
			"Done       revoked the grant; retired its task as unknown\n",
			clearsOnlyByHand + "The task is already retired; agent-dispatcher supervisor-recover --state ",
			func(t *testing.T, f *guidedFixture) {
				if err := recoverSupervisorMode(f.root, false, func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }); err != nil {
					t.Fatal("supervisor-recover", err)
				}
			}, 1},
		{"start", []string{"revoke", "retire", "recover", "start"}, retirement{true, true, "EXITED", true, 1},
			"Done       revoked the grant; retired its task as unknown; recovered the supervisor\n",
			clearsOnlyByHand + "The recovery is done and supervisor-start is refused while the STOP is set; agent-dispatcher supervisor-recover --state ",
			func(t *testing.T, f *guidedFixture) {
				if err := recoverSupervisorMode(f.root, false, func() (*os.File, error) { return lockDispatcherAt(f.containerLock) }); err != nil {
					t.Fatal("supervisor-recover", err)
				}
			}, 2},
	} {
		t.Run(tc.step, func(t *testing.T) {
			f := guidedDenied(t)
			f.addGrant(t)
			journalBefore, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json"))
			if err != nil {
				t.Fatal(err)
			}
			worktreeBefore := fileSnapshot(t, f.work)
			var seen []string
			res := f.run(t, "y\n", nil, func(step string) error {
				seen = append(seen, step)
				if step == tc.step {
					return stopState(f.root)
				}
				return nil
			}, nil)
			if res.err == nil || !strings.Contains(res.err.Error(), "recovery incomplete: "+tc.step+" failed") {
				t.Fatalf("the STOP did not stop recovery: %v\n%s", res.err, res.out)
			}
			t.Logf("Synthetic Owner STOP before %s\n%s", tc.step, res.out)
			for _, want := range []string{"Recovery stopped part-way. Nothing was undone and nothing was retried.", tc.done,
				"Failed     " + tc.step + ": owner STOP is set; guided recovery never clears it",
				"Kept       the Owner STOP; it was not cleared, and this step and the ones after it did not run", "Next       " + tc.next} {
				if !strings.Contains(res.out, want) {
					t.Fatalf("missing %q:\n%s", want, res.out)
				}
			}
			if strings.Contains(res.out, "start was requested") {
				t.Fatalf("a start that never ran was reported as requested:\n%s", res.out)
			}
			// Nothing after the step was attempted, and the report is exactly what happened.
			if !reflect.DeepEqual(seen, tc.seen) || f.starts != 0 {
				t.Fatalf("a step ran after the STOP: %v starts=%d", seen, f.starts)
			}
			if f.state(t) != tc.state {
				t.Fatalf("completed work not as reported: %+v", f.state(t))
			}
			if info, err := os.Lstat(filepath.Join(f.root, "STOP")); err != nil || !info.Mode().IsRegular() {
				t.Fatal("the Owner STOP was cleared or replaced", err)
			}
			requireNoSecrets(t, "failure report", res.out)
			if data, err := os.ReadFile(filepath.Join(f.g.Dir, "journal.json")); err != nil || !bytes.Equal(data, journalBefore) {
				t.Fatal("journal rewritten", err)
			}
			if !equalSnapshots(worktreeBefore, fileSnapshot(t, f.work)) || f.launches != 1 {
				t.Fatal("worktree changed or the task ran again")
			}

			// Guided recovery stays refused while the STOP is set, changes nothing
			// and leaves the STOP in place.
			after := f.everything(t)
			again := f.run(t, "y\n", nil, nil, nil)
			if again.err == nil || strings.Contains(again.out, "Proceed?") || f.starts != 0 || f.state(t) != tc.state {
				t.Fatal("recover went on under the STOP", again.err, again.out)
			}
			f.requireUnchanged(t, after)

			// What the report names works, and only that explicit command clears the STOP.
			tc.byHand(t, f)
			got := f.state(t)
			if !got.grantStop || !got.abandoned || got.phase != "EXITED" || got.rootStop || got.audits != tc.audited {
				t.Fatal("the printed next step did not complete the recovery", got)
			}
		})
	}
}

// A requested start that fails while a STOP is present was attempted: the report
// neither says it did not run nor blames the STOP, and does not offer the start
// command, which would be refused.
func TestGuidedRecoveryReportsAFailedStartRequestUnderAnOwnerStop(t *testing.T) {
	f := guidedDenied(t)
	f.addGrant(t)
	res := f.run(t, "y\n", nil, nil, func() error {
		if err := stopState(f.root); err != nil {
			t.Fatal(err)
		}
		return errors.New("supervisor not initialized or stopped")
	})
	if res.err == nil || !strings.Contains(res.err.Error(), "recovery incomplete: start failed") || f.starts != 1 {
		t.Fatal("the failed start was not reported", res.err, res.out)
	}
	for _, want := range []string{"Done       revoked the grant; retired its task as unknown; recovered the supervisor\n",
		"Failed     start: supervisor not initialized or stopped\n",
		"Kept       the Owner STOP; it was not cleared. The start was requested; its success is not confirmed\n",
		"Next       review why the Owner STOP was set"} {
		if !strings.Contains(res.out, want) {
			t.Fatalf("missing %q:\n%s", want, res.out)
		}
	}
	if strings.Contains(res.out, "Next       agent-dispatcher supervisor-start") {
		t.Fatal("offered a start the STOP would refuse", res.out)
	}
	if got := f.state(t); got != (retirement{true, true, "EXITED", true, 1}) {
		t.Fatal("the recovery or the STOP changed", got)
	}
	for _, not := range []string{"did not run", "Failed     start: owner STOP"} {
		if strings.Contains(res.out, not) {
			t.Fatalf("unexpected %q:\n%s", not, res.out)
		}
	}
}

func TestGuidedRecoveryCommandChecksTheTerminalAndArguments(t *testing.T) {
	f := guidedDenied(t)
	before := f.everything(t)
	// Neither input nor output is a terminal under test: a pipe cannot approve.
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		for _, c := range []*os.File{inR, inW, outR, outW} {
			c.Close()
		}
	}()
	if _, err := inW.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"recover", "--state", f.root}, {"recover"}} {
		t.Setenv("AGENT_DISPATCHER_STATE_ROOT", f.root)
		if err := cli(args); err == nil || !strings.Contains(err.Error(), "recover needs terminal input and output so that the Owner answers it") {
			t.Fatal("piped input approved a recovery", args, err)
		}
	}
	f.requireUnchanged(t, before)
	for _, args := range [][]string{{"--state", ""}, {"extra"}, {"--unknown"}, {"--state", f.root, "extra"}} {
		if err := recoverCLI(args); err == nil {
			t.Fatal("invalid arguments accepted", args)
		}
	}
	os.Stdout = oldOut
	if err := cli([]string{"recover", "--help"}); err != nil {
		t.Fatal("help failed", err)
	}
	os.Stdout = outW
	f.requireUnchanged(t, before)
	if err := cli(nil); err == nil || !strings.Contains(err.Error(), "recover [--state ABS]") {
		t.Fatal("usage does not mention recover", err)
	}
}

func TestGuidedRecoveryAnswerIsStrict(t *testing.T) {
	for answer, want := range map[string]bool{"y": true, "Y": true, "yes": true, "YES": true, " y ": true, "yes\r": true,
		"": false, "n": false, "no": false, "ye": false, "yy": false, "yes!": false, "1": false, "true": false} {
		if affirmative(answer) != want {
			t.Fatalf("%q: want %v", answer, want)
		}
	}
}

func TestDeniedExecutionIsOnlyASingleDenialAtExecute(t *testing.T) {
	denial := Record{TaskID: taskID, State: "UNCERTAIN", Outcome: "PERMISSION_DENIED", Failure: &TaskFailure{Stage: "EXECUTE", Reason: "PERMISSION_DENIED"}}
	grant := func(status *StatusBinding, records ...Record) retainedGrant {
		j := &Journal{Records: map[string]Record{}, Status: status}
		for _, r := range records {
			j.Records[r.TaskID] = r
		}
		return retainedGrant{Journal: j}
	}
	published := Record{TaskID: "6b90c027-ea3c-4b82-96d7-121220260050", State: "PUBLISHED", Outcome: "GOAL_CLI_OK"}
	other := denial
	other.TaskID = "6b90c027-ea3c-4b82-96d7-121220260051"
	for _, tc := range []struct {
		name string
		g    retainedGrant
		want bool
	}{
		{"the denial", grant(nil, denial), true},
		{"after published work", grant(nil, published, denial), true},
		{"with a resolved status", grant(&StatusBinding{CommentID: 9}, denial), true},
		{"with an unresolved status intent", grant(&StatusBinding{Intent: true}, denial), false},
		{"two unresolved records", grant(nil, denial, other), false},
		{"only published work", grant(nil, published), false},
		{"no record", grant(nil), false},
	} {
		if _, ok := deniedExecution(tc.g); ok != tc.want {
			t.Fatalf("%s: got %v", tc.name, ok)
		}
	}
}
