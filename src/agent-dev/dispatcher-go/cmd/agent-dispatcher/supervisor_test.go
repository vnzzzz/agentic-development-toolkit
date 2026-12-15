package main

import (
	"context"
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
