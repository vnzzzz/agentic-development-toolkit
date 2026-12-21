package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type timeoutQueue struct {
	*fakeRemote
	failures int
	deadline func(context.Context) error
}

func (f *timeoutQueue) comments(ctx context.Context) ([]Comment, error) {
	if f.failures > 0 {
		f.failures--
		if f.deadline != nil {
			return nil, f.deadline(ctx)
		}
		return nil, &transportFailure{Method: "GET", Reason: "DEADLINE"}
	}
	return f.fakeRemote.comments(ctx)
}

func TestSupervisorReadRecoverySameJournal(t *testing.T) {
	testSupervisorReadRecovery(t, 6, nil)
}

// Exercise the subprocess deadline and transport retry/classification boundary
// as well as the supervisor's durable admission/recovery path. The remote is
// synthetic: no live network, credentials or global process settings change.
func TestSupervisorProcessDeadlineRecovery(t *testing.T) {
	stats := &transportStats{}
	dir := t.TempDir()
	deadline := func(ctx context.Context) error {
		return withReadRetry(ctx, "GET", stats, func(parent context.Context) error {
			callCtx, cancel := context.WithTimeout(parent, 250*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, code, err := runCommandExit(callCtx, time.Second, 128, dir, nil, nil, "/bin/sleep", "5")
			if !errors.Is(callCtx.Err(), context.DeadlineExceeded) || err == nil {
				t.Fatal("expected actual subprocess deadline", err)
			}
			return transportCallFailure("GET", err, code, callCtx.Err(), time.Since(start))
		})
	}
	testSupervisorReadRecovery(t, 1, deadline)
	got := stats.snapshot()
	if got.Attempts != 2 || got.Reads != 2 || got.Writes != 0 || got.Retries != 1 ||
		got.Failures != 2 || !validTransportSummary(got) || got.LastFailure == nil ||
		!isGETDeadline(got.LastFailure) {
		t.Fatal("incorrect deadline retry evidence", got)
	}
}

func testSupervisorReadRecovery(t *testing.T, failures int, deadline func(context.Context) error) {
	t.Helper()
	root, _, _, head := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	before, err := grantJournalDigest(g)
	if err != nil {
		t.Fatal(err)
	}
	api := &timeoutQueue{fakeRemote: &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}, failures: failures, deadline: deadline}
	next, launches := 0, 0
	cycle := func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
		return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
			func(ctx context.Context, p Policy, task Task) (Terminal, error) {
				launches++
				return success(ctx, p, task)
			}, nil, prior)
	}
	for n := 1; n <= failures; n++ {
		_, grants, err = snapshotInventory(root)
		if err != nil {
			t.Fatal(err)
		}
		worked, active, err := supervisorPass(context.Background(), grants, &next, cycle)
		after, digestErr := grantJournalDigest(grants[0])
		if worked || !active || !errors.Is(err, errSupervisorReadUnavailable) || digestErr != nil || after != before || launches != 0 || api.posts != 0 {
			t.Fatal("outage modified state or launched work", n, err, digestErr)
		}
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	worked, _, err := supervisorPass(context.Background(), grants, &next, cycle)
	if err != nil || !worked || launches != 1 || api.posts != 1 {
		t.Fatal("recovery did not execute exactly once", err, launches, api.posts)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	worked, _, err = supervisorPass(context.Background(), grants, &next, cycle)
	if err != nil || worked || launches != 1 || api.posts != 1 {
		t.Fatal("recovery replayed work", err)
	}
	// An altered immutable result must halt after reconnect, not be retried.
	api.list[1].Body += "changed"
	if _, _, err := supervisorPass(context.Background(), grants, &next, cycle); err == nil || errors.Is(err, errSupervisorReadUnavailable) {
		t.Fatal("history conflict treated as connectivity", err)
	}
}

func TestSupervisorReadDelayAndClassification(t *testing.T) {
	for n, want := range []time.Duration{30, 60, 120, 240, 300, 300} {
		if got := supervisorReadDelay(n+1, 0); got != want*time.Second {
			t.Fatal(n, got)
		}
	}
	if supervisorReadDelay(100, 5) != 300*time.Second || supervisorReadDelay(1, 5) != 35*time.Second {
		t.Fatal("invalid delay bound")
	}
	for _, method := range []string{"GET", "POST", "PATCH"} {
		for _, reason := range []string{"DEADLINE", "CLI_EXIT", "INVALID_RESPONSE", "PROCESS_UNCERTAIN", "STOPPED"} {
			if isGETDeadline(&transportFailure{Method: method, Reason: reason}) != (method == "GET" && reason == "DEADLINE") {
				t.Fatal(method, reason)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForRead(ctx, supervisorReadDelay(100, 0)); !errors.Is(err, context.Canceled) {
		t.Fatal("stop did not interrupt recovery delay", err)
	}
}

type timeoutIdleStatus struct {
	*statusFixture
	timeout       bool
	waitDeadline  bool
	plainDeadline bool
}

func (f *timeoutIdleStatus) fetch(ctx context.Context, id int64) (Comment, error) {
	if f.timeout {
		if f.waitDeadline {
			<-ctx.Done()
			if f.plainDeadline {
				return Comment{}, ctx.Err()
			}
		}
		return Comment{}, &transportFailure{Method: "GET", Reason: "DEADLINE"}
	}
	return f.statusFixture.fetch(ctx, id)
}

func TestIdleStatusGETTimeoutRecoversWithoutMutationReplay(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	p.Issue++
	p.LiveStatus = true
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	api := &timeoutIdleStatus{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, g.Dir, g.Policy, g.Journal, api)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.phase(ctx, g.Journal, "IDLE", nil, ""); err != nil {
		t.Fatal(err)
	}
	patches := api.patches
	api.timeout = true
	if err := o.beat(ctx); !errors.Is(err, errSupervisorReadUnavailable) || o.healthy() == nil || api.patches != patches {
		t.Fatal("idle timeout did not pause before PATCH", err)
	}
	if err := o.recoverIdleRead(ctx); !errors.Is(err, errSupervisorReadUnavailable) || api.patches != patches {
		t.Fatal("outage recovery attempted a mutation", err)
	}
	api.timeout = false
	if err := o.recoverIdleRead(ctx); err != nil || o.healthy() != nil || api.patches != patches {
		t.Fatal("fresh readback did not recover", err)
	}
	api.fail = true
	if err := o.beat(ctx); err == nil || errors.Is(err, errSupervisorReadUnavailable) {
		t.Fatal("ambiguous PATCH treated as read timeout", err)
	}
	api.fail = false
	if err := o.recoverIdleRead(ctx); err == nil || o.healthy() == nil {
		t.Fatal("ambiguous mutation cleared by recovery", err)
	}
}

func TestReadRecoveryLifecycleRequiresExplicitRecoveryAfterCrash(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC(),
		ReadRecovery: &readRecoveryEvidence{ConsecutiveTimeouts: 5, RetryAfter: time.Now().UTC().Add(5 * time.Minute)}}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	got, err := readLifecycle(root, i.Identity)
	if err != nil || got.ReadRecovery == nil || got.ReadRecovery.ConsecutiveTimeouts != 5 {
		t.Fatal("recovery diagnostics lost", err)
	}
	if err := supervisorReady(root, i, grants); err == nil {
		t.Fatal("outage snapshot authorized automatic restart")
	}
}

func TestManagedRetirementReadDeadlineDoesNotAttemptStatusPatch(t *testing.T) {
	for _, priorFailure := range []bool{false, true} {
		t.Run(strconvBool(priorFailure), func(t *testing.T) {
			root, p, _, _ := grantFixture(t)
			p.Issue++
			p.LiveStatus = true
			if _, err := enrollGrant(root, p); err != nil {
				t.Fatal(err)
			}
			_, grants, err := snapshotInventory(root)
			if err != nil {
				t.Fatal(err)
			}
			g := grants[1]
			api := &timeoutIdleStatus{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}}
			ctx := context.Background()
			o, err := openLiveObserver(ctx, g.Dir, g.Policy, g.Journal, api)
			if err != nil {
				t.Fatal(err)
			}
			if priorFailure {
				api.fail = true
				if err := o.beat(ctx); err == nil || o.healthy() == nil {
					t.Fatal("ambiguous mutation unexpectedly succeeded")
				}
			}
			// A retiring observer receives exactly one final notification,
			// with or without an earlier unresolved mutation.
			patches := api.patches
			api.timeout = true
			err = o.finish(g.Journal, errStopped, false)
			if err == nil || errors.Is(err, errFinalStatusReadUnavailable) == priorFailure || api.patches != patches {
				t.Fatal("incorrect retirement classification or PATCH attempted", err, priorFailure)
			}
		})
	}
}

func TestManagedRetirementExhaustedTelemetryDeadline(t *testing.T) {
	for _, plain := range []bool{false, true} {
		for _, priorFailure := range []bool{false, true} {
			t.Run(strconvBool(plain)+"/"+strconvBool(priorFailure), func(t *testing.T) {
				root, p, _, _ := grantFixture(t)
				p.Issue++
				p.LiveStatus = true
				if _, err := enrollGrant(root, p); err != nil {
					t.Fatal(err)
				}
				_, grants, err := snapshotInventory(root)
				if err != nil {
					t.Fatal(err)
				}
				g := grants[1]
				api := &timeoutIdleStatus{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}}
				o, err := openLiveObserver(context.Background(), g.Dir, g.Policy, g.Journal, api)
				if err != nil {
					t.Fatal(err)
				}
				if priorFailure {
					api.fail = true
					if err := o.beat(context.Background()); err == nil || o.healthy() == nil {
						t.Fatal("ambiguous mutation unexpectedly succeeded")
					}
				}
				patches := api.patches
				api.timeout, api.waitDeadline, api.plainDeadline = true, true, plain
				// Simulate the transport returning only after the final
				// telemetry budget has expired, without a 90s wall wait.
				ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
				defer cancel()
				err = o.setPhase(ctx, g.Journal, "STOPPED", nil, "SESSION_EXIT", true)
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) || err == nil ||
					errors.Is(err, errFinalStatusReadUnavailable) == priorFailure || api.patches != patches {
					t.Fatal("incorrect exhausted telemetry classification", err, ctx.Err(), priorFailure)
				}
			})
		}
	}
}

