package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

// Bound individual wrapper calls separately from multi-call publication and
// final status recovery. Parent cancellation/expiry still limits publication;
// terminal telemetry must not reopen task admission.
const apiCallBudget = 45 * time.Second
const resultPublicationBudget = 240 * time.Second
const terminalStatusBudget = 90 * time.Second

// No raw response, endpoint, argv, or credential is retained in these
// diagnostics. A CLI nonzero exit does not establish an HTTP status.
type transportFailure struct {
	Method    string `json:"method"`
	Reason    string `json:"reason"`
	ExitCode  int    `json:"exit_code,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

func (f *transportFailure) Error() string { return f.Method + "_" + f.Reason }

type transportSummary struct {
	Attempts          int64             `json:"attempts"`
	Reads             int64             `json:"reads"`
	Writes            int64             `json:"writes"`
	Retries           int64             `json:"retries"`
	Failures          int64             `json:"failures"`
	ElapsedMS         int64             `json:"elapsed_ms"`
	RevokeUnconfirmed int64             `json:"revoke_unconfirmed,omitempty"`
	LastFailure       *transportFailure `json:"last_failure,omitempty"`

	// When LastFailure was observed. It may have been recovered by a retry
	// and is not, by itself, the reason a supervisor halted.
	LastFailureAt *time.Time `json:"last_failure_at,omitempty"`
}

type transportStats struct {
	mu sync.Mutex
	s  transportSummary
}

// Fixed authenticated transport only. Preserve trusted proxy and Git auth
// configuration but suppress diagnostic paths that may record credentials.
// Trace2 destinations can also come from Git config, so override them.
func dispatcherTransportEnv(purpose string) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_TRACE") {
			continue
		}
		switch key {
		case "AGENT_GITHUB_TOKEN_PURPOSE", "GIT_CURL_VERBOSE", "GH_DEBUG", "DEBUG", "BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS":
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0")
	if purpose != "" {
		env = append(env, "AGENT_GITHUB_TOKEN_PURPOSE="+purpose)
	}
	return env
}

func (s *transportStats) snapshot() *transportSummary {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := s.s
	return &copy
}

// Count advisory revocation failures separately from operation failures.
func (s *transportStats) recordRevocation() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.s.RevokeUnconfirmed++
}

// Count wrapper attempts, not underlying HTTP requests or token mint/revoke
// calls: the wrapper owns those operations and their number is not observed here.
func (s *transportStats) record(method string, retry bool, elapsed time.Duration, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.s.Attempts++
	if method == "GET" {
		s.s.Reads++
	} else {
		s.s.Writes++
	}
	if retry {
		s.s.Retries++
	}
	s.s.ElapsedMS += elapsed.Milliseconds()
	if err != nil {
		s.s.Failures++
		var f *transportFailure
		if errors.As(err, &f) {
			copy := *f
			at := time.Now().UTC()
			s.s.LastFailure, s.s.LastFailureAt = &copy, &at
		}
	}
}

func transportReason(err error) string {
	var f *transportFailure
	if errors.As(err, &f) {
		return f.Reason
	}
	return ""
}

func readRetryable(err error) bool {
	switch transportReason(err) {
	case "DEADLINE", "CLI_EXIT", "PROCESS_UNCERTAIN":
		return true
	}
	return false
}

func waitForRead(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func withReadRetry(ctx context.Context, method string, stats *transportStats, attempt func(context.Context) error) error {
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := time.Now()
		err := attempt(ctx)
		stats.record(method, i != 0, time.Since(start), err)
		if err == nil || method != "GET" || i != 0 || !readRetryable(err) || ctx.Err() != nil {
			return err
		}
		if err := waitForRead(ctx, time.Second); err != nil {
			return err
		}
	}
}

func transportCallFailure(method string, err error, code int, contextErr error, elapsed time.Duration) *transportFailure {
	f := &transportFailure{Method: method, ElapsedMS: elapsed.Milliseconds()}
	switch {
	case errors.Is(contextErr, context.DeadlineExceeded):
		f.Reason = "DEADLINE"
	case errors.Is(contextErr, context.Canceled):
		f.Reason = "STOPPED"
	case err != nil:
		f.Reason = "PROCESS_UNCERTAIN"
	case code != 0:
		f.Reason, f.ExitCode = "CLI_EXIT", code
	default:
		f.Reason = "INVALID_RESPONSE"
	}
	return f
}

func validTransportSummary(s *transportSummary) bool {
	if s == nil {
		return true
	}
	if s.RevokeUnconfirmed < 0 || s.Attempts < 0 || s.Reads < 0 || s.Writes < 0 || s.Reads > s.Attempts ||
		s.Writes != s.Attempts-s.Reads || s.Retries < 0 || s.Retries > s.Reads ||
		s.Failures < 0 || s.Failures > s.Attempts || s.ElapsedMS < 0 {
		return false
	}
	f := s.LastFailure
	if s.LastFailureAt != nil && (f == nil || s.LastFailureAt.IsZero()) {
		return false
	}
	if f == nil {
		return true
	}
	if s.Failures == 0 || f.ElapsedMS < 0 || (f.Method != "GET" && f.Method != "POST" && f.Method != "PATCH") {
		return false
	}
	switch f.Reason {
	case "CLI_EXIT":
		return f.ExitCode > 0
	case "DEADLINE", "STOPPED", "PROCESS_UNCERTAIN", "INVALID_RESPONSE":
		return f.ExitCode == 0
	}
	return false
}
