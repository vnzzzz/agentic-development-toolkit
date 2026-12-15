package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func artifactComment(t *testing.T, p Policy, head, profile, id string, commentID int64, producer, sha string) Comment {
	t.Helper()
	c := catalogComment(p, head, profile, "run")
	var fields map[string]any
	if err := json.Unmarshal(fixtureMetadata(c.Body, taskMarker), &fields); err != nil {
		t.Fatal(err)
	}
	fields["task_id"] = id
	if p.GrantID != "" {
		fields["grant_id"] = p.GrantID
	}
	if producer != "" {
		fields["artifact_task_id"], fields["artifact_sha256"] = producer, sha
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	c.ID = commentID
	c.Body = joinComment(taskMarker, data, commandPrompt(Task{Profile: profile, BaseSHA: head, Language: p.CollaborationLanguage,
		ArtifactTaskID: producer, ArtifactSHA: sha}))
	return c
}

func artifactFixture(t *testing.T) (retainedGrant, string) {
	t.Helper()
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.PublishText = false
	p.ExecutionBudget = "grant"
	p.LiveStatus, p.PublishScope = true, true
	p.MaxTasks = 4
	p.Profiles = map[string]ExecutionProfile{
		"produce": {Mode: "command", Argv: []string{"/usr/bin/printf", "%s", "private-fixture-bytes"}, StdoutArtifactMaxBytes: 128},
		"consume": {Mode: "command", Argv: []string{"/usr/bin/sha256sum"}, StdinFromProfiles: []string{"produce"}},
		"other":   {Mode: "command", Argv: []string{"/bin/true"}},
	}
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	return grants[1], head
}

func TestPrivateArtifactHandoff(t *testing.T) {
	g, head := artifactFixture(t)
	p, j := g.Policy, g.Journal
	first := artifactComment(t, p, head, "produce", taskID, 101, "", "")
	api := &fakeRemote{p: p, list: []Comment{first}}
	ctx := context.Background()
	if worked, err := runCycle(ctx, g.Dir, p, j, api, execute); err != nil || !worked || api.posts != 1 {
		t.Fatal("producer failed", err)
	}
	m, err := parseResultMetadata(j.Records[taskID].Body)
	sha := digest([]byte("private-fixture-bytes"))
	if err != nil || m.StdoutArtifact == nil || m.StdoutArtifact.SHA256 != sha ||
		m.StdoutArtifact.Bytes != int64(len("private-fixture-bytes")) || strings.Contains(j.Records[taskID].Body, "private-fixture-bytes") {
		t.Fatal("private output descriptor", err)
	}
	if err := privateInfo(artifactPath(g.Dir, taskID), 0600, false); err != nil {
		t.Fatal(err)
	}
	consumer := "6b90c027-ea3c-4b82-96d7-121220260071"
	second := artifactComment(t, p, head, "consume", consumer, 201, taskID, sha)
	for _, c := range []Comment{
		artifactComment(t, p, head, "consume", consumer, 201, "", ""),
		artifactComment(t, p, head, "other", consumer, 201, taskID, sha),
		artifactComment(t, p, head, "consume", consumer, 201, "../outside", sha),
	} {
		if _, err := parseTask(c, p, head, time.Now()); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
	for _, c := range []Comment{
		artifactComment(t, p, head, "consume", consumer, 201, taskID, strings.Repeat("a", 64)),
		artifactComment(t, p, head, "consume", consumer, 201, "6b90c027-ea3c-4b82-96d7-121220260072", sha),
	} {
		task, err := parseTask(c, p, head, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := artifactSource(p, j, task); err == nil {
			t.Fatal("invalid producer accepted")
		}
	}
	// Fake GitHub IDs must be globally unique and increasing across
	// task and result comments; do not collide with the consumer ID.
	api.postBase = 299
	api.list = append(api.list, second)
	if worked, err := runCycle(ctx, g.Dir, p, j, api, execute); err != nil || !worked || api.posts != 2 {
		t.Fatal("consumer failed", err)
	}
	m, err = parseResultMetadata(j.Records[consumer].Body)
	if err != nil || m.ArtifactInput == nil || m.ArtifactInput.TaskID != taskID ||
		m.ArtifactInput.SHA256 != sha || !strings.Contains(j.Records[consumer].Result, sha+"  -") {
		t.Fatal("actual stdin identity not proven", err)
	}
	_, reloaded, err := loadHistory(g.Dir)
	if err != nil || len(reloaded.Records) != 2 {
		t.Fatal("history reload", err)
	}
	third := artifactComment(t, p, head, "consume", "6b90c027-ea3c-4b82-96d7-121220260073", 303, taskID, sha)
	api.list = append(api.list, third)
	if err := os.WriteFile(artifactPath(g.Dir, taskID), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if worked, err := runCycle(ctx, g.Dir, p, reloaded, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("tampered artifact launched worker")
		return Terminal{}, nil
	}); err == nil || worked || len(reloaded.Records) != 2 || api.posts != 2 {
		t.Fatal("tamper did not fail before reservation", err)
	}
	if err := os.Remove(artifactPath(g.Dir, taskID)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(g.Dir+"/policy.json", artifactPath(g.Dir, taskID)); err != nil {
		t.Fatal(err)
	}
	if _, err := readArtifact(g.Dir, taskID, artifactDescriptor{SHA256: sha, Bytes: int64(len("private-fixture-bytes"))}); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestArtifactPolicyAndNonzero(t *testing.T) {
	g, head := artifactFixture(t)
	p := g.Policy
	p.PublishText = true
	if validateArtifactCatalog(p) == nil {
		t.Fatal("private artifact policy permits stdout tail publication")
	}
	p.PublishText = false
	p.StateStorage = "volatile"
	if validateArtifactCatalog(p) == nil {
		t.Fatal("volatile artifact policy accepted")
	}
	p = g.Policy
	spec := p.Profiles["produce"]
	spec.Argv = []string{"/bin/sh", "-c", "printf failed; exit 7"}
	task := Task{ID: taskID, Profile: "produce", BaseSHA: head, Timeout: 10, Expires: p.Expires}
	task.Prompt = commandPrompt(task)
	terminal, err := executeCommand(context.Background(), p, task, spec, agentEnv())
	if err != nil || terminal.CommandExit == nil || *terminal.CommandExit != 7 || terminal.artifactStdout != nil {
		t.Fatal("failed producer created reusable artifact", err)
	}
	spec.Argv = []string{"/usr/bin/printf", "%s", "too-large"}
	spec.StdoutArtifactMaxBytes = 1
	if _, err := executeCommand(context.Background(), p, task, spec, agentEnv()); err == nil {
		t.Fatal("size limit ignored")
	}
}

func TestArtifactScopeAndRetainedPublication(t *testing.T) {
	g, head := artifactFixture(t)
	p, j := g.Policy, g.Journal
	scope := initialStatusSnapshot(p, j)
	body, err := scope.body()
	if err != nil || strings.Contains(body, "private-fixture-bytes") || strings.Contains(body, "/usr/bin/") {
		t.Fatal("private scope disclosure", err)
	}
	s, err := parseStatus(body)
	if err != nil || s.Scope == nil || !strings.Contains(body, "stdout_artifact_max_bytes") ||
		!strings.Contains(body, "stdin_from_profiles") {
		t.Fatal("artifact capabilities not discoverable", err)
	}
	ctx := context.Background()
	first := artifactComment(t, p, head, "produce", taskID, 101, "", "")
	api := &fakeRemote{p: p, list: []Comment{first}, lost: true, committed: false}
	if worked, err := runCycle(ctx, g.Dir, p, j, api, execute); err == nil || worked || api.posts != 1 {
		t.Fatal("missing result POST should be uncertain", err)
	}
	r := j.Records[taskID]
	if r.State != "PUBLISHING" || verifyStoredArtifact(g.Dir, p, j, r) != nil {
		t.Fatal("missing retained output before reconciliation")
	}
	if err := os.WriteFile(artifactPath(g.Dir, taskID), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reconcilePending(ctx, g.Dir, j, p, api); err == nil || api.posts != 1 {
		t.Fatal("changed output allowed reconciliation or duplicate POST", err)
	}
	// Even with the expected digest and an otherwise valid task,
	// the PUBLISHING producer is not yet reusable.
	sha := digest([]byte("private-fixture-bytes"))
	t2, err := parseTask(artifactComment(t, p, head, "consume", "6b90c027-ea3c-4b82-96d7-121220260074", 201, taskID, sha), p, head, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifactSource(p, j, t2); err == nil {
		t.Fatal("unpublished producer accepted")
	}
	if _, err := artifactSource(p, &Journal{Records: map[string]Record{}}, t2); err == nil {
		t.Fatal("cross-grant reference accepted")
	}
}
