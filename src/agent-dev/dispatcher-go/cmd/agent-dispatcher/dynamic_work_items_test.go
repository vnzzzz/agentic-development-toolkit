package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type dynamicTestRemote struct {
	bootstrapCatalogRemote
	dir  string
	base string
}

func (f *dynamicTestRemote) proveDynamicStart(_ context.Context, p Policy, branch, sha string) error {
	head := f.heads[branch] // "" means not yet created
	if !dynamicBranch(p, branch) || f.prs[branch] != 0 || !shaRE.MatchString(f.base) || (head != "" && !shaRE.MatchString(head)) {
		return errors.New("dynamic proof mismatch")
	}
	if f.base != sha || (head != "" && head != sha) {
		return errDynamicStartStale
	}
	return nil
}

func (f *dynamicTestRemote) prHead(_ context.Context, p Policy) (string, error) {
	original, j, err := loadHistory(f.dir)
	if err != nil || !dynamicPublicationBound(original, j, p, nil) {
		return "", errors.New("unregistered dynamic read")
	}
	if head := f.heads[p.PRPublication.Branch]; head != "" || p.PRPublication.PR != 0 {
		return head, nil
	}
	return p.PRPublication.BootstrapHead, nil
}

func (f *dynamicTestRemote) discoverPR(ctx context.Context, p Policy, expected string) (int64, error) {
	head, err := f.prHead(ctx, p)
	if err != nil || !bootstrapMode(p) || head != expected {
		return 0, errors.New("dynamic discovery mismatch")
	}
	return f.prs[p.PRPublication.Branch], nil
}

func (f *dynamicTestRemote) acquireBranch(ctx context.Context, p Policy, t Task) error {
	if dynamicBranch(f.p, t.Branch) && f.heads[t.Branch] == "" {
		if f.base != t.BaseSHA {
			return errors.New("delegated base moved")
		}
		return nil
	}
	return f.bootstrapCatalogRemote.acquireBranch(ctx, p, t)
}

func (f *dynamicTestRemote) pushAdvance(ctx context.Context, p Policy, a PRAdvance) error {
	original, j, err := loadHistory(f.dir)
	if err != nil || !dynamicPublicationBound(original, j, p, &a) {
		return errors.New("unbound dynamic push")
	}
	if a.PR == 0 && dynamicBranch(original, a.Branch) {
		if err := f.proveDynamicStart(ctx, original, a.Branch, a.OldSHA); err != nil {
			return err
		}
	}
	absent := a.PR == 0 && dynamicBranch(original, a.Branch) && f.heads[a.Branch] == ""
	if !absent && f.heads[a.Branch] != a.OldSHA {
		return errors.New("dynamic lease mismatch")
	}
	f.pushes = append(f.pushes, a)
	f.heads[a.Branch] = a.NewSHA
	return nil
}

func dynamicFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	dir, p, _, head := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	p.LiveStatus, p.PublishScope = true, true
	p.ApprovedBranches = []string{"main", "feat/"}
	p.PRPublication = nil
	p.DynamicWorkItems = &DynamicWorkItems{Base: "main", Profiles: []string{"develop"}, MaxItems: 2}
	p.MaxTasks = 6
	if _, err := initSupervisor(dir+"-dynamic", p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(dir + "-dynamic")
	if err != nil || len(grants) != 1 {
		t.Fatal("dynamic grant unavailable", err)
	}
	g := grants[0]
	return g.Dir, g.Policy, g.Journal, head
}

