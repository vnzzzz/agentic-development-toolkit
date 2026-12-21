package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func variantComment(t *testing.T, p Policy, head string, name any, present bool) Comment {
	t.Helper()
	c := catalogComment(p, head, "check", "run")
	var fields map[string]any
	if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
		t.Fatal(err)
	}
	if p.GrantID != "" {
		fields["grant_id"] = p.GrantID
	}
	if present {
		fields["command_variant"] = name
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	value, _ := name.(string)
	c.Body = joinComment(taskMarker, data, commandPrompt(Task{Profile: "check", BaseSHA: head, CommandVariant: value, Language: p.CollaborationLanguage}))
	return c
}

func TestCommandVariantsWireAndExecution(t *testing.T) {
	old, p, _, head := fixture(t)
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	p.ExecutionBudget = "grant"
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", MaxSeconds: 30, Argv: []string{"/usr/bin/printf", "%s"}, CommandVariants: map[string][]string{"small": {"small-fixture"}, "large": {"large-fixture"}}},
	}
	dir := old + "-variants"
	if err := initState(dir, p); err != nil {
		t.Fatal(err)
	}
	_, j, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    any
		present bool
	}{{"", false}, {"", true}, {nil, true}, {7, true}, {"unknown", true}, {"../../private", true}, {"--flag", true}} {
		if _, err := parseTask(variantComment(t, p, head, tc.name, tc.present), p, head, time.Now()); err == nil {
			t.Fatal("unapproved variant accepted", tc)
		}
	}
	first := variantComment(t, p, head, "small", true)
	bad := first
	bad.Body = strings.Replace(bad.Body, "**Variant:** `small`", "**Variant:** `large`", 1)
	if _, err := parseTask(bad, p, head, time.Now()); err == nil {
		t.Fatal("visible variant differs from metadata")
	}
	api := &fakeRemote{p: p}
	for i, name := range []string{"small", "large"} {
		c := variantComment(t, p, head, name, true)
		if i == 1 {
			c.ID++
			c.Body = strings.Replace(c.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260041", 1)
		}
		api.list = append(api.list, c)
		worked, err := runCycle(context.Background(), dir, p, j, api, execute)
		if err != nil || !worked || api.posts != i+1 {
			t.Fatal("variant run failed", worked, err, api.posts)
		}
		_, j, err = loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		m, err := parseResultMetadata(api.list[len(api.list)-1].Body)
		if err != nil || m.CommandVariant != name || m.ExitCode == nil || *m.ExitCode != 0 || m.BaseSHA != head || m.TaskSHA != digest([]byte(c.Body)) {
			t.Fatal("variant result not bound", err)
		}
		args, _ := json.Marshal([]string{"/usr/bin/printf", "%s", name + "-fixture"})
		record := j.Records[m.TaskID]
		if !strings.Contains(record.Result, digest(args)) || !strings.Contains(record.Result, digest([]byte(name+"-fixture"))) {
			t.Fatal("wrong actual argv or stdout")
		}
	}
	if !taskLimitReached(p, j) || len(p.Profiles["check"].Argv) != 2 {
		t.Fatal("cap or immutable base argv changed")
	}
}

func TestCommandVariantLocalShape(t *testing.T) {
	_, p, _, head := fixture(t)
	p.ApprovedHeads, p.MaxTasks = []string{head}, 1
	for _, s := range []ExecutionProfile{
		{Mode: "goal-readonly", CommandVariants: map[string][]string{"a": {"x"}}},
		{Mode: "command", Argv: []string{"/bin/true"}, MaxSeconds: 10, CommandVariants: map[string][]string{}},
		{Mode: "command", Argv: []string{"/bin/true"}, MaxSeconds: 10, CommandVariants: map[string][]string{"a": nil}},
		{Mode: "command", Argv: []string{"/bin/true"}, MaxSeconds: 10, CommandVariants: map[string][]string{"../bad": {"x"}}},
		{Mode: "command", Argv: []string{"/bin/true"}, MaxSeconds: 10, CommandVariants: map[string][]string{"a": {strings.Repeat("x", 1025)}}},
	} {
		p.Profiles = map[string]ExecutionProfile{"check": s}
		if validateCatalogShape(p) == nil {
			t.Fatal("invalid local variant accepted")
		}
	}
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", Argv: []string{"/bin/true"}, MaxSeconds: 10}}
	if _, err := parseTask(variantComment(t, p, head, "a", true), p, head, time.Now()); err == nil {
		t.Fatal("variant accepted for old fixed profile")
	}
	if _, err := parseTask(catalogComment(p, head, "check", "run"), p, head, time.Now()); err != nil {
		t.Fatal("legacy fixed command rejected", err)
	}
}

