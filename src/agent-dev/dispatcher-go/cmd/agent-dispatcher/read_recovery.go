package main

import (
	"context"
	"errors"
	"time"
)

// Only an explicitly classified GET deadline is eligible for extended
// recovery. CLI exit, invalid response and uncertain processes do not prove
// the same condition. Never map a mutation failure to this sentinel.
var errSupervisorReadUnavailable = errors.New("supervisor GET deadline; admission paused")
var errFinalStatusReadUnavailable = errors.New("final status GET deadline; update not attempted")

type readRecoveryEvidence struct {
	ConsecutiveTimeouts int       `json:"consecutive_timeouts"`
	RetryAfter          time.Time `json:"retry_after"`
}

func isGETDeadline(err error) bool {
	var f *transportFailure
	return errors.As(err, &f) && f.Method == "GET" && f.Reason == "DEADLINE"
}

// Bounded exponential delay, with small jitter, independent of task and
// grant lifetimes. The caller must still reload every authorization gate.
func supervisorReadDelay(streak, jitter int) time.Duration {
	delay := (30 << min(max(streak-1, 0), 4)) + min(max(jitter, 0), 5)
	return time.Duration(min(delay, 300)) * time.Second
}

// Why a managed supervisor halted, in fixed codes only. It is derived from
// the error that ended the run, not from the latest transport failure, which
// may have been recovered by an earlier retry. Never store error text.
type haltCause struct {
	Stage       string `json:"stage"`
	Reason      string `json:"reason"`
	Method      string `json:"method,omitempty"`
	ExitCode    int    `json:"exit_code,omitempty"`
	StatusPhase string `json:"status_phase,omitempty"`
}

// haltError keeps the original sentinel for errors.Is and exposes the
// original message unchanged; only the fixed cause is persisted.
type haltError struct {
	cause haltCause
	err   error
}

func (e *haltError) Error() string { return e.err.Error() }
func (e *haltError) Unwrap() error { return e.err }

func haltReason(observed error) string {
	var f *transportFailure
	var scan scanFailure
	switch {
	case observed == nil:
		return "UNKNOWN"
	case errors.As(observed, &f):
		return f.Reason
	case errors.Is(observed, context.DeadlineExceeded):
		return "DEADLINE"
	case errors.Is(observed, context.Canceled), errors.Is(observed, errStopped):
		return "STOPPED"
	case errors.As(observed, &scan) && validScanReason(string(scan)):
		return string(scan)
	}
	return "FAILED"
}

func newHaltCause(stage, phase string, observed error) haltCause {
	c := haltCause{Stage: stage, Reason: haltReason(observed), StatusPhase: phase}
	var f *transportFailure
	if errors.As(observed, &f) {
		c.Method, c.ExitCode = f.Method, f.ExitCode
	}
	return c
}

// Attach the stage at which observed failed to err. An error already carrying
// a stage keeps it, so outer callers and shutdown never replace the cause.
func stageFailure(stage string, observed, err error) error {
	var prior *haltError
	if err == nil || errors.As(err, &prior) {
		return err
	}
	return &haltError{cause: newHaltCause(stage, "", observed), err: err}
}

func stageReason(stage, reason string, err error) error {
	var prior *haltError
	if err == nil || errors.As(err, &prior) {
		return err
	}
	return &haltError{cause: haltCause{Stage: stage, Reason: reason}, err: err}
}

// An unstaged error is recorded as explicitly unclassified rather than
// attributed to an unrelated earlier transport failure.
func classifyHalt(err error) *haltCause {
	var h *haltError
	c := newHaltCause("UNCLASSIFIED", "", err)
	if errors.As(err, &h) {
		c = h.cause
	} else if c.Reason == "FAILED" {
		c.Reason = "UNKNOWN"
	}
	// Never persist a value that would make the lifecycle unreadable.
	if !validHaltCause(&c) {
		c = haltCause{Stage: "UNCLASSIFIED", Reason: "UNKNOWN"}
	}
	return &c
}

func validHaltCause(c *haltCause) bool {
	switch c.Stage {
	case "STARTUP", "LIFECYCLE_WRITE", "INVENTORY", "IDENTITY", "HISTORY", "GRANT_ACTIVATION",
		"POLL", "TASK_FETCH", "WORKSPACE", "TASK", "STATUS_READ", "STATUS_WRITE", "STATUS_IDENTITY",
		"STATUS_SCAN", "ADMISSION", "CYCLE", "UNCLASSIFIED":
	default:
		return false
	}
	transport := false
	switch c.Reason {
	case "CLI_EXIT", "PROCESS_UNCERTAIN", "INVALID_RESPONSE":
		transport = true
	case "DEADLINE", "STOPPED", "FAILED", "UNKNOWN", "CHANGED", "BLOCKED", "UNRESOLVED",
		"IDENTITY_MISMATCH", "UNCONFIRMED":
	default:
		if !validScanReason(c.Reason) {
			return false
		}
	}
	switch c.Method {
	case "":
		if transport {
			return false
		}
	case "GET", "POST", "PATCH":
	default:
		return false
	}
	if (c.Reason == "CLI_EXIT") != (c.ExitCode > 0) || c.ExitCode < 0 {
		return false
	}
	switch c.StatusPhase {
	case "":
		return true
	case "STARTING", "IDLE", "PREPARING", "RUNNING", "PUBLISHING", "PUBLISHED", "STOPPED", "COMPLETE", "BLOCKED":
		return c.Stage == "STATUS_READ" || c.Stage == "STATUS_WRITE" || c.Stage == "STATUS_IDENTITY" || c.Stage == "STATUS_SCAN"
	}
	return false
}

// Terminal lifecycle evidence. A clean exit never retains a halt cause, and
// read recovery state never survives a terminal phase.
func finishLifecycle(l *daemonLifecycle, runErr error, stats *transportStats, now time.Time) {
	l.Phase, l.HaltCause = "EXITED", nil
	if runErr != nil {
		l.Phase, l.HaltCause = "HALTED", classifyHalt(runErr)
	}
	l.EndedAt = now
	l.ReadRecovery = nil
	l.Transport = stats.snapshot()
	l.DispatcherResources = dispatcherResources()
}