func cliExitGET() *transportFailure {
	return &transportFailure{Method: "GET", Reason: "CLI_EXIT", ExitCode: 1}
}

func haltLifecycleRoundTrip(t *testing.T, root string, l daemonLifecycle) (*daemonLifecycle, string) {
	t.Helper()
	if err := saveLifecycle(root, l); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "daemon.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := readLifecycle(root, l.PolicySHA)
	if err != nil || got == nil {
		t.Fatal("saved lifecycle unreadable", err)
	}
	return got, string(data)
}

// A short GET failure that the existing single retry recovers stays visible
// with its time, but a later local failure is the recorded halt cause.
func TestHaltCauseIsStoppingErrorNotRecoveredGET(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, _, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	stats := &transportStats{}
	calls := 0
	if err := withReadRetry(context.Background(), "GET", stats, func(context.Context) error {
		calls++
		if calls == 1 {
			return cliExitGET()
		}
		return nil
	}); err != nil || calls != 2 {
		t.Fatal("brief GET failure did not recover", err, calls)
	}
	s := stats.snapshot()
	if s.LastFailure == nil || s.LastFailureAt == nil || s.LastFailureAt.IsZero() || !validTransportSummary(s) {
		t.Fatal("recovered failure lost its time", s)
	}
	l := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC()}
	runErr := stageReason("INVENTORY", "FAILED", errors.New("synthetic /private/inventory detail"))
	if runErr.Error() != "synthetic /private/inventory detail" {
		t.Fatal("caller-visible error changed", runErr)
	}
	finishLifecycle(&l, runErr, stats, time.Now().UTC())
	got, raw := haltLifecycleRoundTrip(t, root, l)
	if got.Phase != "HALTED" || got.HaltCause == nil || *got.HaltCause != (haltCause{Stage: "INVENTORY", Reason: "FAILED"}) ||
		got.Transport == nil || got.Transport.LastFailure == nil || *got.Transport.LastFailure != *cliExitGET() ||
		got.Transport.LastFailureAt == nil || !got.Transport.LastFailureAt.Equal(*s.LastFailureAt) {
		t.Fatal("halt cause overwritten by recovered GET failure", got.HaltCause, got.Transport)
	}
	if strings.Contains(raw, "private") || strings.Contains(raw, "synthetic") {
		t.Fatal("raw error text persisted", raw)
	}
	if supervisorHaltReview(got) != "CHECK_LOCAL_STATE" {
		t.Fatal("wrong halt review", supervisorHaltReview(got))
	}
}

