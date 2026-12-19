package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

type boundedBuffer struct {
	mu     sync.Mutex
	b      bytes.Buffer
	max    int
	cancel context.CancelFunc
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) > b.max-b.b.Len() {
		b.cancel()
		return 0, errors.New("output limit")
	}
	return b.b.Write(p)
}

func runCommand(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, args ...string) ([]byte, error) {
	return runCommandWithNotice(parent, timeout, limit, dir, env, input, path, nil, args...)
}

func runCommandWithNotice(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, onNotice func(), args ...string) ([]byte, error) {
	data, code, err := runCommandExitWithNotice(parent, timeout, limit, dir, env, input, path, onNotice, args...)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, errors.New("command failed, timed out or stopped")
	}
	return data, nil
}

// Observe only a fixed wrapper diagnostic, without retaining raw stderr.
const revocationNotice = "AGENT_GITHUB_TOKEN_REVOCATION_UNCONFIRMED"

type revocationNoticeWriter struct {
	out      io.Writer
	onNotice func()
	tail     string
	seen     bool
}

func (w *revocationNoticeWriter) Write(p []byte) (int, error) {
	if !w.seen {
		marker := "\n" + revocationNotice + "\n"
		data := w.tail + string(p)
		if strings.Contains(data, marker) {
			w.seen = true
			_, _ = fmt.Fprintln(w.out, revocationNotice)
			if w.onNotice != nil {
				w.onNotice()
			}
		}
		if len(data) >= len(marker) {
			data = data[len(data)-len(marker)+1:]
		}
		w.tail = data
	}
	return len(p), nil
}

var errCommandStart = errors.New("command start failed")

// A normal nonzero exit is evidence, not an ambiguous timeout or signal.
func runCommandExit(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, args ...string) ([]byte, int, error) {
	return runCommandExitWithNotice(parent, timeout, limit, dir, env, input, path, nil, args...)
}

func runCommandExitWithNotice(parent context.Context, timeout time.Duration, limit int, dir string, env []string, input []byte, path string, onNotice func(), args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	out := &boundedBuffer{max: limit, cancel: cancel}
	// Own the pipe and observe EOF independently of Cmd.Wait. In particular,
	// a nonzero process exit must not mask an incomplete stdout copy.
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, -1, errors.New("stdout pipe unavailable")
	}
	defer reader.Close()
	defer writer.Close()
	cmd.Stdout = writer
	// Never capture or print raw stderr containing potentially sensitive CLI data.
	// The trusted transport wrappers may emit one fixed advisory diagnostic.
	if path == ghPath || path == appGit {
		cmd.Stderr = &revocationNoticeWriter{out: os.Stderr, onNotice: onNotice, tail: "\n"}
	}
	if err := cmd.Start(); err != nil {
		return nil, -1, errCommandStart
	}
	_ = writer.Close()
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, reader)
		if err != nil {
			cancel()
		}
		copied <- err
	}()
	err = cmd.Wait()
	abortCopy := func() {
		_ = reader.Close()
		<-copied
	}
	if e := syscall.Kill(-cmd.Process.Pid, 0); !errors.Is(e, syscall.ESRCH) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		abortCopy()
		return nil, -1, errors.New("residual or unknown process group")
	}
	// Detached descendants can keep the pipe open even after the group has
	// gone. Do not claim complete output or wait indefinitely for them.
	timer := time.NewTimer(cmd.WaitDelay)
	defer timer.Stop()
	select {
	case copyErr := <-copied:
		if copyErr != nil {
			return nil, -1, errors.New("stdout collection incomplete")
		}
	case <-timer.C:
		abortCopy()
		return nil, -1, errors.New("stdout collection incomplete")
	case <-ctx.Done():
		abortCopy()
		return nil, -1, errors.New("command timed out or stopped")
	}
	if ctx.Err() != nil {
		return nil, -1, errors.New("command timed out or stopped")
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 {
			return nil, -1, errors.New("command execution uncertain")
		}
		return out.b.Bytes(), exit.ExitCode(), nil
	}
	return out.b.Bytes(), 0, nil
}

func agentEnv() []string {
	var env []string
	for _, key := range []string{"HOME", "PATH", "CLAUDE_CONFIG_DIR", "LANG", "LC_ALL", "USER", "LOGNAME", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_AUTOUPDATER"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
