package main

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// Fixed vocabulary only. Never persist command output, URLs, credentials
// or arbitrary error text as diagnostic metadata.
type TaskFailure struct {
	Stage     string `json:"stage"`
	Reason    string `json:"reason"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type claudeFailure string

const (
	claudeStartFailed   claudeFailure = "CLAUDE_START_FAILED"
	claudeCLIExit       claudeFailure = "CLAUDE_CLI_EXIT"
	claudeEventInvalid  claudeFailure = "CLAUDE_EVENT_INVALID"
	claudeResultInvalid claudeFailure = "CLAUDE_RESULT_INVALID"
)

func (e claudeFailure) Error() string { return string(e) }

func (e claudeFailure) valid() bool {
	switch e {
	case claudeStartFailed, claudeCLIExit, claudeEventInvalid, claudeResultInvalid:
		return true
	}
	return false
}

type advanceFailure string

func (e advanceFailure) Error() string { return string(e) }

type branchFailure string

func (e branchFailure) Error() string { return string(e) }

func classifyTaskFailure(stage string, err, ctxErr error, elapsed time.Duration) *TaskFailure {
	var step branchFailure
	if errors.As(err, &step) {
		stage = string(step)
	}
	var claude claudeFailure
	reason := "FAILED"
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		reason = "DEADLINE"
	case errors.Is(ctxErr, context.Canceled), errors.Is(err, context.Canceled), errors.Is(err, errStopped):
		reason = "STOPPED"
	case errors.Is(err, errPermissionDenied):
		reason = "PERMISSION_DENIED"
	case errors.Is(err, errCodexNoWorkspaceOperation):
		reason = "CODEX_WORKSPACE_UNVERIFIED"
	case errors.Is(err, errClaudeConfig):
		reason = "CLAUDE_CONFIG_UNEXPECTED"
	case stage == "EXECUTE" && errors.As(err, &claude) && claude.valid():
		reason = string(claude)
	case errors.Is(err, errResultConflict):
		reason = "IDENTITY_CONFLICT"
	case errors.Is(err, errResultAbsent):
		reason = "RESULT_ABSENT"
	case errors.Is(err, errStatusUnavailable):
		reason = "STATUS_UNAVAILABLE"
	default:
		var advance advanceFailure
		var scan scanFailure
		if errors.As(err, &advance) && validAdvanceReason(string(advance)) {
			reason = string(advance)
		} else if errors.As(err, &scan) && validScanReason(string(scan)) {
			reason = string(scan)
		} else if safe := transportReason(err); safe != "" {
			reason = safe
		}
	}
	return &TaskFailure{Stage: stage, Reason: reason, ElapsedMS: elapsed.Milliseconds()}
}

func validAdvanceReason(reason string) bool {
	switch reason {
	case "APP_PERMISSIONS_UNAVAILABLE", "APP_PERMISSION_MISSING_CONTENTS", "APP_PERMISSION_MISSING_PULL_REQUESTS",
		"APP_PERMISSION_MISSING_METADATA", "APP_PERMISSION_MISSING_ISSUES", "PUSH_PREFLIGHT", "PUSH_CONFIG", "PUSH_PROCESS_UNCERTAIN", "PUSH_CLI_EXIT":
		return true
	}
	return false
}

func validTaskFailure(r Record) bool {
	f := r.Failure
	if f == nil {
		return true // previously persisted v2 journals
	}
	if f.ElapsedMS < 0 {
		return false
	}
	switch f.Stage {
	case "PREPARING_STATUS", "PR_HEAD", "BRANCH_ACQUIRE", "BRANCH_VERIFY", "BRANCH_READ_REF",
		"BRANCH_REF_PROOF", "BRANCH_URL", "BRANCH_LOCAL_REF", "BRANCH_FETCH", "BRANCH_READBACK",
		"WORKTREE", "RUNNING_STATUS", "EXECUTE", "SECRET_SCAN", "ARTIFACT_PREPARE", "ARTIFACT_STORE":
		if r.State != "UNCERTAIN" {
			return false
		}
	case "RESULT_PREFLIGHT", "RESULT_POST", "RESULT_READBACK", "RESULT_RECONCILE", "PUBLISHING_STATUS":
		if r.State != "READY" && r.State != "PUBLISHING" {
			return false
		}
	case "PR_ADVANCE":
		if r.State != "ADVANCING" {
			return false
		}
	default:
		return false
	}
	if f.Stage == "EXECUTE" && claudeFailure(f.Reason).valid() {
		return true
	}
	if f.Stage == "PR_ADVANCE" && validAdvanceReason(f.Reason) {
		return true
	}
	switch f.Reason {
	case "FAILED", "DEADLINE", "STOPPED", "PERMISSION_DENIED", "STATUS_UNAVAILABLE",
		"IDENTITY_CONFLICT", "RESULT_ABSENT", "CLI_EXIT", "PROCESS_UNCERTAIN", "INVALID_RESPONSE", "CODEX_WORKSPACE_UNVERIFIED",
		"CLAUDE_CONFIG_UNEXPECTED", "SECRET_SCAN_FINDING", "SECRET_SCAN_UNAVAILABLE", "SECRET_SCAN_UNINSPECTABLE":
		return true
	}
	return false
}

// ExecutionEvidence records adapter invocation intent, not proof a subprocess
// was started. A nil wall time means no return was durably observed.
type ExecutionEvidence struct {
	WallMS   *int64 `json:"wall_ms"`
	ExitCode *int   `json:"exit_code"`
}

func validExecutionEvidence(r Record) bool {
	e := r.Execution
	if e == nil {
		return true // legacy records have unknown execution evidence
	}
	if e.WallMS == nil {
		return e.ExitCode == nil && (r.State == "RESERVED" || r.State == "UNCERTAIN")
	}
	return *e.WallMS >= 0 && (e.ExitCode == nil || (*e.ExitCode >= 0 && *e.ExitCode <= 255))
}

func declaredStorage(p Policy) string {
	if p.StateStorage == "" {
		return "unknown"
	}
	return p.StateStorage
}

type executionSummary struct {
	ReservedTasks      int   `json:"reserved_tasks"`
	LaunchIntents      int   `json:"launch_intents"`
	AdapterReturns     int   `json:"adapter_returns"`
	ZeroExits          int   `json:"zero_exits"`
	NonzeroExits       int   `json:"nonzero_exits"`
	UnknownExitCodes   int   `json:"unknown_exit_codes"`
	ExecutionDeadlines int   `json:"execution_deadlines"`
	UnknownLaunches    int   `json:"unknown_launches"`
	ObservedWallMS     int64 `json:"observed_wall_ms"`
	Published          int   `json:"published"`
	Uncertain          int   `json:"uncertain"`
}

// Counts are cumulative for the immutable policy/journal, not a quality
// acceptance verdict or a measurement of every descendant process.
func summarizeExecution(j *Journal) executionSummary {
	s := executionSummary{ReservedTasks: len(j.Records)}
	for _, r := range j.Records {
		if r.State == "PUBLISHED" {
			s.Published++
		}
		if r.State == "UNCERTAIN" || r.State == "RESERVED" {
			s.Uncertain++
		}
		if r.Failure != nil && r.Failure.Stage == "EXECUTE" && r.Failure.Reason == "DEADLINE" {
			s.ExecutionDeadlines++
		}
		e := r.Execution
		if e == nil {
			s.UnknownLaunches++
			s.UnknownExitCodes++
			continue
		}
		s.LaunchIntents++
		if e.WallMS != nil {
			s.AdapterReturns++
			s.ObservedWallMS += *e.WallMS
		}
		switch {
		case e.ExitCode == nil:
			s.UnknownExitCodes++
		case *e.ExitCode == 0:
			s.ZeroExits++
		default:
			s.NonzeroExits++
		}
	}
	return s
}

// Linux RUSAGE_SELF: this Dispatcher process only, never the worker tree.
type resourceEvidence struct {
	UserCPUMS   int64 `json:"user_cpu_ms"`
	SystemCPUMS int64 `json:"system_cpu_ms"`
	PeakRSSKiB  int64 `json:"peak_rss_kib"`
}

func validResourceEvidence(r *resourceEvidence) bool {
	return r == nil || (r.UserCPUMS >= 0 && r.SystemCPUMS >= 0 && r.PeakRSSKiB >= 0)
}

func dispatcherResources() *resourceEvidence {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return nil
	}
	return &resourceEvidence{
		UserCPUMS:   r.Utime.Nano() / int64(time.Millisecond),
		SystemCPUMS: r.Stime.Nano() / int64(time.Millisecond),
		PeakRSSKiB:  r.Maxrss,
	}
}
