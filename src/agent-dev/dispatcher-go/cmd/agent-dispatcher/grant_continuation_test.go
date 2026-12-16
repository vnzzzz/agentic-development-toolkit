package main

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSelectedDynamicContinuationRenewal(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	root := filepath.Dir(dir)
	second := "6b90c027-ea3c-4b82-96d7-121220260211"
	a, b := dynamicNamespace(p)+taskID, dynamicNamespace(p)+second
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{a: head, b: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	ids := []string{taskID, second, "6b90c027-ea3c-4b82-96d7-121220260212", "6b90c027-ea3c-4b82-96d7-121220260213"}
	ctx := context.Background()
	for i, branch := range []string{a, b, a, b} {
		if i >= 2 {
			api.prs[branch] = int64(100 + i)
		}
		api.postBase = int64(200 + i*200)
		api.list = append(api.list, catalogPRComment(t, p, branch, api.heads[branch], ids[i], "develop", int64(101+i*200)))
		if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || !worked {
			t.Fatal("source work failed", i, err)
		}
		var err error
		p, j, err = loadHistory(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	expiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	prove := func(_ retainedGrant, selected []continuedPR) (map[int64]string, error) {
		// Remote preflight must not hold inventory.lock.
		if _, _, err := snapshotInventory(root); err != nil {
			return nil, err
		}
		result := map[int64]string{}
		for _, q := range selected {
			result[q.Binding.PR] = api.heads[q.Binding.Branch]
		}
		return result, nil
	}
	if _, _, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, "", []int64{102}, prove); err == nil {
		t.Fatal("active source renewed")
	}
	if err := revokeGrant(root, p.GrantID); err != nil {
		t.Fatal(err)
	}
	_, old, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	before, err := grantJournalDigest(old[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]int64{{102, 102}, {999}, {0}} {
		if _, _, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, "", bad, prove); err == nil {
			t.Fatal("invalid selection accepted", bad)
		}
	}
	plan, id, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, "", []int64{102}, prove)
	if err != nil || id != "" || len(plan.ContinuedPRs) != 1 || plan.ContinuedPRs[0].Binding.Branch != a ||
		plan.ContinuedPRs[0].Head != api.heads[a] {
		t.Fatal("incorrect continuation preview", plan, err)
	}
	if _, _, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, plan.ApprovalSHA, []int64{103}, prove); err == nil {
		t.Fatal("changed selection accepted")
	}
	drift := func(retainedGrant, []continuedPR) (map[int64]string, error) {
		return map[int64]string{102: head}, nil
	}
	if _, _, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, plan.ApprovalSHA, []int64{102}, drift); err == nil {
		t.Fatal("head drift accepted")
	}
	_, id, err = renewGrantContinuing(root, p.GrantID, expiry, 6, 0, plan.ApprovalSHA, []int64{102}, prove)
	if err != nil || id == "" || id == p.GrantID {
		t.Fatal("selected renewal failed", err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 {
		t.Fatal("new grant unavailable", err)
	}
	after, err := grantJournalDigest(grants[0])
	fresh := grants[1]
	if err != nil || after != before || !reflect.DeepEqual(old[0].Policy, grants[0].Policy) ||
		len(fresh.Journal.Records) != 0 || len(fresh.Journal.DynamicItems) != 0 ||
		len(fresh.Policy.PRPublications) != 1 || fresh.Policy.PRPublications[0].PR != 102 ||
		publicationTask(fresh.Policy, Task{Branch: b, Profile: "develop"}) ||
		dynamicNamespace(fresh.Policy) == dynamicNamespace(p) {
		t.Fatal("renewal transferred unselected scope or history", err)
	}
	if _, _, err := renewGrantContinuing(root, p.GrantID, expiry, 6, 0, plan.ApprovalSHA, []int64{102}, prove); err == nil {
		t.Fatal("duplicate approval accepted")
	}
	next := "6b90c027-ea3c-4b82-96d7-121220260214"
	newBranch := dynamicNamespace(fresh.Policy) + next
	api.p, api.dir = fresh.Policy, fresh.Dir
	api.heads[newBranch] = head
	prior, err := grantHistory(grants, id)
	if err != nil {
		t.Fatal(err)
	}
	for i, branch := range []string{a, newBranch} {
		task := next
		if i == 0 {
			task = "6b90c027-ea3c-4b82-96d7-121220260215"
		}
		api.postBase = int64(1200 + i*200)
		api.list = append(api.list, catalogPRComment(t, fresh.Policy, branch, api.heads[branch], task, "develop", int64(1101+i*200)))
		if worked, err := runCycleWithHistory(ctx, fresh.Dir, fresh.Policy, fresh.Journal, api, execute, nil, prior); err != nil || !worked {
			t.Fatal("continued/fresh work failed", i, err)
		}
	}
	if len(api.pushes) != 6 || api.pushes[4].PR != 102 || api.pushes[5].Branch != newBranch {
		t.Fatal("wrong continued/fresh publication")
	}
}

func TestStaticContinuationBindsObservedHead(t *testing.T) {
	dir, p, _, head := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	root := dir + "-continue-static"
	source, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, source); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour)
	observed := head
	prove := func(retainedGrant, []continuedPR) (map[int64]string, error) {
		return map[int64]string{p.PRPublication.PR: observed}, nil
	}
	selection := []int64{p.PRPublication.PR}
	plan, _, err := renewGrantContinuing(root, source, expiry, 4, 0, "", selection, prove)
	if err != nil || plan.ContinuedPRs[0].Head != head {
		t.Fatal("static preview failed", err)
	}
	observed = "1111111111111111111111111111111111111111"
	if _, _, err := renewGrantContinuing(root, source, expiry, 4, 0, plan.ApprovalSHA, selection, prove); err == nil {
		t.Fatal("changed observed head accepted")
	}
	observed = head
	_, id, err := renewGrantContinuing(root, source, expiry, 4, 0, plan.ApprovalSHA, selection, prove)
	if err != nil || id == "" {
		t.Fatal("static renewal failed", err)
	}
}
