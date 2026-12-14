package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTransportRetryMethodAndMetrics(t *testing.T) {
	for _, tc := range []struct {
		method string
		reason string
		want   int
	}{
		{"GET", "CLI_EXIT", 2},
		{"GET", "INVALID_RESPONSE", 1},
		{"POST", "DEADLINE", 1},
		{"PATCH", "PROCESS_UNCERTAIN", 1},
	} {
		t.Run(tc.method+"_"+tc.reason, func(t *testing.T) {
			stats := &transportStats{}
			n := 0
			err := withReadRetry(context.Background(), tc.method, stats, func(context.Context) error {
				n++
				if n == 1 {
					f := &transportFailure{Method: tc.method, Reason: tc.reason}
					if tc.reason == "CLI_EXIT" {
						f.ExitCode = 1
					}
					return f
				}
				return nil
			})
			s := stats.snapshot()
			if n != tc.want || s.Attempts != int64(tc.want) || s.Failures != 1 || s.Retries != int64(tc.want-1) ||
				(err == nil) != (tc.want == 2) || !validTransportSummary(s) {
				t.Fatal(n, s, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := withReadRetry(ctx, "GET", nil, func(context.Context) error {
		t.Fatal("cancelled transport executed")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type delayedResultRemote struct {
	*fakeRemote
	hidden int
}

func (f *delayedResultRemote) comments(ctx context.Context) ([]Comment, error) {
	all, err := f.fakeRemote.comments(ctx)
	if err != nil || f.hidden == 0 || f.posts == 0 {
		return all, err
	}
	f.hidden--
	var visible []Comment
	for _, c := range all {
		if !strings.HasPrefix(c.Body, resultMarker) {
			visible = append(visible, c)
		}
	}
	return visible, nil
}

func TestPublicationDelayedVisibilityAndLostResponse(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &delayedResultRemote{fakeRemote: &fakeRemote{p: p, list: []Comment{comment(p, head)}, lost: true, committed: true}, hidden: 2}
	worked, err := runCycle(context.Background(), dir, p, j, api, success)
	if err != nil || !worked || api.posts != 1 || j.Records[taskID].State != "PUBLISHED" {
		t.Fatal("delayed result was not reconciled", worked, err, api.posts)
	}
}

func TestPublicationAbsentAndExplicitGetOnlyRecovery(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}, lost: true}
	worked, err := runCycle(context.Background(), dir, p, j, api, success)
	if err == nil || worked || api.posts != 1 {
		t.Fatal("missing result accepted", worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := j.Records[taskID]
	if r.State != "PUBLISHING" || r.Failure == nil || r.Failure.Stage != "RESULT_POST" {
		t.Fatal("durable publication diagnosis missing", r.State, r.Failure)
	}
	if err := reconcilePending(context.Background(), dir, j, p, api); !errors.Is(err, errResultAbsent) || api.posts != 1 {
		t.Fatal("unobserved result retried or accepted", err, api.posts)
	}
	// Simulate late appearance of the original exact POST, not a second POST.
	c := Comment{ID: 201, Body: r.Body, IssueURL: issueURL(p), Created: "x", Updated: "x"}
	c.User.ID = p.Publisher
	api.list = append(api.list, c)
	if err := reconcilePending(context.Background(), dir, j, p, api); err != nil || api.posts != 1 {
		t.Fatal("GET-only recovery failed", err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].State != "PUBLISHED" || j.Records[taskID].Failure != nil {
		t.Fatal("reconciled state invalid", err)
	}
}

func TestPublicationTaskEditBlocksPost(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(ctx context.Context, worker Policy, task Task) (Terminal, error) {
		api.list[0].Body += " edited"
		return success(ctx, worker, task)
	})
	if worked || !errors.Is(err, errResultConflict) || api.posts != 0 {
		t.Fatal("edited task published", worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil || j.Records[taskID].State != "READY" || j.Records[taskID].Failure == nil ||
		j.Records[taskID].Failure.Reason != "IDENTITY_CONFLICT" {
		t.Fatal("preflight diagnosis missing", err)
	}
}

type lostPatchRemote struct {
	*statusFixture
	lost bool
}

func (f *lostPatchRemote) patchStatus(ctx context.Context, id int64, body string) (Comment, error) {
	c, err := f.statusFixture.patchStatus(ctx, id, body)
	if err == nil && f.lost {
		return Comment{}, errors.New("lost PATCH response")
	}
	return c, err
}

func TestLostStatusPatchExactReadback(t *testing.T) {
	dir, p, j, head := observedFixture(t)
	api := &lostPatchRemote{statusFixture: &statusFixture{fakeRemote: &fakeRemote{p: p}}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	api.lost = true
	before := api.patches
	if err := o.phase(ctx, j, "PREPARING", &Task{ID: taskID, BaseSHA: head}, ""); err != nil ||
		o.healthy() != nil || api.patches != before+1 {
		t.Fatal("lost PATCH not reconciled exactly once", err, api.patches)
	}
}

func TestReadOnlyExplicitBounds(t *testing.T) {
	p := Policy{Profile: "goal-readonly"}
	if profileSeconds(p) != 120 {
		t.Fatal("legacy defaults changed")
	}
	p.MaxSeconds = 3600
	args, err := claudeArgs(p, Task{Profile: p.Profile, Timeout: 1800, Prompt: "Inspect"})
	if err != nil || strings.Contains(strings.Join(args, " "), "--max-turns") {
		t.Fatal("explicit bounds rejected", err)
	}
	p.ValidationCommands = []string{"git status"}
	if validateProfile(p) == nil {
		t.Fatal("read-only command escalation")
	}
	p.ValidationCommands = nil
	for _, seconds := range []int64{-1, 14401} {
		p.MaxSeconds = seconds
		if validateProfile(p) == nil {
			t.Fatal("invalid time bound accepted", seconds)
		}
	}
}
