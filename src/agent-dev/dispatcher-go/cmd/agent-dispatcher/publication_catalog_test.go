package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

type catalogPRRemote struct {
	fakeRemote
	heads  map[string]string
	pushes []PRAdvance
	lost   bool
}

func (f *catalogPRRemote) prHead(_ context.Context, p Policy) (string, error) {
	if !publicationTransportBound(f.p, p) || p.PRPublication == nil {
		return "", errors.New("wrong selected binding")
	}
	head, ok := f.heads[p.PRPublication.Branch]
	if !ok {
		return "", errors.New("unknown branch")
	}
	return head, nil
}

func (f *catalogPRRemote) pushAdvance(ctx context.Context, p Policy, a PRAdvance) error {
	head, err := f.prHead(ctx, p)
	if err != nil || head != a.OldSHA || a.PR != p.PRPublication.PR || a.Branch != p.PRPublication.Branch {
		return errors.New("wrong catalog lease")
	}
	f.pushes = append(f.pushes, a)
	if f.lost {
		return advanceFailure("PUSH_CLI_EXIT")
	}
	f.heads[a.Branch] = a.NewSHA
	return nil
}

func (f *catalogPRRemote) acquireBranch(_ context.Context, _ Policy, task Task) error {
	if f.heads[task.Branch] != task.BaseSHA {
		return errors.New("stale branch")
	}
	return nil
}

func catalogPRFixture(t *testing.T) (string, Policy, *Journal, string) {
	t.Helper()
	dir, p, _, head := publicationFixture(t)
	p.StateStorage, p.ExecutionBudget = "persistent", "grant"
	p.LiveStatus, p.PublishScope = true, true
	p.ApprovedBranches = []string{"feat/", "main"}
	p.PRPublications = []PRPublication{
		{PR: 101, Branch: "feat/work", Base: "main", Profiles: []string{"develop"}},
		{PR: 102, Branch: "feat/other", Base: "main", Profiles: []string{"develop"}},
	}
	p.PRPublication = nil
	p.MaxTasks = 4
	root := dir + "-catalog-supervisor"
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

func catalogPRComment(t *testing.T, p Policy, branch, head, id, profile string, commentID int64) Comment {
	t.Helper()
	c := catalogComment(p, head, profile, "Edit README")
	if profile == "check" {
		c = catalogComment(p, head, profile, "run")
	}
	var fields map[string]any
	if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
		t.Fatal(err)
	}
	fields["grant_id"], fields["branch"], fields["task_id"] = p.GrantID, branch, id
	delete(fields, "timeout_seconds")
	delete(fields, "expires_at")
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	c.ID, c.Body = commentID, joinComment(taskMarker, data, fixturePrompt(c.Body))
	return c
}

func TestPublicationCatalogInterleavedWorkItems(t *testing.T) {
	dir, p, j, head := catalogPRFixture(t)
	before, _ := json.Marshal(p)
	api := &catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{"feat/work": head, "feat/other": head}}
	for i, item := range []struct {
		branch  string
		profile string
		pr      int64
	}{
		{"feat/work", "develop", 101},
		{"feat/other", "develop", 102},
		{"feat/work", "check", 0},
		{"feat/other", "develop", 102},
	} {
		id := "6b90c027-ea3c-4b82-96d7-12122026012" + decimal(int64(i))
		old := api.heads[item.branch]
		api.postBase = int64(200 + i*200)
		api.list = append(api.list, catalogPRComment(t, p, item.branch, old, id, item.profile, int64(101+i*200)))
		worked, err := runCycle(context.Background(), dir, p, j, api, execute)
		if err != nil || !worked {
			t.Fatal("work item switch failed", i, err)
		}
		reloaded, next, err := loadHistory(dir)
		if err != nil || !reflect.DeepEqual(reloaded, p) {
			t.Fatal("catalog identity changed", err)
		}
		j = next
		r := j.Records[id]
		if r.State != "PUBLISHED" {
			t.Fatal("missing result")
		}
		if item.pr == 0 {
			if r.Advance != nil || api.heads[item.branch] != old {
				t.Fatal("validation advanced PR")
			}
		} else if r.Advance == nil || r.Advance.PR != item.pr || r.Advance.Branch != item.branch ||
			r.Advance.OldSHA != old || r.Advance.NewSHA != api.heads[item.branch] {
			t.Fatal("wrong durable publication binding", r.Advance)
		}
	}
	after, _ := json.Marshal(p)
	if len(api.pushes) != 3 || api.posts != 4 || string(after) != string(before) || !taskLimitReached(p, j) {
		t.Fatal("catalog or common budget changed")
	}
}

