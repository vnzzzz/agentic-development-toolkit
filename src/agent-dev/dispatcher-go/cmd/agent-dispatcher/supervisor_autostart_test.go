package main

import (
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
	i, _, err := snapshotInventory(root)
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
	if err := ensureSupervisorState(root, "/another/workspace", start); err == nil || starts != 0 {
		t.Fatal("other checkout accepted")
	}
	if err := ensureSupervisorState(root, p.Workspace, start); err != nil || starts != 1 {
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
	if err := ensureSupervisorState(root, p.Workspace, start); err != nil || starts != 1 {
		t.Fatal("reattach attempted second launch", err)
	}
	lock.Close()
	if err := ensureSupervisorState(root, p.Workspace, start); err == nil || starts != 1 {
		t.Fatal("stale ACTIVE automatically restarted")
	}
	lifecycle.Phase, lifecycle.EndedAt = "EXITED", time.Now().UTC()
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start); err != nil || starts != 2 {
		t.Fatal("clean restart with retired grants failed", err)
	}
	if err := stopState(root); err != nil {
		t.Fatal(err)
	}
	if err := ensureSupervisorState(root, p.Workspace, start); err != nil || starts != 2 {
		t.Fatal("owner STOP ignored", err)
	}
	if _, err := os.Stat(filepath.Join(root, "STOP")); err != nil {
		t.Fatal("owner STOP removed")
	}
}
