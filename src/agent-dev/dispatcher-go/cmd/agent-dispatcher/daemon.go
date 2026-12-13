package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const startupLimit = 90 * time.Second

// No daemon PID is used as authority. The existing journal lock governs
// execution, and STOP is the only operator cancellation mechanism.
type daemonLifecycle struct {
	PolicySHA string    `json:"policy_sha256"`
	Phase     string    `json:"phase"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

func readLifecycle(dir, policySHA string) (*daemonLifecycle, error) {
	path := filepath.Join(dir, "daemon.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	data, err := readPrivate(path, 4096)
	if err != nil {
		return nil, err
	}
	var state daemonLifecycle
	if err := decodeStrict(data, &state); err != nil || state.PolicySHA != policySHA ||
		state.StartedAt.IsZero() ||
		(state.Phase != "STARTING" && state.Phase != "ACTIVE" && state.Phase != "EXITED" && state.Phase != "HALTED") {
		return nil, errors.New("invalid detached lifecycle")
	}
	return &state, nil
}

// Only the child holding the journal lock writes the lifecycle snapshot.
func saveLifecycle(dir string, state daemonLifecycle) error {
	path := filepath.Join(dir, "daemon.json")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err := privateInfo(path, 0600, false); err != nil {
			return err
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".daemon-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func checkDetachedSession(dir string, p Policy, j *Journal, wait time.Duration) error {
	if !sessionMode(p) || p.MaxTasks <= 0 || wait <= 0 || wait > 24*time.Hour {
		return errors.New("detached start requires bounded worktree session and positive wait")
	}
	if !allowed(dir, p) || taskLimitReached(p, j) {
		return errors.New("detached session stopped, expired or exhausted")
	}
	for _, r := range j.Records {
		if r.State != "PUBLISHED" {
			return errors.New("unresolved work; foreground owner review required")
		}
	}
	return nil
}

type startupHandshake struct {
	ready     *os.File
	ack       *os.File
	startedAt time.Time
}

func (h *startupHandshake) close() {
	_ = h.ready.Close()
	_ = h.ack.Close()
}

func inheritedHandshake() (*startupHandshake, error) {
	// ExtraFiles descriptors may have been switched to blocking mode by exec.
	// Mark them nonblocking before NewFile so pipe deadlines are supported.
	for _, fd := range []int{3, 4} {
		if err := syscall.SetNonblock(fd, true); err != nil {
			return nil, errors.New("missing detached startup pipes")
		}
		syscall.CloseOnExec(fd)
	}
	h := &startupHandshake{ready: os.NewFile(3, "ready"), ack: os.NewFile(4, "ack")}
	for _, f := range []*os.File{h.ready, h.ack} {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			h.close()
			return nil, errors.New("missing detached startup pipes")
		}
	}
	return h, nil
}

// No task may begin before the initiating operator acknowledges authenticated
// readiness. EOF, expiry, stop or cancellation aborts before task admission.
func (h *startupHandshake) confirm(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startupLimit)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := h.ready.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := h.ack.SetReadDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, h.close)
	defer stop()
	defer h.close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := h.ready.Write([]byte{'R'}); err != nil {
		return errors.New("detached readiness unavailable")
	}
	var ack [1]byte
	if _, err := io.ReadFull(h.ack, ack[:]); err != nil || ack[0] != 'A' || ctx.Err() != nil {
		return errors.New("detached startup not acknowledged")
	}
	return nil
}

func startDetached(dir string, wait time.Duration) error {
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if err := checkDetachedSession(dir, p, j, wait); err != nil {
		return err
	}
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	lock.Close()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	wrapper := "/usr/local/bin/agent-github-auth"
	cmd := exec.Command(wrapper, "dispatcher", "--", executable, "run", "--state", dir, "--wait", wait.String(), "--detached-child")
	cmd.Dir = p.Workspace
	// Do not retain terminal handles, or capture wrapper/worker output in an
	// unbounded log. The private lifecycle and journal carry metadata only.
	if err := launchDetached(cmd, min(startupLimit, time.Until(p.Expires))); err != nil {
		return err
	}
	fmt.Println("DETACHED_START_ACCEPTED; inspect state for current status")
	return nil
}

func launchDetached(cmd *exec.Cmd, timeout time.Duration) error {
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer readyR.Close()
	defer readyW.Close()
	ackR, ackW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ackR.Close()
	defer ackW.Close()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{readyW, ackR}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	deadline := time.Now().Add(timeout)
	if err := readyR.SetReadDeadline(deadline); err != nil {
		return err
	}
	if err := ackW.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if timeout <= 0 {
		return errors.New("detached startup expired")
	}
	if err := cmd.Start(); err != nil {
		return errors.New("detached process start failed")
	}
	_ = readyW.Close()
	_ = ackR.Close()
	var ready [1]byte
	if _, err := io.ReadFull(readyR, ready[:]); err != nil || ready[0] != 'R' || !time.Now().Before(deadline) {
		// Never acknowledge a failed/expired startup. The child cannot admit
		// tasks; terminate only the process group created by this launch.
		_ = ackW.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return errors.New("detached readiness not confirmed; inspect state")
	}
	if _, err := ackW.Write([]byte{'A'}); err != nil {
		_ = ackW.Close()
		_ = cmd.Process.Release()
		return errors.New("detached acknowledgement uncertain; inspect state")
	}
	_ = ackW.Close()
	// Acknowledge once, then relinquish this exact child handle. The
	// dispatcher itself remains the sole long-running process, not a
	// supervisor; the container init must reap orphaned children.
	if err := cmd.Process.Release(); err != nil {
		return errors.New("detached start accepted; handle release uncertain; inspect state")
	}
	return nil
}
