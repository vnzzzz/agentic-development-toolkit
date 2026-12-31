package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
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

func TestGrantRenewalNeedsAnActiveSlotOnly(t *testing.T) {
	root, p, id, _ := grantFixture(t)
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	others := seedGrants(t, root, p, maxActiveGrants, false)
	expiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	before := rootState(t, root)
	if _, _, err := renewGrant(root, id, expiry, 4, 0, ""); err == nil || rootState(t, root) != before {
		t.Fatal("renewed without an active slot", err)
	}
	if err := revokeGrant(root, others[0]); err != nil {
		t.Fatal(err)
	}
	plan, _, err := renewGrant(root, id, expiry, 4, 0, "")
	if err != nil || plan.SlotsRemaining != 1 || plan.Enrollable != 1 {
		t.Fatal(plan.SlotsRemaining, plan.Enrollable, err)
	}
	if _, newID, err := renewGrant(root, id, expiry, 4, 0, plan.ApprovalSHA); err != nil || newID == "" {
		t.Fatal("33 retained grants prevented renewal", err)
	}
}

func TestManagedPolicyExampleRequiresExplicitApproval(t *testing.T) {
	p, err := policyExample("supervisor")
	if err != nil || p.StateStorage != "persistent" || p.ExecutionBudget != "grant" ||
		!p.LiveStatus || p.MaxTasks < 1 || p.GrantID != "" || time.Now().Before(p.Expires) {
		t.Fatal("managed example is not an expired bounded template", err)
	}
}

func TestDynamicGrantRenewalFreshNamespaceAndHistory(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	root := filepath.Dir(dir)
	oldBranch := dynamicNamespace(p) + taskID
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{oldBranch: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	ctx := context.Background()
	api.postBase = 200
	api.list = append(api.list, catalogPRComment(t, p, oldBranch, head, taskID, "develop", 101))
	if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("old bootstrap failed", err)
	}
	api.prs[oldBranch] = 101
	api.postBase = 400
	continuation := "6b90c027-ea3c-4b82-96d7-121220260181"
	api.list = append(api.list, catalogPRComment(t, p, oldBranch, api.heads[oldBranch], continuation, "develop", 301))
	if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("old PR continuation failed", err)
	}
	expiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	if _, _, err := renewGrant(root, p.GrantID, expiry, 4, 0, ""); err == nil {
		t.Fatal("active dynamic grant renewed")
	}
	if err := revokeGrant(root, p.GrantID); err != nil {
		t.Fatal(err)
	}
	_, old, err := snapshotInventory(root)
	if err != nil || len(old) != 1 || old[0].Journal.BoundPRs[oldBranch] != 101 {
		t.Fatal("source binding missing", err)
	}
	before, err := grantJournalDigest(old[0])
	if err != nil {
		t.Fatal(err)
	}
	plan, id, err := renewGrant(root, p.GrantID, expiry, 4, 0, "")
	if err != nil || id != "" || plan.SourceNamespace != dynamicNamespace(p) ||
		!reflect.DeepEqual(plan.DynamicWorkItems, p.DynamicWorkItems) ||
		plan.After != api.list[len(api.list)-1].ID || plan.ApprovalSHA == "" {
		t.Fatal("incorrect dynamic preview", plan, err)
	}
	if _, _, err := renewGrant(root, p.GrantID, expiry, 1, 0, ""); err == nil {
		t.Fatal("task cap smaller than work-item cap accepted")
	}
	if _, _, err := renewGrant(root, p.GrantID, expiry, 5, 0, plan.ApprovalSHA); err == nil {
		t.Fatal("changed approval accepted")
	}
	_, id, err = renewGrant(root, p.GrantID, expiry, 4, 0, plan.ApprovalSHA)
	if err != nil || id == "" || id == p.GrantID {
		t.Fatal("dynamic renewal failed", id, err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 {
		t.Fatal("missing renewed grant", err)
	}
	after, err := grantJournalDigest(grants[0])
	if err != nil || after != before || !reflect.DeepEqual(old[0].Policy, grants[0].Policy) || allowed(dir, p) {
		t.Fatal("old authorization changed", err)
	}
	fresh := grants[1]
	want := p
	want.GrantID, want.Expires, want.MaxTasks, want.After = id, expiry, 4, plan.After
	if !reflect.DeepEqual(fresh.Policy, want) || dynamicNamespace(fresh.Policy) == dynamicNamespace(p) ||
		len(fresh.Journal.DynamicItems) != 0 || len(fresh.Journal.BoundPRs) != 0 || len(fresh.Journal.Records) != 0 {
		t.Fatal("renewal transferred old publication authority")
	}
	if _, _, err := renewGrant(root, p.GrantID, expiry, 4, 0, plan.ApprovalSHA); err == nil {
		t.Fatal("approval replay accepted")
	}
	newID := "6b90c027-ea3c-4b82-96d7-121220260182"
	if err := checkDynamicAdmission(fresh.Policy, fresh.Journal, Task{ID: newID, Branch: oldBranch, Profile: "develop", BaseSHA: api.heads[oldBranch]}); err == nil {
		t.Fatal("old namespace writable under renewed grant")
	}
	newBranch := dynamicNamespace(fresh.Policy) + newID
	api.p, api.dir = fresh.Policy, fresh.Dir
	api.heads[newBranch] = head
	api.postBase = 600
	api.list = append(api.list, catalogPRComment(t, fresh.Policy, newBranch, head, newID, "develop", 501))
	prior, err := grantHistory(grants, id)
	if err != nil {
		t.Fatal(err)
	}
	if worked, err := runCycleWithHistory(ctx, fresh.Dir, fresh.Policy, fresh.Journal, api, execute, nil, prior); err != nil || !worked {
		t.Fatal("fresh work item failed", err)
	}
	if len(api.pushes) != 3 || api.pushes[2].Branch != newBranch || fresh.Journal.Records[newID].State != "PUBLISHED" {
		t.Fatal("fresh work item was not independently published")
	}
}

func TestGrantRenewalStillRejectsStaticPublication(t *testing.T) {
	dir, p, _, _ := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	root := dir + "-static"
	id, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := renewGrant(root, id, time.Now().Add(time.Hour), 4, 0, ""); err == nil {
		t.Fatal("static publication implicitly renewed")
	}
}
