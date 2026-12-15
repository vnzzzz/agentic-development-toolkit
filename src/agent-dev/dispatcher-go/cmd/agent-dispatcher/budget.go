package main

import (
	"context"
	"time"
)

const (
	defaultPreparationSeconds = 120
	outboundBudget             = 300 * time.Second
)

// Explicit local opt-in: old policies retain their original caps and schema.
func grantLifetimeBudget(p Policy) bool {
	return p.ExecutionBudget == "grant"
}

func validProfileMax(p Policy, seconds int64, optionalLegacy bool) bool {
	return seconds >= 0 && seconds <= 14400 &&
		(seconds > 0 || optionalLegacy || grantLifetimeBudget(p))
}

func profileTimeoutLimit(p Policy, s ExecutionProfile) int64 {
	if grantLifetimeBudget(p) {
		return s.MaxSeconds
	}
	return s.seconds()
}

// Zero is the internal sentinel for a locally authorized lifetime budget,
// never a valid explicit remote timeout. Explicit positive limits remain bounded.
func validTaskTimeout(p Policy, s ExecutionProfile, seconds int64) bool {
	limit := profileTimeoutLimit(p, s)
	if grantLifetimeBudget(p) && limit == 0 {
		return seconds >= 0 && seconds <= 14400
	}
	return seconds >= 1 && seconds <= limit
}

func taskDeadline(p Policy, t Task) time.Time {
	if grantLifetimeBudget(p) && (t.Expires.IsZero() || p.Expires.Before(t.Expires)) {
		return p.Expires
	}
	return t.Expires
}

func preparationBudget(p Policy, t Task) int64 {
	if p.PreparationSeconds > 0 {
		return p.PreparationSeconds
	}
	if grantLifetimeBudget(p) {
		return defaultPreparationSeconds
	}
	return t.Timeout
}

func executionContext(parent context.Context, seconds int64) (context.Context, context.CancelFunc) {
	if seconds == 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, time.Duration(seconds)*time.Second)
}

func workerTimeout(ctx context.Context, p Policy, t Task) time.Duration {
	if !grantLifetimeBudget(p) {
		return time.Duration(t.Timeout) * time.Second
	}
	deadline := taskDeadline(p, t)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	remaining := time.Until(deadline)
	if t.Timeout > 0 {
		return min(remaining, time.Duration(t.Timeout)*time.Second)
	}
	return remaining
}
