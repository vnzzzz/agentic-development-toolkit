package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
