package main

import (
	"context"
	"strings"
	"testing"
)

func TestCommandDiagnosticGuidedRevalidation(t *testing.T) {
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.PublishText, p.PublishScope, p.LiveStatus = false, true, true
	p.ExecutionBudget = "grant"
	p.MaxTasks = 5
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{
		"check": {Mode: "command", Argv: []string{"/bin/sh", "-c"}, DiagnosticStdout: true, CommandVariants: map[string][]string{
			"dependency":   {`printf '%s' '{"version":1,"stage":"DEPENDENCIES","reason":"DEPENDENCY_MISSING"}'; exit 2`},
			"precondition": {`printf '%s' '{"version":1,"stage":"PRECONDITIONS","reason":"PRECONDITION_FAILED"}'; exit 3`},
			"missing":      {"exit 4"},
			"malformed":    {`printf '%s' '{"version":1,"stage":"TEST","reason":"TEST_FAILED","path":"private-fixture-path"}'; exit 5`},
			"ready":        {`printf '%s' '{"version":1,"stage":"TEST","reason":"OK","passed":12,"failed":0}'`},
		}},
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
	body, err := initialStatusSnapshot(p, j).body()
	if err != nil || !strings.Contains(body, "diagnostic_stdout") || strings.Contains(body, "private-fixture-path") {
		t.Fatal("diagnostic scope disclosure", err)
	}
	if _, err := parseStatus(body); err != nil {
		t.Fatal(err)
	}
	api := &fakeRemote{p: p}
	ids := []string{taskID, "6b90c027-ea3c-4b82-96d7-121220260111", "6b90c027-ea3c-4b82-96d7-121220260112",
		"6b90c027-ea3c-4b82-96d7-121220260113", "6b90c027-ea3c-4b82-96d7-121220260114"}
	for i, tc := range []struct {
		variant string
		state   string
		reason  string
		exit    int
	}{
		{"dependency", "REPORTED", "DEPENDENCY_MISSING", 2},
		{"precondition", "REPORTED", "PRECONDITION_FAILED", 3},
		{"missing", "ABSENT", "", 4},
		{"malformed", "INVALID", "", 5},
		{"ready", "REPORTED", "OK", 0},
	} {
		c := variantComment(t, p, head, tc.variant, true)
		c.ID = int64(101 + i*200)
		c.Body = strings.Replace(c.Body, taskID, ids[i], 1)
		api.postBase = int64(200 + i*200)
		api.list = append(api.list, c)
		if worked, err := runCycle(context.Background(), g.Dir, p, j, api, execute); err != nil || !worked || api.posts != i+1 {
			t.Fatal("diagnostic task failed", tc.variant, err)
		}
		r := j.Records[ids[i]]
		m, err := parseResultMetadata(r.Body)
		if err != nil || r.State != "PUBLISHED" || m.ExitCode == nil || *m.ExitCode != tc.exit ||
			m.CommandDiagnostic == nil || m.CommandDiagnostic.State != tc.state || m.CommandDiagnostic.Reason != tc.reason ||
			m.StdoutArtifact != nil || m.FileArtifact != nil || strings.Contains(r.Body+r.Result, "private-fixture-path") ||
			verifyCommandDiagnostic(p, j, r) != nil {
			t.Fatal("diagnostic evidence not bound", tc.variant, err)
		}
	}
	if !taskLimitReached(p, j) {
		t.Fatal("diagnostic changed task budget")
	}
}

func TestCommandDiagnosticInvalidProjection(t *testing.T) {
	for _, raw := range []string{
		`{"version":1,"stage":"TEST","reason":"OK"}`,
		`{"version":1,"stage":"TEST","reason":"TEST_FAILED","passed":-1}`,
		`{"version":1,"stage":"TEST","reason":"TEST_FAILED","failed":1000001}`,
		`{"version":1,"stage":"TEST","stage":"SETUP","reason":"TEST_FAILED"}`,
		`{"version":1,"stage":"TEST","reason":"secret-value"}`,
		strings.Repeat("x", maxDiagnosticBytes+1),
	} {
		d := collectCommandDiagnostic([]byte(raw), 1)
		if d.State != "INVALID" || d.Stage != "" || d.Reason != "" || d.Passed != nil || d.Failed != nil {
			t.Fatal("unexpected diagnostic projection")
		}
	}
	if collectCommandDiagnostic([]byte(`{"version":1,"stage":"TEST","reason":"TEST_FAILED"}`), 0).State != "INVALID" {
		t.Fatal("failure reason on zero exit accepted")
	}
	_, p, _, head := fixture(t)
	p.ApprovedHeads, p.MaxTasks = []string{head}, 1
	p.StateStorage = "persistent"
	p.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", DiagnosticStdout: true}}
	if validateDiagnosticCatalog(p) == nil {
		t.Fatal("diagnostic permitted with text publication")
	}
	p.PublishText = false
	p.Profiles["check"] = ExecutionProfile{Mode: "command", DiagnosticStdout: true, StdoutArtifactMaxBytes: 10}
	if validateDiagnosticCatalog(p) == nil {
		t.Fatal("diagnostic output and reusable artifact mixed")
	}
}
