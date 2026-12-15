package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func budgetComment(t *testing.T, p Policy, head string, changes func(map[string]any)) Comment {
	t.Helper()
	c := grantComment(p, head, taskID, 101)
	var fields map[string]any
	if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "timeout_seconds")
	delete(fields, "expires_at")
	if changes != nil {
		changes(fields)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	c.Body = joinComment(taskMarker, data, commandPrompt(Task{Profile: "check", BaseSHA: head}))
	return c
}

func TestGrantLifetimeWireAndLegacyBounds(t *testing.T) {
	_, p, _, head := fixture(t)
	p.GrantID = "0123456789abcdef0123456789abcdef"
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.StateStorage = "persistent"
	p.ExecutionBudget = "grant"
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", Argv: []string{"/bin/true"}}}
	now := time.Now()
	if err := validateCatalog(p); err != nil {
		t.Fatal(err)
	}
	makeTask := func(change func(map[string]any)) Comment {
		return budgetComment(t, p, head, func(fields map[string]any) {
			fields["profile"] = "check"
			if change != nil {
				change(fields)
			}
		})
	}
	got, err := parseTask(makeTask(nil), p, head, now)
	if err != nil || got.Timeout != 0 || !got.Expires.Equal(p.Expires) {
		t.Fatalf("lifetime defaults: %v %v", got.Timeout, err)
	}
	for _, change := range []func(map[string]any){
		func(f map[string]any) { f["timeout_seconds"] = 0 },
		func(f map[string]any) { f["timeout_seconds"] = -1 },
		func(f map[string]any) { f["timeout_seconds"] = "60" },
		func(f map[string]any) { f["timeout_seconds"] = 14401 },
		func(f map[string]any) { f["expires_at"] = "not a time" },
		func(f map[string]any) { f["expires_at"] = p.Expires.Add(time.Hour).Format(time.RFC3339Nano) },
		func(f map[string]any) { f["expires_at"] = now.Add(-time.Minute).Format(time.RFC3339Nano) },
		func(f map[string]any) { delete(f, "priority"); f["unknown"] = 0 },
		func(f map[string]any) { delete(f, "base_sha"); f["unknown"] = head },
	} {
		if _, err := parseTask(makeTask(change), p, head, now); err == nil {
			t.Fatal("invalid task accepted")
		}
	}
	spec := p.Profiles["check"]
	spec.MaxSeconds = 60
	p.Profiles["check"] = spec
	got, err = parseTask(makeTask(nil), p, head, now)
	if err != nil || got.Timeout != 60 {
		t.Fatal("local cap lost", err)
	}
	if _, err := parseTask(makeTask(func(f map[string]any) { f["timeout_seconds"] = 61 }), p, head, now); err == nil {
		t.Fatal("local cap exceeded")
	}
	got, err = parseTask(makeTask(func(f map[string]any) {
		f["timeout_seconds"] = 1
		f["expires_at"] = now.Add(time.Minute).Format(time.RFC3339Nano)
	}), p, head, now)
	if err != nil || got.Timeout != 1 || !got.Expires.Equal(now.Add(time.Minute)) {
		t.Fatal("narrower limits not preserved", err)
	}
	p.ExecutionBudget = ""
	if _, err := parseTask(makeTask(nil), p, head, now); err == nil {
		t.Fatal("old policy accepted omitted limits")
	}
	if profileTimeoutLimit(p, ExecutionProfile{Mode: "goal-readonly"}) != 120 {
		t.Fatal("legacy default changed")
	}
}

func TestGrantLifetimeFixedCommand(t *testing.T) {
	dir, p, _, head := fixture(t)
	p.StateStorage = "persistent"
	p.ExecutionBudget = "grant"
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", Argv: []string{"/bin/true"}}}
	root := dir + "-budget"
	id, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 || grants[0].Policy.GrantID != id {
		t.Fatal("inventory", err)
	}
	g := grants[0]
	c := budgetComment(t, g.Policy, head, func(f map[string]any) { f["profile"] = "check" })
	api := &fakeRemote{p: g.Policy, list: []Comment{c}}
	worked, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api,
		func(ctx context.Context, p Policy, task Task) (Terminal, error) {
			deadline, ok := ctx.Deadline()
			if !ok || !deadline.Equal(p.Expires) || task.Timeout != 0 {
				t.Fatal("execution did not inherit grant deadline")
			}
			return execute(ctx, p, task)
		}, nil, nil)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal("lifetime command", worked, err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || grants[0].Journal.Records[taskID].State != "PUBLISHED" {
		t.Fatal("not durably published", err)
	}
}

func TestGrantLifetimeBudgetSeparation(t *testing.T) {
	now := time.Now()
	p := Policy{ExecutionBudget: "grant", Expires: now.Add(time.Hour)}
	task := Task{Timeout: 1, Expires: p.Expires}
	if preparationBudget(p, task) != 120 {
		t.Fatal("short worker cap consumed preparation")
	}
	parent, cancel := context.WithDeadline(context.Background(), p.Expires)
	defer cancel()
	worker, stop := executionContext(parent, task.Timeout)
	defer stop()
	deadline, ok := worker.Deadline()
	if !ok || time.Until(deadline) > time.Second || workerTimeout(worker, p, task) > time.Second {
		t.Fatal("explicit worker limit lost")
	}
	lifetime, stopLifetime := executionContext(parent, 0)
	defer stopLifetime()
	deadline, ok = lifetime.Deadline()
	if !ok || !deadline.Equal(p.Expires) {
		t.Fatal("lifetime context lost expiry")
	}
	cancel()
	if lifetime.Err() == nil || worker.Err() == nil {
		t.Fatal("cancellation did not propagate")
	}
	p.ExecutionBudget = ""
	if preparationBudget(p, task) != 1 {
		t.Fatal("legacy preparation behavior changed")
	}
}

type slowBudgetReaction struct {
	*fakeRemote
	rocketFinished bool
}

func (r *slowBudgetReaction) react(ctx context.Context, _ int64, name string) error {
	if name != "rocket" {
		return nil
	}
	// Deliberately exceed the one-second worker budget before launch.
	timer := time.NewTimer(1100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		r.rocketFinished = true
		return nil
	}
}

func TestGrantLifetimeShortBudgetStartsAfterPreparation(t *testing.T) {
	dir, p, _, head := fixture(t)
	p.StateStorage = "persistent"
	p.ExecutionBudget = "grant"
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", Argv: []string{"/bin/true"}}}
	root := dir + "-short-budget"
	if _, err := initSupervisor(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("inventory", err)
	}
	g := grants[0]
	c := budgetComment(t, g.Policy, head, func(f map[string]any) {
		f["profile"] = "check"
		f["timeout_seconds"] = 1
	})
	api := &slowBudgetReaction{fakeRemote: &fakeRemote{p: g.Policy, list: []Comment{c}}}
	worked, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api,
		func(ctx context.Context, p Policy, task Task) (Terminal, error) {
			if !api.rocketFinished || ctx.Err() != nil || task.Timeout != 1 {
				t.Fatal("pre-launch work consumed the worker budget")
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second {
				t.Fatal("worker cap lost")
			}
			code := 0
			return Terminal{Result: "synthetic command result", CommandExit: &code}, nil
		}, nil, nil)
	if err != nil || !worked || api.posts != 1 {
		t.Fatal("separate worker budget", worked, err)
	}
}
