package main

import (
	"context"
	"errors"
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
