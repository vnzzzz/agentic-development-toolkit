package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAutostartOptIn(t *testing.T) {
	t.Setenv("AGENT_DISPATCHER_AUTOSTART", "")
	t.Setenv("AGENT_DISPATCHER_STATE_ROOT", "/not/a/mount/supervisor")
	if configuredAutostartRoot() != "" {
		t.Fatal("disabled autostart inspected a configured root")
	}
	t.Setenv("AGENT_DISPATCHER_AUTOSTART", "1")
	if configuredAutostartRoot() != "/not/a/mount/supervisor" {
		t.Fatal("explicit root ignored")
	}
	t.Setenv("AGENT_DISPATCHER_STATE_ROOT", "")
	if configuredAutostartRoot() != defaultSupervisorRoot {
		t.Fatal("default root mismatch")
	}
}

func TestAutostartLifecycleDecisions(t *testing.T) {
	root, p, id, _ := grantFixture(t)
	lockDir := filepath.Join(t.TempDir(), "container-lock")
	lockContainer := func() (*os.File, error) { return lockDispatcherAt(lockDir) }
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := grantJournalDigest(grants[0])
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	start := func(got string, detach bool) error {
		if got != root || !detach {
			t.Fatal("wrong startup parameters")
		}
		lock, err := lockState(root)
		if err != nil {
			t.Fatal("startup lock still held", err)
		}
		lock.Close()
		starts++
		return nil
	}
	if err := ensureSupervisorState(root, "/another/workspace", start, lockContainer); err == nil || starts != 0 {
		t.Fatal("other checkout accepted")
	}
	if err := ensureSupervisorState(root, p.Workspace, start, lockContainer); err != nil || starts != 1 {
		t.Fatal("initial start failed", err)
	}
	lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC()}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	lock, err := lockState(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start, lockContainer); err != nil || starts != 1 {
		t.Fatal("reattach attempted second launch", err)
	}
	lock.Close()
	containerLock, err := lockContainer()
	if err != nil {
		t.Fatal(err)
	}
	err = ensureSupervisorState(root, p.Workspace, start, lockContainer)
	containerLock.Close()
	if err == nil || starts != 1 {
		t.Fatal("stale recovery bypassed container lock", err)
	}
	blocked, err := readLifecycle(root, i.Identity)
	if err != nil || blocked == nil || blocked.Phase != "ACTIVE" {
		t.Fatal("contended recovery modified lifecycle", err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start, lockContainer); err != nil || starts != 2 {
		t.Fatal("resolved stale ACTIVE did not restart", err)
	}
	recovered, err := readLifecycle(root, i.Identity)
	if err != nil || recovered == nil || recovered.Phase != "EXITED" {
		t.Fatal("recovery did not prepare clean startup", err)
	}
	audits, err := filepath.Glob(filepath.Join(root, "recovery-*.json"))
	if err != nil || len(audits) != 1 {
		t.Fatal("missing recovery audit", err)
	}
	data, err := os.ReadFile(audits[0])
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Previous  daemonLifecycle `json:"previous"`
		Automatic bool            `json:"automatic"`
		Stopped   bool            `json:"stopped"`
	}
	if err := json.Unmarshal(data, &audit); err != nil || !audit.Automatic || audit.Stopped || audit.Previous.Phase != "ACTIVE" || !audit.Previous.StartedAt.Equal(lifecycle.StartedAt) {
		t.Fatal("incorrect recovery audit", err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	after, err := grantJournalDigest(grants[0])
	if err != nil || after != before {
		t.Fatal("automatic recovery changed grant journal", err)
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start, lockContainer); err != nil || starts != 3 {
		t.Fatal("clean restart with retired grants failed", err)
	}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	if err := stopState(root); err != nil {
		t.Fatal(err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start, lockContainer); err != nil || starts != 3 {
		t.Fatal("owner STOP ignored", err)
	}
	if _, err := os.Stat(filepath.Join(root, "STOP")); err != nil {
		t.Fatal("owner STOP removed")
	}
}

func TestAutostartDoesNotRecoverUnresolvedOrOtherLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name       string
		phase      string
		unresolved bool
	}{
		{name: "starting", phase: "STARTING"},
		{name: "halted", phase: "HALTED"},
		{name: "reserved", phase: "ACTIVE", unresolved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, p, _, _ := grantFixture(t)
			lockDir := filepath.Join(t.TempDir(), "container-lock")
			lockContainer := func() (*os.File, error) { return lockDispatcherAt(lockDir) }
			i, grants, err := snapshotInventory(root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unresolved {
				g := grants[0]
				r := Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "RESERVED"}
				if err := transition(g.Dir, g.Journal, r); err != nil {
					t.Fatal(err)
				}
			}
			lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: tc.phase, StartedAt: time.Now().UTC()}
			if tc.phase == "HALTED" {
				lifecycle.EndedAt = time.Now().UTC()
			}
			if err := saveLifecycle(root, lifecycle); err != nil {
				t.Fatal(err)
			}
			if err := ensureSupervisorState(root, p.Workspace, func(string, bool) error {
				t.Fatal("blocked lifecycle started")
				return nil
			}, lockContainer); err == nil {
				t.Fatal("blocked lifecycle recovered")
			}
			got, err := readLifecycle(root, i.Identity)
			if err != nil || got == nil || got.Phase != tc.phase {
				t.Fatal("blocked lifecycle modified", err)
			}
			audits, err := filepath.Glob(filepath.Join(root, "recovery-*.json"))
			if err != nil || len(audits) != 0 {
				t.Fatal("blocked lifecycle created recovery audit", err)
			}
		})
	}
}