// Continued GET CLI exits keep the existing bounded poll handling, and the
// third failure is recorded as a poll failure, not as a deadline wait.
func TestHaltCauseContinuedPollFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failure  *transportFailure
		poll     bool
		deadline bool
		want     haltCause
	}{
		{"cli-exit", cliExitGET(), true, false, haltCause{Stage: "POLL", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1}},
		{"invalid-response", &transportFailure{Method: "GET", Reason: "INVALID_RESPONSE"}, false, false, haltCause{Stage: "POLL", Reason: "INVALID_RESPONSE", Method: "GET"}},
		{"deadline", &transportFailure{Method: "GET", Reason: "DEADLINE"}, false, true, haltCause{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, _, head := grantFixture(t)
			_, grants, err := snapshotInventory(root)
			if err != nil {
				t.Fatal(err)
			}
			g := grants[0]
			api := &timeoutQueue{fakeRemote: &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}, failures: 3,
				deadline: func(context.Context) error { return tc.failure }}
			cycle := func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api, func(context.Context, Policy, Task) (Terminal, error) {
					t.Fatal("launch during poll failure")
					return Terminal{}, nil
				}, nil, prior)
			}
			next := 0
			var last error
			for n := 0; n < 3; n++ {
				_, _, last = supervisorPass(context.Background(), grants, &next, cycle)
				if errors.Is(last, errPollUnavailable) != tc.poll || errors.Is(last, errSupervisorReadUnavailable) != tc.deadline || last == nil {
					t.Fatal("poll retry semantics changed", n, last)
				}
			}
			if tc.deadline {
				return // retried in place by the supervisor; never a halt cause
			}
			if got := classifyHalt(last); *got != tc.want {
				t.Fatal("wrong poll halt cause", got)
			}
		})
	}
}