func TestPublicationCatalogScopeAndRecovery(t *testing.T) {
	dir, p, j, head := catalogPRFixture(t)
	now := time.Now()
	c := catalogPRComment(t, p, "feat/unapproved", head, taskID, "develop", 101)
	if _, err := parseTask(c, p, head, now); err == nil {
		t.Fatal("read branch namespace silently authorized development")
	}
	selected := selectPublication(p, "feat/other")
	if !publicationTransportBound(p, selected) {
		t.Fatal("authorized binding rejected")
	}
	q := *selected.PRPublication
	q.PR = 999
	selected.PRPublication = &q
	if publicationTransportBound(p, selected) {
		t.Fatal("changed PR accepted at transport boundary")
	}
	s := initialStatusSnapshot(p, j)
	body, err := s.body()
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseStatus(body)
	if err != nil || got.Scope == nil || !reflect.DeepEqual(got.Scope.Publications, p.PRPublications) {
		t.Fatal("scope catalog missing", err)
	}
	api := &catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{"feat/work": head, "feat/other": head}}
	api.list = append(api.list, catalogPRComment(t, p, "feat/other", head, taskID, "develop", 101))
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("initial task failed", err)
	}
	r := j.Records[taskID]
	if r.Advance == nil {
		t.Fatal("missing advance")
	}
	r.State = "ADVANCING"
	recovered := publicationForRecord(p, j, r)
	if err := validateAdvanceRecord(recovered, r); err != nil || recovered.PRPublication.PR != 102 {
		t.Fatal("recovery selected wrong binding", err)
	}
	a := *r.Advance
	a.PR = 101
	r.Advance = &a
	if validateAdvanceRecord(publicationForRecord(p, j, r), r) == nil {
		t.Fatal("cross-PR durable evidence accepted")
	}
	for _, mutate := range []func(*Policy){
		func(v *Policy) { v.PRPublications[1].PR = v.PRPublications[0].PR },
		func(v *Policy) { v.PRPublications[1].Branch = v.PRPublications[0].Branch },
		func(v *Policy) { v.PRPublications[1].PR = 0; v.PRPublications[1].BootstrapHead = head },
		func(v *Policy) { v.PRPublications[1].Profiles = []string{"check"} },
		func(v *Policy) { v.PRPublication = &v.PRPublications[0] },
		func(v *Policy) { v.StateStorage = "volatile" },
	} {
		bad := p
		bad.PRPublications = append([]PRPublication(nil), p.PRPublications...)
		mutate(&bad)
		if validatePRPublication(bad) == nil {
			t.Fatal("invalid catalog accepted")
		}
	}
}

func TestPublicationCatalogUnknownPushDoesNotReplay(t *testing.T) {
	dir, p, j, head := catalogPRFixture(t)
	api := &catalogPRRemote{
		fakeRemote: fakeRemote{p: p},
		heads:      map[string]string{"feat/work": head, "feat/other": head},
		lost:       true,
	}
	api.list = append(api.list, catalogPRComment(t, p, "feat/other", head, taskID, "develop", 101))
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err == nil || worked || len(api.pushes) != 1 {
		t.Fatal("uncertain push not retained", err)
	}
	_, j, err := loadHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := j.Records[taskID]
	if r.State != "ADVANCING" || r.Advance == nil || r.Advance.PR != 102 || r.Failure == nil {
		t.Fatal("missing exact uncertain intent")
	}
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err == nil || worked || len(api.pushes) != 1 {
		t.Fatal("uncertain advance replayed", err)
	}
	// Matching readback on the other branch is insufficient. Only the
	// authorized branch/PR's exact new SHA can establish this advance.
	api.heads["feat/work"] = r.Advance.NewSHA
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err == nil || worked || len(api.pushes) != 1 {
		t.Fatal("foreign branch resolved uncertain advance", err)
	}
	api.heads["feat/other"] = r.Advance.NewSHA
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || !worked || len(api.pushes) != 1 || api.posts != 1 {
		t.Fatal("exact readback did not publish without a push", err)
	}
	_, j, err = loadHistory(dir)
	if err != nil || j.Records[taskID].State != "PUBLISHED" {
		t.Fatal("readback not durably resolved", err)
	}
}