func TestDynamicUnplannedWorkItems(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	a := dynamicNamespace(p) + taskID
	second := "6b90c027-ea3c-4b82-96d7-121220260151"
	b := dynamicNamespace(p) + second
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{a: head, b: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	ctx := context.Background()
	ids := []string{taskID, second, "6b90c027-ea3c-4b82-96d7-121220260152", "6b90c027-ea3c-4b82-96d7-121220260153"}
	for i, branch := range []string{a, b, a, b} {
		if i >= 2 {
			api.prs[branch] = int64(100 + i)
		}
		api.postBase = int64(200 + i*200)
		api.list = append(api.list, catalogPRComment(t, p, branch, api.heads[branch], ids[i], "develop", int64(101+i*200)))
		if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || !worked {
			t.Fatal("dynamic task failed", i, err)
		}
		old := p
		var err error
		p, j, err = loadHistory(dir)
		if err != nil || !reflect.DeepEqual(old, p) {
			t.Fatal("dynamic policy changed", err)
		}
	}
	if len(j.DynamicItems) != 2 || remainingWorkItems(p, j) != 0 ||
		j.BoundPRs[a] != 102 || j.BoundPRs[b] != 103 || len(api.pushes) != 4 {
		t.Fatal("dynamic durable identities missing")
	}
	third := "6b90c027-ea3c-4b82-96d7-121220260154"
	api.list = append(api.list, catalogPRComment(t, p, dynamicNamespace(p)+third, head, third, "develop", 1001))
	if worked, err := runCycle(ctx, dir, p, j, api, execute); err != nil || worked || len(j.Records) != 4 || len(j.Rejections) != 1 {
		t.Fatal("capacity was not an ordinary admission rejection", err)
	}
	c := catalogPRComment(t, p, "feat/outside", head, third, "develop", 1002)
	if _, err := parseTask(c, p, head, time.Now()); err == nil {
		t.Fatal("read namespace became write authority")
	}
	selected := withBoundPR(selectPublication(dynamicCatalog(p, j), a), 102)
	if !dynamicPublicationBound(p, j, selected, nil) || dynamicPublicationBound(p, j, selected, &api.pushes[2]) {
		t.Fatal("published advance could be replayed")
	}
}

func TestDynamicRegistrationProofAndIdentity(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	branch := dynamicNamespace(p) + taskID
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{branch: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: "0000000000000000000000000000000000000000",
	}
	task := Task{ID: taskID, Branch: branch, Profile: "develop", BaseSHA: head}
	if err := registerDynamicWorkItem(context.Background(), dir, p, j, task, api); err == nil || len(j.DynamicItems) != 0 {
		t.Fatal("wrong base registered")
	}
	api.base = head
	api.prs[branch] = 101
	if err := registerDynamicWorkItem(context.Background(), dir, p, j, task, api); err == nil || len(j.DynamicItems) != 0 {
		t.Fatal("existing PR adopted")
	}
	api.prs[branch] = 0
	if err := registerDynamicWorkItem(context.Background(), dir, p, j, task, api); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadHistory(dir)
	if err != nil || j.DynamicItems[branch] != head {
		t.Fatal("registration not durable", err)
	}
	selected := selectPublication(dynamicCatalog(p, j), branch)
	if dynamicPublicationBound(p, j, selected, &PRAdvance{Branch: branch, OldSHA: head}) {
		t.Fatal("push without intent")
	}
	j.DynamicItems["feat/foreign"] = head
	if validateDynamicJournal(p, j) == nil {
		t.Fatal("corrupt namespace accepted")
	}
}

func TestDynamicScopeProjection(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	branch := dynamicNamespace(p) + taskID
	s := initialStatusSnapshot(p, j)
	s.WorkItems = disclosedWorkItems(p, j)
	body, err := s.body()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseStatus(body)
	if err != nil || parsed.Scope == nil || parsed.WorkItems == nil || parsed.Scope.DynamicGrantID != p.GrantID || parsed.WorkItems.Remaining != 2 {
		t.Fatal("delegation not discoverable", err)
	}
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{branch: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	if err := registerDynamicWorkItem(context.Background(), dir, p, j, Task{ID: taskID, Branch: branch, Profile: "develop", BaseSHA: head}, api); err != nil {
		t.Fatal(err)
	}
	s.WorkItems = disclosedWorkItems(p, j)
	body, err = s.body()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err = parseStatus(body)
	if err != nil || parsed.WorkItems == nil || parsed.WorkItems.Remaining != 1 || len(parsed.WorkItems.Items) != 1 || parsed.WorkItems.Items[0].Branch != branch {
		t.Fatal("registration not projected", err)
	}
	s.WorkItems.Items[0].Branch = "feat/foreign"
	if validWorkItemsProjection(s) {
		t.Fatal("foreign projection accepted")
	}
	p.PublishScope = false
	if disclosedWorkItems(p, j) != nil || disclosedScope(p) != nil {
		t.Fatal("non-opt-in scope disclosed")
	}
}

func TestDynamicStaleStartRejectedWithoutReservation(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	staleBranch := dynamicNamespace(p) + taskID
	nextID := "6b90c027-ea3c-4b82-96d7-121220260171"
	freshBranch := dynamicNamespace(p) + nextID
	staleSHA := "1111111111111111111111111111111111111111"
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{staleBranch: staleSHA, freshBranch: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	bad := catalogPRComment(t, p, staleBranch, staleSHA, taskID, "develop", 101)
	good := catalogPRComment(t, p, freshBranch, head, nextID, "develop", 102)
	api.list = append(api.list, bad, good)
	api.postBase = 199
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("valid work item blocked by stale start", err)
	}
	if len(j.DynamicItems) != 1 || j.DynamicItems[freshBranch] != head || remainingWorkItems(p, j) != 1 ||
		len(j.Records) != 1 || len(api.pushes) != 1 || j.Records[nextID].State != "PUBLISHED" ||
		j.Rejections[bad.ID].Reason != "STALE_DYNAMIC_START" {
		t.Fatal("stale instruction consumed capacity or was not rejected")
	}
	_, j, err := loadHistory(dir)
	if err != nil || j.Rejections[bad.ID].BodySHA != digest([]byte(bad.Body)) {
		t.Fatal("rejection not durable", err)
	}
	api.list[0].Body += "\nchanged"
	if _, err := runCycle(context.Background(), dir, p, j, api, execute); err == nil || len(api.pushes) != 1 {
		t.Fatal("edited stale instruction accepted")
	}
}

func TestDynamicRegisteredStartRecheckedBeforeReservation(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	branch := dynamicNamespace(p) + taskID
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{branch: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	task := Task{ID: taskID, Branch: branch, Profile: "develop", BaseSHA: head}
	if err := registerDynamicWorkItem(context.Background(), dir, p, j, task, api); err != nil {
		t.Fatal(err)
	}
	api.base = "1111111111111111111111111111111111111111"
	api.list = append(api.list, catalogPRComment(t, p, branch, head, taskID, "develop", 101))
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || worked ||
		len(j.Records) != 0 || len(api.pushes) != 0 || len(j.DynamicItems) != 1 || remainingWorkItems(p, j) != 1 ||
		j.Rejections[101].Reason != "STALE_DYNAMIC_START" {
		t.Fatal("registered stale start did not remain immutable and unreserved", err)
	}
}

func TestDynamicRegisteredMismatchedTaskRequiresRemoteProof(t *testing.T) {
	for _, mode := range []string{"valid", "existing-pr", "invalid-ref", "changed-comment"} {
		t.Run(mode, func(t *testing.T) {
			dir, p, j, head := dynamicFixture(t)
			branch := dynamicNamespace(p) + taskID
			api := &dynamicTestRemote{
				bootstrapCatalogRemote: bootstrapCatalogRemote{
					catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{branch: head}},
					prs:             map[string]int64{},
				},
				dir:  dir,
				base: head,
			}
			task := Task{ID: taskID, Branch: branch, Profile: "develop", BaseSHA: head}
			if err := registerDynamicWorkItem(context.Background(), dir, p, j, task, api); err != nil {
				t.Fatal(err)
			}
			// Even a known local mismatch requires fresh remote proof.
			task.BaseSHA = "1111111111111111111111111111111111111111"
			if err := checkDynamicAdmission(p, j, task); err != nil {
				t.Fatal("selection bypassed remote proof", err)
			}
			switch mode {
			case "existing-pr":
				api.prs[branch] = 101
			case "invalid-ref":
				api.heads[branch] = "not-a-sha"
			}
			c := catalogPRComment(t, p, branch, task.BaseSHA, taskID, "develop", 101)
			api.list = append(api.list, c)
			if mode == "changed-comment" {
				// Exercise the exact-comment gate with a changed remote
				// body using the existing fake fetch override below.
				changed := c
				changed.Body += "\nchanged"
				proxy := &dynamicChangedCommentRemote{dynamicTestRemote: api, changed: changed}
				if worked, err := runCycle(context.Background(), dir, p, j, proxy, execute); err == nil || worked || len(j.Rejections) != 0 || len(j.Records) != 0 {
					t.Fatal("changed comment became a recoverable rejection", err)
				}
				return
			}
			worked, err := runCycle(context.Background(), dir, p, j, api, execute)
			if worked || len(j.Records) != 0 || len(api.pushes) != 0 || j.DynamicItems[branch] != head {
				t.Fatal("unexpected mutation", err)
			}
			if mode == "valid" {
				if err != nil || j.Rejections[c.ID].Reason != "STALE_DYNAMIC_START" {
					t.Fatal("proven mismatch not rejected", err)
				}
			} else if err == nil || len(j.Rejections) != 0 {
				t.Fatal("invalid proof treated as ordinary rejection", err)
			}
		})
	}
}

type dynamicChangedCommentRemote struct {
	*dynamicTestRemote
	changed Comment
}

func (f *dynamicChangedCommentRemote) fetch(ctx context.Context, id int64) (Comment, error) {
	if id == f.changed.ID {
		return f.changed, nil
	}
	return f.dynamicTestRemote.fetch(ctx, id)
}

func TestMixedPublicationInterleavesStaticAndDynamic(t *testing.T) {
	dir, p, _, head := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	p.LiveStatus, p.PublishScope = true, true
	p.ApprovedBranches = []string{"main", "feat/"}
	p.PRPublication = nil
	p.PRPublications = []PRPublication{
		{PR: 101, Branch: "feat/existing", Base: "main", Profiles: []string{"develop"}},
		{Branch: "feat/bootstrap", Base: "main", Profiles: []string{"develop"}, BootstrapHead: head},
	}
	p.DynamicWorkItems = &DynamicWorkItems{Base: "main", Profiles: []string{"develop"}, MaxItems: 2}
	p.MaxTasks = 8
	root := dir + "-mixed"
	if _, err := initSupervisor(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("mixed policy not retained", err)
	}
	g := grants[0]
	p, j, dir := g.Policy, g.Journal, g.Dir
	ids := []string{
		taskID, "6b90c027-ea3c-4b82-96d7-121220260191",
		"6b90c027-ea3c-4b82-96d7-121220260192", "6b90c027-ea3c-4b82-96d7-121220260193",
		"6b90c027-ea3c-4b82-96d7-121220260194", "6b90c027-ea3c-4b82-96d7-121220260195",
		"6b90c027-ea3c-4b82-96d7-121220260196",
	}
	a, b := dynamicNamespace(p)+ids[1], dynamicNamespace(p)+ids[3]
	api := &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{"feat/existing": head, "feat/bootstrap": head, a: head, b: head}},
			prs:             map[string]int64{},
		},
		dir:  dir,
		base: head,
	}
	for i, item := range []struct {
		branch string
		pr     int64
	}{
		{"feat/existing", 101}, {a, 0}, {"feat/bootstrap", 0}, {b, 0},
		{a, 102}, {"feat/bootstrap", 103}, {b, 104},
	} {
		if i >= 4 {
			api.prs[item.branch] = item.pr
		}
		api.postBase = int64(200 + i*200)
		api.list = append(api.list, catalogPRComment(t, p, item.branch, api.heads[item.branch], ids[i], "develop", int64(101+i*200)))
		if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || !worked {
			t.Fatal("mixed work item failed", i, err)
		}
		old := p
		p, j, err = loadHistory(dir)
		if err != nil || !reflect.DeepEqual(old, p) {
			t.Fatal("mixed policy changed", err)
		}
		r := j.Records[ids[i]]
		if r.State != "PUBLISHED" || r.Advance == nil || r.Advance.Branch != item.branch || r.Advance.PR != item.pr {
			t.Fatal("wrong mixed binding", i, r)
		}
	}
	if len(j.DynamicItems) != 2 || remainingWorkItems(p, j) != 0 ||
		j.BoundPRs[a] != 102 || j.BoundPRs[b] != 104 || j.BoundPRs["feat/bootstrap"] != 103 ||
		len(api.pushes) != len(ids) {
		t.Fatal("mixed catalog identities not durable")
	}
	copy := *j
	copy.BoundPRs = map[string]int64{a: 101, b: 104, "feat/bootstrap": 103}
	if validateDynamicJournal(p, &copy) == nil {
		t.Fatal("dynamic binding reused static PR")
	}
	third := "6b90c027-ea3c-4b82-96d7-121220260197"
	if checkDynamicAdmission(p, j, Task{ID: third, Branch: dynamicNamespace(p) + third, Profile: "develop"}) == nil {
		t.Fatal("dynamic item cap bypassed")
	}
	if _, err := parseTask(catalogPRComment(t, p, "feat/unapproved", head, third, "develop", 1801), p, head, time.Now()); err == nil {
		t.Fatal("read scope authorized unbound publication")
	}
	s := initialStatusSnapshot(p, j)
	s.WorkItems = disclosedWorkItems(p, j)
	body, err := s.body()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseStatus(body)
	if err != nil || parsed.Scope == nil || len(parsed.Scope.Publications) != 2 || parsed.WorkItems == nil || parsed.WorkItems.Remaining != 0 {
		t.Fatal("mixed scope not visible", err)
	}
	parsed.WorkItems.Items[0].PR = 101
	if validWorkItemsProjection(parsed) {
		t.Fatal("duplicate static/dynamic PR projection accepted")
	}
	p.DynamicWorkItems.MaxItems = 7
	if validatePRPublication(p) == nil {
		t.Fatal("combined item cap bypassed")
	}
	p.DynamicWorkItems.MaxItems = 2
	p.MaxTasks = 3
	if validatePRPublication(p) == nil {
		t.Fatal("combined task cap bypassed")
	}
	p.MaxTasks = 8
	p.PRPublications[1].Branch = p.PRPublications[0].Branch
	if validatePRPublication(p) == nil {
		t.Fatal("duplicate static branch accepted")
	}
}
