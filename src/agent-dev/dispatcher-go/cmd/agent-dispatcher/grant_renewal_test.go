package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestGrantRenewalPreviewApprovalAndReplay(t *testing.T) {
	root, _, id, head := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}
	if worked, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api, success, nil, nil); err != nil || !worked {
		t.Fatal("source task failed", err)
	}
	expiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	if _, _, err := renewGrant(root, id, expiry, 4, 0, ""); err == nil {
		t.Fatal("active source renewed")
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := grantJournalDigest(grants[0])
	if err != nil {
		t.Fatal(err)
	}
	plan, newID, err := renewGrant(root, id, expiry, 4, 0, "")
	if err != nil || newID != "" || plan.After != api.list[1].ID || plan.ApprovalSHA == "" {
		t.Fatal("invalid preview", plan, newID, err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("preview wrote state", err)
	}
	for _, args := range []struct {
		expiry time.Time
		tasks  int
		after  int64
	}{{expiry.Add(time.Hour), 4, 0}, {expiry, 5, 0}, {expiry, 4, plan.After + 1}, {expiry, 4, plan.After - 1}} {
		if _, _, err := renewGrant(root, id, args.expiry, args.tasks, args.after, plan.ApprovalSHA); err == nil {
			t.Fatal("changed renewal accepted")
		}
	}
	_, newID, err = renewGrant(root, id, expiry, 4, 0, plan.ApprovalSHA)
	if err != nil || newID == "" || newID == id {
		t.Fatal("renewal failed", newID, err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 2 {
		t.Fatal("missing new grant", err)
	}
	after, err := grantJournalDigest(grants[0])
	if err != nil || after != before || allowed(grants[0].Dir, grants[0].Policy) {
		t.Fatal("source changed or reopened", err)
	}
	want := grants[0].Policy
	want.GrantID, want.Expires, want.MaxTasks, want.After = newID, expiry, 4, plan.After
	wantBytes, _ := json.Marshal(want)
	gotBytes, _ := json.Marshal(grants[1].Policy)
	if string(wantBytes) != string(gotBytes) || !allowed(grants[1].Dir, grants[1].Policy) {
		t.Fatal("renewal changed scope or is not eligible")
	}
	if _, _, err := renewGrant(root, id, expiry, 4, 0, plan.ApprovalSHA); err == nil {
		t.Fatal("approval replay enrolled duplicate")
	}
}

func TestGrantRenewalRejectsUnresolvedOrStoppedRoot(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour)
	plan, _, err := renewGrant(root, id, expiry, 4, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := transition(g.Dir, g.Journal, Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "RESERVED"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := renewGrant(root, id, expiry, 4, 0, plan.ApprovalSHA); err == nil {
		t.Fatal("unresolved history bypassed")
	}
	root2, _, id2, _ := grantFixture(t)
	if err := revokeGrant(root2, id2); err != nil {
		t.Fatal(err)
	}
	if err := stopState(root2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := renewGrant(root2, id2, expiry, 4, 0, ""); err == nil {
		t.Fatal("stopped root renewed")
	}
}

func TestManagedPolicyExampleRequiresExplicitApproval(t *testing.T) {
	p, err := policyExample("supervisor")
	if err != nil || p.StateStorage != "persistent" || p.ExecutionBudget != "grant" ||
		!p.LiveStatus || p.MaxTasks < 1 || p.GrantID != "" || time.Now().Before(p.Expires) {
		t.Fatal("managed example is not an expired bounded template", err)
	}
}
