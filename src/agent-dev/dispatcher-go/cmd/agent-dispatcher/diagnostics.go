package main

import (
	"context"
	"errors"
	"time"
)

// Fixed vocabulary only. Never persist command output, URLs, credentials
// or arbitrary error text as diagnostic metadata.
type TaskFailure struct {
	Stage     string `json:"stage"`
	Reason    string `json:"reason"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type branchFailure string

func (e branchFailure) Error() string { return string(e) }

func classifyTaskFailure(stage string, err, ctxErr error, elapsed time.Duration) *TaskFailure {
	var step branchFailure
	if errors.As(err, &step) {
		stage = string(step)
	}
	reason := "FAILED"
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		reason = "DEADLINE"
	case errors.Is(ctxErr, context.Canceled), errors.Is(err, context.Canceled), errors.Is(err, errStopped):
		reason = "STOPPED"
	case errors.Is(err, errPermissionDenied):
		reason = "PERMISSION_DENIED"
	case errors.Is(err, errResultConflict):
		reason = "IDENTITY_CONFLICT"
	case errors.Is(err, errResultAbsent):
		reason = "RESULT_ABSENT"
	case errors.Is(err, errStatusUnavailable):
		reason = "STATUS_UNAVAILABLE"
	default:
		if safe := transportReason(err); safe != "" {
			reason = safe
		}
	}
	return &TaskFailure{Stage: stage, Reason: reason, ElapsedMS: elapsed.Milliseconds()}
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
		"WORKTREE", "RUNNING_STATUS", "EXECUTE":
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
	switch f.Reason {
	case "FAILED", "DEADLINE", "STOPPED", "PERMISSION_DENIED", "STATUS_UNAVAILABLE",
		"IDENTITY_CONFLICT", "RESULT_ABSENT", "CLI_EXIT", "PROCESS_UNCERTAIN", "INVALID_RESPONSE":
		return true
	}
	return false
}