func TestCommandReviewBoundaries(t *testing.T) {
	p := Policy{Issue: 7, Profiles: map[string]ExecutionProfile{
		"fixed":  {Mode: "command", Argv: []string{"/usr/bin/printf", "a b", "line\nnext; rm -rf x"}},
		"choice": {Mode: "command", Argv: []string{"/usr/bin/printf"}, CommandVariants: map[string][]string{"fast": {}}},
		"file":   {Mode: "command", Argv: []string{"/usr/bin/cp", artifactInputArg, artifactOutputArg}, FileArtifactMaxBytes: 1024, FileFromProfiles: []string{"fixed"}},
		"read":   {Mode: "goal-readonly"},
	}}
	review, err := commandReview(p)
	if err != nil {
		t.Fatal(err)
	}
	argv, _ := json.Marshal([]string{"/usr/bin/printf", "a b", "line\nnext; rm -rf x"})
	for _, want := range []string{
		`"fixed"` + "\n", `argv ["/usr/bin/printf","a b","line\nnext; rm -rf x"]`, "argv_sha256 " + digest(argv),
		`"choice" variant "fast"` + "\n", `argv ["/usr/bin/printf"]`,
		"artifact slots are replaced", "no scope summary is published",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q:\n%s", want, review)
		}
	}
	if strings.Contains(review, "line\nnext") || strings.Contains(review, `"read"`) {
		t.Fatal("raw control character or agent profile in command review")
	}
	p.LiveStatus, p.PublishScope = true, true
	if review, _ = commandReview(p); !strings.Contains(review, "Issue #7 status lists profile names") {
		t.Fatal("public scope not described")
	}
	if review, err = commandReview(Policy{Profile: "goal-readonly"}); err != nil || review != "" {
		t.Fatal("legacy profile review", err)
	}
}

func TestManagedVariantScopeAndSwitch(t *testing.T) {
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.LiveStatus, p.PublishScope, p.ExecutionBudget = true, true, "grant"
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", Argv: []string{"/usr/bin/printf", "%s"}, CommandVariants: map[string][]string{"small": {"small-fixture"}, "large": {"large-fixture"}}},
	}
	id, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	api := &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}
	ctx := context.Background()
	o, err := openLiveObserver(ctx, g.Dir, g.Policy, g.Journal, api)
	if err != nil {
		t.Fatal(err)
	}
	status, err := parseStatus(api.list[0].Body)
	if err != nil || status.Scope == nil || len(status.Scope.Profiles) != 1 ||
		strings.Join(status.Scope.Profiles[0].CommandVariants, ",") != "large,small" ||
		strings.Contains(api.list[0].Body, "small-fixture") {
		t.Fatal("scope choices unavailable or private argv disclosed", err)
	}
	next, launches := 1, 0
	for n, name := range []string{"small", "large"} {
		c := variantComment(t, g.Policy, head, name, true)
		c.ID += int64(n)
		if n == 1 {
			c.Body = strings.Replace(c.Body, taskID, "6b90c027-ea3c-4b82-96d7-121220260042", 1)
		}
		api.list = append(api.list, c)
		_, grants, err = snapshotInventory(root)
		if err != nil {
			t.Fatal(err)
		}
		next = 1
		worked, _, err := supervisorPass(ctx, grants, &next, func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
			if g.Policy.GrantID != id {
				return false, nil
			}
			return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api, func(ctx context.Context, p Policy, task Task) (Terminal, error) {
				launches++
				return execute(ctx, p, task)
			}, o, prior)
		})
		if err != nil || !worked || launches != n+1 {
			t.Fatal("managed choice failed", err, launches)
		}
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 2 || len(grants[1].Journal.Records) != 2 {
		t.Fatal("managed choice created a grant or lost records", err)
	}
}