type exitStatus struct {
	*statusFixture
	fetchErr error
}

func (f *exitStatus) fetch(ctx context.Context, id int64) (Comment, error) {
	if f.fetchErr != nil {
		return Comment{}, f.fetchErr
	}
	return f.statusFixture.fetch(ctx, id)
}

func idleGrantObserver(t *testing.T) (retainedGrant, *exitStatus, *liveObserver) {
	t.Helper()
	root, p, _, _ := grantFixture(t)
	p.Issue++
	p.LiveStatus = true
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	api := &exitStatus{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}}
	o, err := openLiveObserver(context.Background(), g.Dir, g.Policy, g.Journal, api)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.phase(context.Background(), g.Journal, "IDLE", nil, ""); err != nil {
		t.Fatal(err)
	}
	return g, api, o
}

func TestHaltCauseIdleStatusReadBeforeUpdate(t *testing.T) {
	g, api, o := idleGrantObserver(t)
	patches := api.patches
	api.fetchErr = cliExitGET()
	err := o.beat(context.Background())
	if !errors.Is(err, errStatusUnavailable) || errors.Is(err, errSupervisorReadUnavailable) || api.patches != patches {
		t.Fatal("CLI exit treated as deadline or PATCH attempted", err)
	}
	want := haltCause{Stage: "STATUS_READ", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1, StatusPhase: "IDLE"}
	if got := classifyHalt(err); *got != want {
		t.Fatal("wrong pre-update cause", got)
	}
	if got := classifyHalt(o.healthy()); *got != want {
		t.Fatal("health check lost the cause", got)
	}
	// Shutdown telemetry fails differently but never replaces the cause.
	api.fetchErr, api.fail = nil, true
	if err := o.finish(g.Journal, err, false); err == nil || *classifyHalt(err) != want || api.patches != patches+1 {
		t.Fatal("final status replaced the halt cause", err)
	}
}

