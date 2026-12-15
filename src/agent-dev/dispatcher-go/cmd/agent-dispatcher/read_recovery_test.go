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
}

func (f *timeoutQueue) comments(ctx context.Context) ([]Comment, error) {
	if f.failures > 0 {
		f.failures--
		return nil, &transportFailure{Method: "GET", Reason: "DEADLINE"}
	}
	return f.fakeRemote.comments(ctx)
}

func TestSupervisorReadRecoverySameJournal(t *testing.T) {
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
	api := &timeoutQueue{fakeRemote: &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}, failures: 6}
	next, launches := 0, 0
	cycle := func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
		return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
			func(ctx context.Context, p Policy, task Task) (Terminal, error) {
				launches++
				return success(ctx, p, task)
			}, nil, prior)
	}
	for n := 1; n <= 6; n++ {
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
	timeout bool
}

func (f *timeoutIdleStatus) fetch(ctx context.Context, id int64) (Comment, error) {
	if f.timeout {
		return Comment{}, &transportFailure{Method: "GET", Reason: "DEADLINE"}
	}
	return f.statusFixture.fetch(ctx, id)
}

func TestIdleStatusGETTimeoutRecoversWithoutMutationReplay(t *testing.T) {
	dir, p, j, _ := observedFixture(t)
	api := &timeoutIdleStatus{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: p}}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the managed-only idle recovery path. The observer identity
	// is bound to the same synthetic grant on both sides.
	o.p.GrantID = "0123456789abcdef0123456789abcdef"
	o.snapshot.GrantID = o.p.GrantID
	s := o.snapshot
	body, err := s.body()
	if err != nil {
		t.Fatal(err)
	}
	api.list[0].Body = body
	if err := o.phase(ctx, j, "IDLE", nil, ""); err != nil {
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
