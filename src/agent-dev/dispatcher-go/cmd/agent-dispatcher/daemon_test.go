package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestDetachedPolicyAndLifecycle(t *testing.T) {
	old, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	dir := old + "-daemon"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDetachedSession(dir, p, j, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []time.Duration{0, -time.Second, 25 * time.Hour} {
		if checkDetachedSession(dir, p, j, wait) == nil {
			t.Fatal("unbounded wait accepted")
		}
	}
	p.ApprovedHeads = nil
	if checkDetachedSession(dir, p, j, time.Minute) == nil {
		t.Fatal("legacy fixed-workspace session accepted")
	}
	p.ApprovedHeads = []string{head}
	j.Records[taskID] = Record{State: "RESERVED"}
	if checkDetachedSession(dir, p, j, time.Minute) == nil {
		t.Fatal("unresolved execution accepted")
	}
	delete(j.Records, taskID)
	state := daemonLifecycle{PolicySHA: j.PolicySHA, Phase: "ACTIVE", StartedAt: time.Now().UTC()}
	if err := saveLifecycle(dir, state); err != nil {
		t.Fatal(err)
	}
	got, err := readLifecycle(dir, j.PolicySHA)
	if err != nil || got.Phase != "ACTIVE" {
		t.Fatal(got, err)
	}
	if _, err := readLifecycle(dir, "wrong"); err == nil {
		t.Fatal("wrong policy accepted")
	}
	if err := stopState(dir); err != nil {
		t.Fatal(err)
	}
	if checkDetachedSession(dir, p, j, time.Minute) == nil {
		t.Fatal("stopped session accepted")
	}
}

func TestDetachedHandshakeRequiresAck(t *testing.T) {
	for _, ack := range []bool{false, true} {
		t.Run(strconvBool(ack), func(t *testing.T) {
			readyR, readyW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer readyR.Close()
			ackR, ackW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			h := &startupHandshake{ready: readyW, ack: ackR}
			done := make(chan error, 1)
			go func() { done <- h.confirm(context.Background()) }()
			var b [1]byte
			if _, err := readyR.Read(b[:]); err != nil || b[0] != 'R' {
				t.Fatal("missing readiness", err)
			}
			if ack {
				if _, err := ackW.Write([]byte{'A'}); err != nil {
					t.Fatal(err)
				}
			}
			_ = ackW.Close()
			if err := <-done; (err == nil) != ack {
				t.Fatal("unexpected acknowledgement result", err)
			}
		})
	}
}

func TestDetachedChildHelper(t *testing.T) {
	path := os.Getenv("DISPATCHER_TEST_CHILD")
	if path == "" {
		return
	}
	h, err := inheritedHandshake()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.confirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	// This happens after the launcher relinquishes the process handle.
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(path, []byte("acknowledged"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDetachedProcessLaunch(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "proof")
	cmd := exec.Command(executable, "-test.run=^TestDetachedChildHelper$")
	cmd.Env = append(os.Environ(), "DISPATCHER_TEST_CHILD="+path)
	if err := launchDetached(cmd, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && string(b) == "acknowledged" {
			return
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("detached child did not receive acknowledgement")
}

func TestDetachedFailureBeforeReadiness(t *testing.T) {
	for _, command := range []string{"exit 7", "sleep 5"} {
		cmd := exec.Command("/bin/sh", "-c", command)
		if err := launchDetached(cmd, 100*time.Millisecond); err == nil {
			t.Fatal("unverified start accepted")
		}
	}
}

func TestDetachedPreflightChildHelper(t *testing.T) {
	root := os.Getenv("DISPATCHER_TEST_PREFLIGHT")
	if root == "" {
		return
	}
	h, err := inheritedHandshake()
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h.watch(ctx, cancel)
	// runCommand creates its own process group; it must be cancelled by
	// the dispatcher, not merely by signalling the launcher's group.
	_, err = runCommand(ctx, 10*time.Second, 1024, root, os.Environ(), nil,
		"/bin/sh", "-c", "echo started > started; sleep 3; echo survived > survived")
	if err == nil || ctx.Err() == nil {
		t.Fatal("preflight did not cancel", err)
	}
	if err := os.WriteFile(filepath.Join(root, "cancelled"), []byte("yes"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDetachedStartupTimeoutCancelsOwnedPreflight(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cmd := exec.Command(executable, "-test.run=^TestDetachedPreflightChildHelper$")
	cmd.Env = append(os.Environ(), "DISPATCHER_TEST_PREFLIGHT="+root)
	if err := launchDetached(cmd, time.Second); err == nil {
		t.Fatal("unverified start accepted")
	}
	for _, file := range []string{"started", "cancelled"} {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Fatal("missing preflight proof", file, err)
		}
	}
	// Give a leaked command group time to write its sentinel.
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(root, "survived")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight command survived", err)
	}
}

func TestLauncherEOFBeforeReadinessCancels(t *testing.T) {
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyR.Close()
	ackR, ackW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	h := &startupHandshake{ready: readyW, ack: ackR}
	defer h.close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.watch(ctx, cancel)
	_ = ackW.Close()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("launcher EOF did not cancel preflight")
	}
	if err := <-h.ackResult; err == nil {
		t.Fatal("EOF accepted as acknowledgement")
	}
}
