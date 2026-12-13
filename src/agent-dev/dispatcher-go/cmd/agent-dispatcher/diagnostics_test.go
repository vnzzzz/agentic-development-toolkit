package main

import (
	"context"
	"testing"
	"time"
)

func TestPreparationBudgetIsExplicitAndBounded(t *testing.T) {
	dir, p, _, head := fixture(t)
	p.PreparationSeconds = 120
	if validatePolicy(p, dir) == nil {
		t.Fatal("legacy session accepted separate budget")
	}
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	if err := validatePolicy(p, dir); err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int64{-1, 301} {
		p.PreparationSeconds = seconds
		if validatePolicy(p, dir) == nil {
			t.Fatal("invalid preparation budget accepted")
		}
	}
}

func TestSeparatePreparationRetainsExecutionDeadline(t *testing.T) {
	old, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 1
	p.PreparationSeconds = 120
	dir := old + "-prep"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	worked, err := runCycle(context.Background(), dir, p, j, api, func(ctx context.Context, p Policy, t Task) (Terminal, error) {
		d, ok := ctx.Deadline()
		if !ok || time.Until(d) > time.Duration(t.Timeout)*time.Second || time.Until(d) < 5*time.Second || d.After(t.Expires) {
			t.Fatal("execution budget not bounded independently", d, t.Expires)
		}
		return success(ctx, p, t)
	})
	if err != nil || !worked || j.Records[taskID].State != "PUBLISHED" {
		t.Fatal(worked, err)
	}
}

func TestTaskFailureClassification(t *testing.T) {
	f := classifyTaskFailure("BRANCH_ACQUIRE", branchFailure("BRANCH_FETCH"), context.DeadlineExceeded, 30*time.Second)
	if f.Stage != "BRANCH_FETCH" || f.Reason != "DEADLINE" || f.ElapsedMS != 30000 {
		t.Fatal(f)
	}
	r := Record{State: "UNCERTAIN", Failure: f}
	if !validTaskFailure(r) {
		t.Fatal("known failure rejected")
	}
	f.Stage = "arbitrary raw data"
	if validTaskFailure(r) {
		t.Fatal("unbounded failure metadata accepted")
	}
}
