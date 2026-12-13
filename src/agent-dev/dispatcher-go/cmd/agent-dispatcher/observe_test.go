package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type statusFixture struct {
	*fakeRemote
	patches int
	fail    bool
}

func (f *statusFixture) patchStatus(_ context.Context, id int64, body string) (Comment, error) {
	f.patches++
	if f.fail {
		return Comment{}, errors.New("unavailable")
	}
	for i, c := range f.list {
		if c.ID == id {
			c.Body, c.Updated = body, "later"
			f.list[i] = c
			return c, nil
		}
	}
	return Comment{}, errors.New("missing")
}

func observedFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	old, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.LiveStatus = true
	dir := old + "-observed"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, p, j, head
}

func TestLiveStatusSingleCommentAndReconciliation(t *testing.T) {
	dir, p, j, head := observedFixture(t)
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil || api.posts != 1 || j.Status.CommentID == 0 {
		t.Fatal(err, api.posts)
	}
	api.list = append(api.list, comment(p, head))
	worked, err := runObservedCycle(ctx, dir, p, j, api, func(ctx context.Context, worker Policy, task Task) (Terminal, error) {
		if o.snapshot.Phase != "RUNNING" || o.snapshot.BaseSHA != task.BaseSHA {
			t.Fatal("running phase missing")
		}
		if err := o.beat(ctx); err != nil {
			t.Fatal(err)
		}
		return success(ctx, worker, task)
	}, o)
	if err != nil || !worked || api.posts != 2 || j.Records[taskID].State != "PUBLISHED" {
		t.Fatal(err, worked, api.posts)
	}
	if err := o.finish(j, nil, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(api.list[0].Body, `"phase":"STOPPED"`) ||
		strings.Contains(api.list[0].Body, "public README") {
		t.Fatal("status leaked result or did not stop")
	}
	_, j, err = loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openLiveObserver(ctx, dir, p, j, api); err != nil || api.posts != 2 {
		t.Fatal("status duplicated on restart", err, api.posts)
	}
}

func TestLiveStatusAmbiguousCreateNeverReposts(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(strconvBool(committed), func(t *testing.T) {
			dir, p, j, _ := observedFixture(t)
			api := &statusFixture{fakeRemote: &fakeRemote{p: p, lost: true, committed: committed}}
			_, err := openLiveObserver(context.Background(), dir, p, j, api)
			if (err == nil) != committed || api.posts != 1 {
				t.Fatal(err, api.posts)
			}
			_, j, err = loadState(dir)
			if err != nil || !j.Status.Intent {
				t.Fatal("creation intent lost", err)
			}
			_, err = openLiveObserver(context.Background(), dir, p, j, api)
			if (err == nil) != committed || api.posts != 1 {
				t.Fatal("unexpected retry", err, api.posts)
			}
		})
	}
}

func TestLiveStatusFailureBlocksLaunchAndPreservesReservation(t *testing.T) {
	dir, p, j, head := observedFixture(t)
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	api.list = append(api.list, comment(p, head))
	api.fail = true
	worked, err := runObservedCycle(ctx, dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("launch after status failure")
		return Terminal{}, nil
	}, o)
	if err == nil || worked || j.Records[taskID].State != "UNCERTAIN" || api.posts != 1 {
		t.Fatal("unsafe continuation", err, worked)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].State != "UNCERTAIN" {
		t.Fatal("uncertain reservation lost", err)
	}
	failure := j.Records[taskID].Failure
	if failure == nil || failure.Stage != "PREPARING_STATUS" || failure.Reason != "STATUS_UNAVAILABLE" {
		t.Fatal("safe failure classification missing", failure)
	}
	api.fail = false
	if err := o.finish(j, errStatusUnavailable, false); err != nil {
		t.Fatal("terminal-only status recovery failed", err)
	}
	if o.healthy() == nil || !strings.Contains(api.list[0].Body, "PREPARING_STATUS_STATUS_UNAVAILABLE") {
		t.Fatal("final update cleared admission failure or lost reason")
	}
}

func TestIdlePollSkipsGitAndBackoff(t *testing.T) {
	dir, p, j, head := fixture(t)
	t.Setenv("PATH", t.TempDir())
	api := &fakeRemote{p: p}
	if worked, err := runCycle(context.Background(), dir, p, j, api, success); err != nil || worked {
		t.Fatal("idle must not require Git", err)
	}
	api.list = []Comment{comment(p, head)}
	if _, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("launch without workspace check")
		return Terminal{}, nil
	}); err == nil {
		t.Fatal("workspace check skipped with task")
	}
	if pollDelay(0, 0) != 30*time.Second || pollDelay(1, 5) != 65*time.Second ||
		pollDelay(99, 5) != 120*time.Second {
		t.Fatal("invalid polling bound")
	}
}

func TestPublishedHistoryChangeHaltsIdle(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	if worked, err := runCycle(context.Background(), dir, p, j, api, success); err != nil || !worked {
		t.Fatal(err)
	}
	for _, variant := range []string{"task", "result", "missing"} {
		t.Run(variant, func(t *testing.T) {
			list := append([]Comment(nil), api.list...)
			switch variant {
			case "task":
				list[0].Body += "changed"
			case "result":
				list[1].Body += "changed"
			case "missing":
				list = list[:1]
			}
			bad := &fakeRemote{p: p, list: list}
			if _, err := runCycle(context.Background(), dir, p, j, bad, success); err == nil {
				t.Fatal("changed published evidence accepted")
			}
		})
	}
}

func TestLiveStatusBindingChangeHalts(t *testing.T) {
	dir, p, j, _ := observedFixture(t)
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	o, err := openLiveObserver(context.Background(), dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	api.list[0].Body = "other comment"
	patches := api.patches
	if err := o.beat(context.Background()); err == nil || api.patches != patches {
		t.Fatal("changed status overwritten")
	}
	if err := o.finish(j, errStatusUnavailable, false); err == nil || api.patches != patches {
		t.Fatal("terminal telemetry overwrote an identity conflict")
	}
}

type blockingStatusFixture struct {
	*statusFixture
	entered chan struct{}
	release chan struct{}
}

func (f *blockingStatusFixture) fetch(ctx context.Context, id int64) (Comment, error) {
	if f.entered != nil {
		close(f.entered)
		select {
		case <-ctx.Done():
			return Comment{}, ctx.Err()
		case <-f.release:
		}
	}
	return f.statusFixture.fetch(ctx, id)
}

func TestStatusGateHonorsTaskDeadline(t *testing.T) {
	dir, p, j, head := observedFixture(t)
	api := &blockingStatusFixture{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: p}}}
	o, err := openLiveObserver(context.Background(), dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	api.entered = make(chan struct{})
	api.release = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- o.beat(context.Background()) }()
	<-api.entered
	defer func() {
		close(api.release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	phaseDone := make(chan error, 1)
	go func() {
		phaseDone <- o.phase(ctx, j, "PREPARING", &Task{ID: taskID, BaseSHA: head}, "")
	}()
	select {
	case err := <-phaseDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected deadline while waiting for status writer", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("phase ignored deadline while heartbeat blocked")
	}
	// Neither poll metadata nor the health check may wait for network I/O.
	o.polled(1)
	if err := o.healthy(); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	phase := o.snapshot.Phase
	o.mu.Unlock()
	if phase != "STARTING" {
		t.Fatal("cancelled transition mutated phase", phase)
	}
}
