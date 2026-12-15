package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRejectionGuidanceAndFreshCorrection(t *testing.T) {
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.LiveStatus, p.PublishScope = true, true
	p.ExecutionBudget = "grant"
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", Argv: []string{"/bin/true"}, CommandVariants: map[string][]string{"fast": {}}},
	}
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	p, j := g.Policy, g.Journal
	ctx := context.Background()
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	o, err := openLiveObserver(ctx, g.Dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	bad := variantComment(t, p, head, "unapproved-private-value", true)
	bad.ID = 301
	api.list = append(api.list, bad)
	foreign := bad
	foreign.ID++
	foreign.User.ID++
	api.list = append(api.list, foreign)
	if worked, err := runObservedCycle(ctx, g.Dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("rejected task launched")
		return Terminal{}, nil
	}, o); err != nil || worked || len(j.Records) != 0 || len(j.Rejections) != 1 {
		t.Fatal("rejection not recorded", err)
	}
	s, err := parseStatus(api.list[0].Body)
	if err != nil || len(s.RecentRejections) != 1 || s.RecentRejections[0].CommentID != bad.ID ||
		s.RecentRejections[0].TaskID != taskID || s.RecentRejections[0].Reason != "INVALID_VARIANT" ||
		strings.Contains(api.list[0].Body, "unapproved-private-value") || api.posts != 1 {
		t.Fatal("incorrect disclosure", err)
	}
	patches := api.patches
	if _, err := runObservedCycle(ctx, g.Dir, p, j, api, success, o); err != nil || api.patches != patches {
		t.Fatal("unchanged idle rejection forced update", err)
	}
	_, j, err = loadHistory(g.Dir)
	if err != nil {
		t.Fatal(err)
	}
	good := variantComment(t, p, head, "fast", true)
	good.ID = 401
	good.Body = strings.Replace(good.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260092", 1)
	api.postBase = 499
	api.list = append(api.list, good)
	if worked, err := runObservedCycle(ctx, g.Dir, p, j, api, execute, o); err != nil || !worked || len(j.Records) != 1 || api.posts != 2 {
		t.Fatal("fresh corrected instruction failed", err)
	}
	api.list[1].Body += "\nchanged"
	if _, err := runObservedCycle(ctx, g.Dir, p, j, api, success, o); err == nil {
		t.Fatal("edited rejection accepted")
	}
}

func TestDetailedRejectionReasonsAndBoundedProjection(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedHeads, p.MaxTasks = []string{head}, 16
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/bin/true"}}}
	base := catalogComment(p, head, "check", "run")
	for _, tc := range []struct {
		key   string
		value any
		body  bool
		want  string
	}{
		{"profile", "unknown", false, "UNKNOWN_PROFILE"},
		{"priority", nil, false, "INVALID_SCHEMA"},
		{"timeout_seconds", 0, false, "INVALID_TIMING"},
		{"repo", "other/repo", false, "OUTSIDE_SCOPE"},
		{"", nil, true, "INVALID_BODY"},
	} {
		c := base
		var fields map[string]any
		if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
			t.Fatal(err)
		}
		if tc.key != "" {
			fields[tc.key] = tc.value
		}
		data, _ := json.Marshal(fields)
		body := commandPrompt(Task{Profile: "check", BaseSHA: head})
		if tc.body {
			body += " private text"
		}
		c.Body = joinComment(taskMarker, data, body)
		_, err := parseTask(c, p, head, time.Now())
		if err == nil || rejectionReason(err, true) != tc.want || rejectionReason(err, false) != "INVALID_TASK" {
			t.Fatal(tc.want, err, rejectionReason(err, true))
		}
	}
	j := &Journal{Rejections: map[int64]Rejection{}}
	for id := int64(101); id < 110; id++ {
		j.Rejections[id] = Rejection{CommentID: id, Reason: "INVALID_TASK"}
	}
	if recentRejections(p, j) != nil {
		t.Fatal("default scope disclosed rejected identities")
	}
	p.PublishScope = true
	s := statusSnapshot{Scope: &statusScope{}, Rejected: 9, RecentRejections: recentRejections(p, j)}
	if !validRejectionProjection(s) || len(s.RecentRejections) != 5 || s.RecentRejections[0].CommentID != 109 || s.RecentRejections[4].CommentID != 105 {
		t.Fatal("unbounded or unordered projection")
	}
	s.Scope = nil
	if validRejectionProjection(s) {
		t.Fatal("projection outside opt-in accepted")
	}
}

func TestTentativeRejectionsNotPublishedOnIntegrityConflict(t *testing.T) {
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.LiveStatus, p.PublishScope = true, true
	p.ExecutionBudget = "grant"
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", Argv: []string{"/bin/true"}, CommandVariants: map[string][]string{"fast": {}}},
	}
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	p, j := g.Policy, g.Journal
	ctx := context.Background()
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	o, err := openLiveObserver(ctx, g.Dir, p, j, api)
	if err != nil {
		t.Fatal(err)
	}
	bad := variantComment(t, p, head, "unknown", true)
	bad.ID = 301
	duplicate := bad
	duplicate.ID++
	api.list = append(api.list, bad, duplicate)
	worked, runErr := runObservedCycle(ctx, g.Dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("conflicting instructions launched")
		return Terminal{}, nil
	}, o)
	if runErr == nil || worked || len(j.Records) != 0 || len(j.Rejections) != 0 {
		t.Fatal("tentative rejection survived integrity failure", runErr)
	}
	if err := o.finish(j, runErr, false); err != nil {
		t.Fatal(err)
	}
	s, err := parseStatus(api.list[0].Body)
	if err != nil || s.Phase != "BLOCKED" || s.Rejected != 0 || len(s.RecentRejections) != 0 {
		t.Fatal("unpersisted rejection appeared in final status", err)
	}
	_, stored, err := loadHistory(g.Dir)
	if err != nil || len(stored.Rejections) != 0 || len(stored.Records) != 0 {
		t.Fatal("tentative rejection was persisted", err)
	}
}