func TestHaltCauseIdleStatusUpdate(t *testing.T) {
	_, api, o := idleGrantObserver(t)
	api.fail = true
	err := o.beat(context.Background())
	want := haltCause{Stage: "STATUS_WRITE", Reason: "UNCONFIRMED", StatusPhase: "IDLE"}
	if !errors.Is(err, errStatusUnavailable) || *classifyHalt(err) != want {
		t.Fatal("wrong update cause", err, classifyHalt(err))
	}
	if supervisorHaltReview(&daemonLifecycle{Phase: "HALTED", HaltCause: classifyHalt(err)}) != "CHECK_LIVE_STATUS" {
		t.Fatal("update failure suggested as read failure")
	}
}

func TestFinishLifecycleClearsStaleCauseAndMarksUnclassified(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, _, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	stale := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC(),
		HaltCause: &haltCause{Stage: "POLL", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1}}
	finishLifecycle(&stale, nil, &transportStats{}, time.Now().UTC())
	if got, _ := haltLifecycleRoundTrip(t, root, stale); got.Phase != "EXITED" || got.HaltCause != nil || supervisorHaltReview(got) != nil {
		t.Fatal("clean exit kept an old halt cause", got)
	}
	l := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC()}
	finishLifecycle(&l, errors.New("raw https://example.invalid/path?token=x"), nil, time.Now().UTC())
	got, raw := haltLifecycleRoundTrip(t, root, l)
	if *got.HaltCause != (haltCause{Stage: "UNCLASSIFIED", Reason: "UNKNOWN"}) || strings.Contains(raw, "example.invalid") ||
		supervisorHaltReview(got) != "CAUSE_UNCLASSIFIED" {
		t.Fatal("unclassified halt not explicit or leaked text", got.HaltCause, raw)
	}
	if got := classifyHalt(cliExitGET()); *got != (haltCause{Stage: "UNCLASSIFIED", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1}) {
		t.Fatal("unstaged transport failure misattributed", got)
	}
	// An out-of-vocabulary value is never persisted as an unreadable lifecycle.
	bad := stageFailure("POLL", &transportFailure{Method: "GET", Reason: "CLI_EXIT", ExitCode: -1}, errPollUnavailable)
	if got := classifyHalt(bad); *got != (haltCause{Stage: "UNCLASSIFIED", Reason: "UNKNOWN"}) {
		t.Fatal("invalid cause not sanitized", got)
	}
	// The first stage is kept by outer wrappers.
	inner := stageFailure("POLL", cliExitGET(), errPollUnavailable)
	outer := stageFailure("GRANT_ACTIVATION", errors.New("outer"), inner)
	if !errors.Is(outer, errPollUnavailable) || classifyHalt(outer).Stage != "POLL" || stageReason("TASK", "UNRESOLVED", outer) != outer {
		t.Fatal("outer wrapper replaced the original stage")
	}
}

