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
