package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSupervisorPassSwitchesGrantsWithoutRestart(t *testing.T) {
	root, p, first, head := grantFixture(t)
	p.Issue++
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{first, second}
	tasks := []string{taskID, "6b90c027-ea3c-4b82-96d7-121220260013"}
	apis := map[string]*fakeRemote{}
	next, launches := 0, 0
	for n := range ids {
		_, grants, err := snapshotInventory(root)
		if err != nil {
			t.Fatal(err)
		}
		for k, g := range grants {
			if apis[g.Policy.GrantID] == nil {
				apis[g.Policy.GrantID] = &fakeRemote{p: g.Policy, postBase: 199 + 10*int64(k), list: []Comment{grantComment(g.Policy, head, tasks[k], 101+int64(k))}}
			}
		}
		worked, active, err := supervisorPass(context.Background(), grants, &next,
			func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
				if g.Policy.GrantID != ids[n] {
					t.Fatal("unexpected grant route")
				}
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, apis[g.Policy.GrantID],
					func(ctx context.Context, p Policy, task Task) (Terminal, error) {
						launches++
						return success(ctx, p, task)
					}, nil, prior)
			})
		if err != nil || !active || !worked {
			t.Fatalf("pass %d: %v %v %v", n, worked, active, err)
		}
	}
	if launches != 2 || apis[first].posts != 1 || apis[second].posts != 1 {
		t.Fatal("wrong execution/publication counts")
	}
	for _, id := range ids {
		if err := revokeGrant(root, id); err != nil {
			t.Fatal(err)
		}
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	worked, active, err := supervisorPass(context.Background(), grants, &next,
		func(context.Context, retainedGrant, *replayHistory) (bool, error) {
			t.Fatal("revoked grant polled")
			return false, nil
		})
	if err != nil || worked || active {
		t.Fatalf("revoked idle: %v %v %v", worked, active, err)
	}
}

func TestSupervisorExpiredGrantWaitsWithoutRemotePoll(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	grants[0].Policy.Expires = time.Now().Add(-time.Second)
	next := 0
	worked, active, err := supervisorPass(context.Background(), grants, &next,
		func(context.Context, retainedGrant, *replayHistory) (bool, error) {
			t.Fatal("expired grant polled")
			return false, nil
		})
	if err != nil || worked || active || grants[0].Dir != filepath.Join(root, "grant-"+id) {
		t.Fatalf("expired idle: %v %v %v", worked, active, err)
	}
}

func TestSupervisorCrashRequiresExplicitRecovery(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveLifecycle(root, daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := supervisorReady(root, i, grants); err == nil {
		t.Fatal("unclean supervisor restarted")
	}
}

type retiringRemote struct {
	fakeRemote
	retire func()
}

func (r *retiringRemote) comments(context.Context) ([]Comment, error) {
	r.retire()
	return nil, errors.New("canceled remote read")
}

func TestSupervisorRevocationDuringPollContinuesOtherGrant(t *testing.T) {
	root, p, first, head := grantFixture(t)
	p.Issue++
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	var visited []string
	worked, _, err := supervisorPass(context.Background(), grants, &next,
		func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
			visited = append(visited, g.Policy.GrantID)
			if g.Policy.GrantID == first {
				api := &retiringRemote{retire: func() {
					if err := stopState(g.Dir); err != nil {
						t.Fatal(err)
					}
				}}
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
					func(context.Context, Policy, Task) (Terminal, error) {
						t.Fatal("revoked grant launched")
						return Terminal{}, nil
					}, nil, prior)
			}
			api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 102)}}
			return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api, success, nil, prior)
		})
	if err != nil || !worked || len(visited) != 2 || visited[1] != second {
		t.Fatalf("other grant did not continue: %v %v %v", visited, worked, err)
	}
}

func TestSupervisorRevocationDuringExecutionBlocksOtherGrant(t *testing.T) {
	root, p, first, head := grantFixture(t)
	p.Issue++
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	next, launches := 0, 0
	_, _, err = supervisorPass(context.Background(), grants, &next,
		func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
			if g.Policy.GrantID != first {
				t.Fatal("other grant admitted after uncertain execution")
			}
			api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}
			return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
				func(context.Context, Policy, Task) (Terminal, error) {
					launches++
					if err := stopState(g.Dir); err != nil {
						t.Fatal(err)
					}
					return Terminal{}, context.Canceled
				}, nil, prior)
		})
	if err == nil || launches != 1 {
		t.Fatalf("uncertain execution not detected: %v %d", err, launches)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantHistory(grants, ""); err == nil {
		t.Fatal("durable uncertain record did not block admission")
	}
}

func TestSupervisorInvalidEnrollmentDoesNotPoisonExistingState(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	p.StateStorage = "volatile"
	if _, err := enrollGrant(root, p); err == nil {
		t.Fatal("invalid grant enrolled")
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatalf("invalid enrollment damaged inventory: %v", err)
	}
}

type retiringBootstrapRemote struct {
	fakePRRemote
	retire func()
}

func (r *retiringBootstrapRemote) discoverPR(context.Context, Policy, string) (int64, error) {
	r.retire()
	return 0, errors.New("canceled bootstrap read")
}

func TestSupervisorBootstrapRetirementContinuesOtherGrant(t *testing.T) {
	dir, p, _, head := bootstrapFixture(t)
	p.StateStorage = "persistent"
	root := dir + "-supervisor"
	first, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	p.Issue++
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	visited := []string{}
	worked, _, err := supervisorPass(context.Background(), grants, &next,
		func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
			visited = append(visited, g.Policy.GrantID)
			if g.Policy.GrantID == second {
				return false, nil
			}
			c := prTaskComment(g.Policy, head, taskID, "develop", 101)
			var fields map[string]any
			if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
				t.Fatal(err)
			}
			fields["grant_id"] = first
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			c.Body = joinComment(taskMarker, body, fixturePrompt(c.Body))
			api := &retiringBootstrapRemote{fakePRRemote: fakePRRemote{fakeRemote: fakeRemote{p: g.Policy, list: []Comment{c}}, head: head},
				retire: func() {
					if err := stopState(g.Dir); err != nil {
						t.Fatal(err)
					}
				}}
			return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
				func(context.Context, Policy, Task) (Terminal, error) {
					t.Fatal("bootstrap retirement launched task")
					return Terminal{}, nil
				}, nil, prior)
		})
	if err != nil || worked || len(visited) != 2 || visited[1] != second || len(grants[0].Journal.Records) != 0 {
		t.Fatalf("bootstrap retirement blocked other grant: %v %v %v", visited, worked, err)
	}
}