func TestHaltCauseLifecycleValidation(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, _, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	end := start.Add(time.Minute)
	halted := func(c haltCause) daemonLifecycle {
		return daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: start, EndedAt: end, HaltCause: &c}
	}
	// Older lifecycles have neither field and remain readable.
	legacy := daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: start, EndedAt: end,
		Transport: &transportSummary{Attempts: 1, Reads: 1, Failures: 1, LastFailure: cliExitGET()}}
	got, raw := haltLifecycleRoundTrip(t, root, legacy)
	if got.HaltCause != nil || strings.Contains(raw, "halt_cause") || strings.Contains(raw, "last_failure_at") ||
		supervisorHaltReview(got) != "CAUSE_NOT_RECORDED" {
		t.Fatal("legacy lifecycle changed", raw)
	}
	zero := time.Time{}
	failedAt := start
	for name, l := range map[string]daemonLifecycle{
		"exited":          {PolicySHA: i.Identity, Phase: "EXITED", StartedAt: start, EndedAt: end, HaltCause: &haltCause{Stage: "POLL", Reason: "FAILED"}},
		"stage":           halted(haltCause{Stage: "SOMEWHERE", Reason: "FAILED"}),
		"free-text":       halted(haltCause{Stage: "POLL", Reason: "connection refused"}),
		"exit-missing":    halted(haltCause{Stage: "POLL", Reason: "CLI_EXIT", Method: "GET"}),
		"exit-unexpected": halted(haltCause{Stage: "POLL", Reason: "DEADLINE", Method: "GET", ExitCode: 2}),
		"method":          halted(haltCause{Stage: "POLL", Reason: "CLI_EXIT", Method: "DELETE", ExitCode: 1}),
		"method-missing":  halted(haltCause{Stage: "POLL", Reason: "INVALID_RESPONSE"}),
		"phase-stage":     halted(haltCause{Stage: "POLL", Reason: "FAILED", StatusPhase: "IDLE"}),
		"phase":           halted(haltCause{Stage: "STATUS_READ", Reason: "FAILED", StatusPhase: "WAITING"}),
		"failure-at-only": {PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: start, Transport: &transportSummary{LastFailureAt: &failedAt}},
		"failure-at-zero": {PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: start,
			Transport: &transportSummary{Attempts: 1, Reads: 1, Failures: 1, LastFailure: cliExitGET(), LastFailureAt: &zero}},
	} {
		if err := saveLifecycle(root, l); err != nil {
			t.Fatal(err)
		}
		if _, err := readLifecycle(root, i.Identity); err == nil {
			t.Fatal("invalid lifecycle accepted", name)
		}
	}
	valid := halted(haltCause{Stage: "STATUS_READ", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1, StatusPhase: "IDLE"})
	valid.Transport = &transportSummary{Attempts: 9, Reads: 7, Writes: 2, Retries: 1, Failures: 3, ElapsedMS: 1000,
		RevokeUnconfirmed: 1, LastFailure: cliExitGET(), LastFailureAt: &failedAt}
	valid.ReadRecovery = nil
	valid.FinalStatus = "FAILED"
	valid.DispatcherResources = &resourceEvidence{UserCPUMS: 1, SystemCPUMS: 1, PeakRSSKiB: 1}
	_, raw = haltLifecycleRoundTrip(t, root, valid)
	if len(raw) > 2048 {
		t.Fatal("lifecycle near the strict size limit", len(raw))
	}
	// Unknown fields and oversized data remain rejected.
	path := filepath.Join(root, "daemon.json")
	for _, data := range []string{
		strings.Replace(raw, `"stage":`, `"stderr":"x","stage":`, 1),
		raw[:len(raw)-1] + strings.Repeat(" ", 4096) + "}",
	} {
		if !json.Valid([]byte(data)) {
			t.Fatal("test input is not JSON")
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLifecycle(root, i.Identity); err == nil {
			t.Fatal("unknown field or oversized lifecycle accepted")
		}
	}
}
