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
const startupCleanupGrace = 20 * time.Second

// No daemon PID is used as authority. The existing journal lock governs
// execution, and STOP is the only operator cancellation mechanism.
type daemonLifecycle struct {
	PolicySHA    string                `json:"policy_sha256"`
	Phase        string                `json:"phase"`
	StartedAt    time.Time             `json:"started_at"`
	EndedAt      time.Time             `json:"ended_at"`
	Transport    *transportSummary     `json:"transport,omitempty"`
	FinalStatus  string                `json:"final_status,omitempty"`
	ReadRecovery *readRecoveryEvidence `json:"read_recovery,omitempty"`
	HaltCause    *haltCause            `json:"halt_cause,omitempty"`

	DispatcherResources *resourceEvidence `json:"dispatcher_resources,omitempty"`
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
	if state.ReadRecovery != nil && (state.Phase != "ACTIVE" ||
		state.ReadRecovery.ConsecutiveTimeouts < 1 || state.ReadRecovery.RetryAfter.IsZero()) {
		return nil, errors.New("invalid read recovery diagnostics")
	}
	// Older lifecycles have no halt cause; a recorded cause belongs to HALTED only.
	if state.HaltCause != nil && (state.Phase != "HALTED" || !validHaltCause(state.HaltCause)) {
		return nil, errors.New("invalid halt cause diagnostics")
	}
	if !validTransportSummary(state.Transport) || !validResourceEvidence(state.DispatcherResources) {
		return nil, errors.New("invalid transport diagnostics")
	}
	switch state.FinalStatus {
	case "", "NOT_ATTEMPTED", "DISABLED", "CONFIRMED", "FAILED":
	default:
		return nil, errors.New("invalid final status diagnostics")
	}
	terminal := state.Phase == "EXITED" || state.Phase == "HALTED"
	if terminal == state.EndedAt.IsZero() || (!state.EndedAt.IsZero() && state.EndedAt.Before(state.StartedAt)) {
		return nil, errors.New("invalid detached lifecycle timestamps")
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

// All Dispatcher processes of the same effective UID in a normal Linux
// container share a fixed lock directory, independent of workspace and
// state path. Do not use a caller-controlled TMPDIR or remove this lock.
func lockDispatcherAt(dir string) (*os.File, error) {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, errors.New("dispatcher container lock directory unavailable")
	}
	if err := canonicalDir(dir); err != nil {
		return nil, err
	}
	if err := writeNew(filepath.Join(dir, "lock"), nil); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, errors.New("dispatcher container lock unavailable")
	}
	return lockState(dir)
}

func dispatcherLockDir() string {
	return filepath.Join("/tmp", "agent-dispatcher-"+decimal(int64(os.Geteuid())))
}

func lockDispatcher() (*os.File, error) {
	return lockDispatcherAt(dispatcherLockDir())
}

// Probe the existing lock only; inspect never initializes a lock directory.
func inspectContainerLock() string {
	lock, err := lockState(dispatcherLockDir())
	if err != nil {
		return "locked_or_unavailable"
	}
	defer lock.Close()
	return "idle"
}

func checkDetachedSession(dir string, p Policy, j *Journal, wait time.Duration) error {
	if !sessionMode(p) || p.MaxTasks <= 0 || wait <= 0 || wait > 24*time.Hour {
		return errors.New("detached start requires bounded worktree session and positive wait")
	}
	if !allowed(dir, p) || taskLimitReached(p, j) {
		return errors.New("detached session stopped, expired or exhausted")
	}
	lifecycle, err := readLifecycle(dir, j.PolicySHA)
	if err != nil {
		return err
	}
	if lifecycle != nil && lifecycle.Phase != "EXITED" {
		return errors.New("previous detached lifecycle not clean; owner review required")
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
	ackResult chan error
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

// Start reading before any network preflight. If the initiating process
// disappears or closes its pipe without acknowledging, cancel the session
// context so runCommand can terminate and reap its own process groups.
func (h *startupHandshake) watch(ctx context.Context, cancel context.CancelFunc) {
	h.ackResult = make(chan error, 1)
	go func() {
		stop := context.AfterFunc(ctx, func() { _ = h.ack.Close() })
		defer stop()
		var ack [1]byte
		_, err := io.ReadFull(h.ack, ack[:])
		if err != nil || ack[0] != 'A' {
			cancel()
			h.ackResult <- errors.New("detached startup not acknowledged")
			return
		}
		h.ackResult <- nil
	}()
}

// No task may begin before authenticated readiness and acknowledgement.
func (h *startupHandshake) confirm(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startupLimit)
	defer cancel()
	if h.ackResult == nil {
		h.watch(ctx, cancel)
	}
	deadline, _ := ctx.Deadline()
	if err := h.ready.SetWriteDeadline(deadline); err != nil {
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
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-h.ackResult:
		if err != nil {
			return err
		}
		return ctx.Err()
	}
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
		// EOF cancels Go preflight; SIGTERM also reaches the initial shell
		// wrapper. Give the dispatcher time to clean its own command groups.
		_ = ackW.Close()
		return abortDetachedStartup(cmd)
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

// Called only before any acknowledgement was attempted. Do not immediately
// SIGKILL the context watcher that owns separate preflight process groups.
func abortDetachedStartup(cmd *exec.Cmd) error {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(startupCleanupGrace)
	defer timer.Stop()
	select {
	case <-done:
		return errors.New("detached readiness not confirmed; inspect state")
	case <-timer.C:
	}
	// A process ignoring graceful cancellation is not a clean startup failure.
	// Kill only the newly spawned launch group; separately detached descendants
	// cannot be guaranteed contained. Never claim successful cleanup.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return errors.New("detached startup cleanup uncertain; owner inspection required")
}
