package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func branchComment(p Policy, head, branch string) Comment {
	c := comment(p, head)
	var fields map[string]any
	_ = json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields)
	fields["branch"] = branch
	b, _ := json.Marshal(fields)
	c.Body = joinComment(taskMarker, b, fixturePrompt(c.Body))
	return c
}

func TestApprovedBranchScope(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedBranches = []string{"main", "fix/"}
	p.MaxTasks = 3
	if err := validateSession(p); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main", "fix/502", "fix/nested/topic"} {
		c := branchComment(p, head, name)
		if _, err := parseTask(c, p, strings.Repeat("a", 40), time.Now()); err != nil {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{"main-other", "fix", "fix/", "fix/../main", "fix/a:b", "fix/a.lock", "-option", "fix/*", "refs/heads/main", "fix//a"} {
		if _, err := parseTask(branchComment(p, head, name), p, head, time.Now()); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if _, err := parseTask(comment(p, head), p, head, time.Now()); err == nil {
		t.Fatal("accepted branchless task")
	}
	p.ApprovedHeads = []string{head}
	if err := validateSession(p); err == nil {
		t.Fatal("accepted mixed catalog")
	}
	p.ApprovedHeads = nil
	p.ApprovedBranches = nil
	if _, err := parseTask(branchComment(p, head, "main"), p, head, time.Now()); err == nil {
		t.Fatal("branch task accepted in fixed mode")
	}
}

func TestFetchBranchRequiresExactProofAndReadback(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedBranches = []string{"fix/"}
	p.MaxTasks = 1
	task := Task{ID: taskID, BaseSHA: head, Branch: "fix/test"}
	proof := branchReference{Ref: "refs/heads/fix/test"}
	proof.Object.Type = "commit"
	proof.Object.SHA = head
	for _, tc := range []struct {
		name, rewrite, existing, fetched string
		wrongProof, failFetch            bool
		wantCalls                        int
	}{
		{name: "success", wantCalls: 4},
		{name: "wrong-proof", wrongProof: true, wantCalls: 0},
		{name: "rewrite", rewrite: "https://example.invalid/repo", wantCalls: 1},
		{name: "existing", existing: "refs/agent-dispatcher/" + taskID, wantCalls: 2},
		{name: "failed-fetch", failFetch: true, wantCalls: 3},
		{name: "moved", fetched: strings.Repeat("b", 40), wantCalls: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := proof
			if tc.wrongProof {
				pr.Object.SHA = strings.Repeat("b", 40)
			}
			calls := 0
			git := func(_ context.Context, mode string, args ...string) ([]byte, error) {
				calls++
				switch args[0] {
				case "ls-remote":
					if tc.rewrite != "" {
						return []byte(tc.rewrite), nil
					}
					return []byte("https://github.com/example/repo.git"), nil
				case "for-each-ref":
					return []byte(tc.existing), nil
				case "fetch":
					if mode != "fetch" || args[len(args)-2] != "https://github.com/example/repo.git" ||
						args[len(args)-1] != proof.Ref+":refs/agent-dispatcher/"+taskID ||
						!strings.Contains(strings.Join(args, " "), "--no-write-fetch-head --no-auto-maintenance --refmap=") {
						t.Fatal("unexpected fetch arguments", args)
					}
					if tc.failFetch {
						return nil, errors.New("fixture failure")
					}
					return nil, nil
				case "rev-parse":
					if tc.fetched != "" {
						return []byte(tc.fetched), nil
					}
					return []byte(head), nil
				default:
					t.Fatal("unexpected Git call", args)
					return nil, nil
				}
			}
			err := fetchBranch(context.Background(), p, task, task.Branch, pr, git)
			if (err == nil) != (tc.name == "success") || calls != tc.wantCalls {
				t.Fatal(err, calls)
			}
		})
	}
}

type branchRemoteFixture struct {
	*fakeRemote
	acquire func(context.Context, Policy, Task) error
}

func (f branchRemoteFixture) acquireBranch(ctx context.Context, p Policy, t Task) error {
	return f.acquire(ctx, p, t)
}

func TestBranchAcquisitionAfterReservation(t *testing.T) {
	old, p, _, head := fixture(t)
	p.ApprovedBranches = []string{"main"}
	p.MaxTasks = 1
	dir := old + "-branch"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	api := branchRemoteFixture{
		fakeRemote: &fakeRemote{p: p, list: []Comment{branchComment(p, head, "main")}},
		acquire: func(_ context.Context, _ Policy, task Task) error {
			_, saved, err := loadState(dir)
			if err != nil || saved.Records[task.ID].State != "RESERVED" {
				t.Fatal("acquisition before durable reservation", err)
			}
			// The commit is already present in this fixture. No real remote.
			return nil
		},
	}
	worked, err := runCycle(context.Background(), dir, p, j, api, success)
	if err != nil || !worked || api.posts != 1 || !taskLimitReached(p, j) {
		t.Fatal(worked, err, api.posts)
	}
}
