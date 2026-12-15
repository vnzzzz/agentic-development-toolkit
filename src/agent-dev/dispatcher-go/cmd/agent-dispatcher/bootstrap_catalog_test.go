package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type bootstrapCatalogRemote struct {
	catalogPRRemote
	prs map[string]int64
}

func (f *bootstrapCatalogRemote) discoverPR(ctx context.Context, p Policy, expected string) (int64, error) {
	head, err := f.prHead(ctx, p)
	if err != nil || !bootstrapMode(p) || head != expected {
		return 0, errors.New("bootstrap identity mismatch")
	}
	return f.prs[p.PRPublication.Branch], nil
}

func bootstrapCatalogFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	dir, p, _, head := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	p.LiveStatus, p.PublishScope = true, true
	p.ApprovedBranches = []string{"feat/", "main"}
	p.PRPublications = []PRPublication{
		{Branch: "feat/work", Base: "main", Profiles: []string{"develop"}, BootstrapHead: head},
		{Branch: "feat/other", Base: "main", Profiles: []string{"develop"}, BootstrapHead: head},
		{PR: 103, Branch: "feat/existing", Base: "main", Profiles: []string{"develop"}},
	}
	p.PRPublication = nil
	p.MaxTasks = 6
	root := dir + "-bootstrap-catalog"
	if _, err := initSupervisor(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("catalog not retained", err)
	}
	g := grants[0]
	return g.Dir, g.Policy, g.Journal, head
}

func TestBootstrapCatalogInterleavingAndWait(t *testing.T) {
	dir, p, j, head := bootstrapCatalogFixture(t)
	api := &bootstrapCatalogRemote{
		catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{"feat/work": head, "feat/other": head, "feat/existing": head}},
		prs:             map[string]int64{},
	}
	ctx := context.Background()
	ids := []string{taskID, "6b90c027-ea3c-4b82-96d7-121220260141", "6b90c027-ea3c-4b82-96d7-121220260142",
		"6b90c027-ea3c-4b82-96d7-121220260143", "6b90c027-ea3c-4b82-96d7-121220260144"}
	appendTask := func(n int, branch string, comment int64) {
		api.list = append(api.list, catalogPRComment(t, p, branch, api.heads[branch], ids[n], "develop", comment))
	}
	step := func(n, posts int, pr int64) {
		t.Helper()
		api.postBase = int64(1000 + posts*1000)
		if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || !worked || api.posts != posts {
			t.Fatal("bootstrap catalog task failed", n, err)
		}
		old := p
		var err error
		p, j, err = loadHistory(dir)
		if err != nil || !reflect.DeepEqual(old, p) {
			t.Fatal("policy changed", err)
		}
		rec := j.Records[ids[n]]
		if rec.State != "PUBLISHED" || rec.Advance == nil || rec.Advance.PR != pr {
			t.Fatal("wrong work item binding", rec)
		}
	}
	appendTask(0, "feat/work", 101)
	step(0, 1, 0)
	// Continuation of A waits for its PR; B can bootstrap meanwhile.
	appendTask(1, "feat/work", 3101)
	appendTask(2, "feat/other", 3102)
	step(2, 2, 0)
	if _, ok := j.Records[ids[1]]; ok {
		t.Fatal("waiting branch reserved")
	}
	api.prs["feat/other"] = 102
	appendTask(3, "feat/other", 4101)
	step(3, 3, 102)
	api.prs["feat/work"] = 101
	step(1, 4, 101)
	appendTask(4, "feat/existing", 6101)
	step(4, 5, 103)
	if len(api.pushes) != 5 || j.BoundPR != 0 || j.BoundPRs["feat/work"] != 101 || j.BoundPRs["feat/other"] != 102 {
		t.Fatal("independent durable bindings missing")
	}
	if err := bindCatalogPR(dir, p, j, "feat/work", 103); err == nil {
		t.Fatal("rebind accepted")
	}
	for _, bad := range []map[string]int64{
		{"feat/work": 102, "feat/other": 102},
		{"feat/work": 103},
		{"feat/existing": 103},
		{"feat/unknown": 999},
		{"feat/work": 0},
	} {
		copy := *j
		copy.BoundPRs = bad
		if validateBootstrapJournal(p, &copy) == nil {
			t.Fatal("corrupt binding accepted", bad)
		}
	}
}

func TestBootstrapCatalogNoPrematureBinding(t *testing.T) {
	dir, p, j, head := bootstrapCatalogFixture(t)
	if bindCatalogPR(dir, p, j, "feat/work", 101) == nil || len(j.BoundPRs) != 0 {
		t.Fatal("binding before published initial advance")
	}
	api := &bootstrapCatalogRemote{
		catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{"feat/work": head}},
		prs:             map[string]int64{"feat/work": 101},
	}
	api.list = append(api.list, catalogPRComment(t, p, "feat/work", head, taskID, "develop", 101))
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err == nil || worked || len(j.Records) != 0 || len(api.pushes) != 0 {
		t.Fatal("existing PR on initial bootstrap accepted", err)
	}
}
