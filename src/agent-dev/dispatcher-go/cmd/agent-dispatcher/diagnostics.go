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
	case errors.Is(err, errStatusUnavailable):
		reason = "STATUS_UNAVAILABLE"
	}
	return &TaskFailure{Stage: stage, Reason: reason, ElapsedMS: elapsed.Milliseconds()}
}

func validTaskFailure(r Record) bool {
	f := r.Failure
	if f == nil {
		return true // previously persisted v2 journals
	}
	if r.State != "UNCERTAIN" || f.ElapsedMS < 0 {
		return false
	}
	switch f.Stage {
	case "PREPARING_STATUS", "PR_HEAD", "BRANCH_ACQUIRE", "BRANCH_VERIFY", "BRANCH_READ_REF",
		"BRANCH_REF_PROOF", "BRANCH_URL", "BRANCH_LOCAL_REF", "BRANCH_FETCH", "BRANCH_READBACK",
		"WORKTREE", "RUNNING_STATUS", "EXECUTE":
	default:
		return false
	}
	switch f.Reason {
	case "FAILED", "DEADLINE", "STOPPED", "PERMISSION_DENIED", "STATUS_UNAVAILABLE":
		return true
	}
	return false
}
