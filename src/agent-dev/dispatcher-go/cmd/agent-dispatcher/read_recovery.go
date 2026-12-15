package main

import (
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
