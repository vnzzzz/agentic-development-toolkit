package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAbandonedGrantKeepsReplayEvidence(t *testing.T) {
	root, p, id, head := grantFixture(t)
	p.Issue++
	other, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	r := Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "UNCERTAIN"}
	if err := transition(g.Dir, g.Journal, r); err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	sha, err := grantJournalDigest(g)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(grantAbandonment{PolicySHA: g.Journal.PolicySHA, JournalSHA: sha, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeNew(filepath.Join(g.Dir, "abandoned.json"), data); err != nil {
		t.Fatal(err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || !grants[0].Abandoned {
		t.Fatalf("abandonment not retained: %v", err)
	}
	prior, err := grantHistory(grants, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := selectTaskWithHistory([]Comment{grantComment(grants[1].Policy, head, taskID, 102)},
		grants[1].Journal, grants[1].Policy, head, time.Now(), prior); err == nil {
		t.Fatal("abandoned identity replay accepted")
	}
	g = grants[0]
	r.Outcome = "changed"
	if err := transition(g.Dir, g.Journal, r); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("changed abandoned journal accepted")
	}
}

func TestGrantReadbackNeverReposts(t *testing.T) {
	root, _, _, head := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}, lost: true, committed: false}
	if _, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api, success, nil, nil); err == nil {
		t.Fatal("lost result unexpectedly succeeded")
	}
	r := g.Journal.Records[taskID]
	if r.State != "PUBLISHING" || api.posts != 1 {
		t.Fatalf("wrong durable intent: %s, posts=%d", r.State, api.posts)
	}
	c := Comment{ID: 200, Body: r.Body, IssueURL: issueURL(g.Policy), Created: "x", Updated: "x"}
	c.User.ID = g.Policy.Publisher
	api.list = append(api.list, c)
	if err := stopState(g.Dir); err != nil {
		t.Fatal(err)
	}
	if err := reconcileGrantReadback(context.Background(), g, r, api); err != nil {
		t.Fatal(err)
	}
	if api.posts != 1 || g.Journal.Records[taskID].State != "PUBLISHED" {
		t.Fatal("readback repeated mutation or failed to preserve terminal evidence")
	}
}

func TestGrantReadbackEnvironmentDoesNotRequireWorker(t *testing.T) {
	_, p, _, _ := grantFixture(t)
	for _, path := range []string{p.ClaudeConfigDir, p.SecretScanner} {
		if err := os.Rename(path, path+"-removed"); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateGrantRecoveryEnvironment(p, false); err != nil {
		t.Fatal("readback required retired runtime", err)
	}
	if err := validateGrantRecoveryEnvironment(p, true); err == nil {
		t.Fatal("READY publication bypassed runtime validation")
	}
	if err := os.Rename(p.Workspace, p.Workspace+"-removed"); err != nil {
		t.Fatal(err)
	}
	if err := validateGrantRecoveryEnvironment(p, false); err == nil {
		t.Fatal("missing transport workspace accepted")
	}
}

func TestGrantStatusReadbackNeverWritesRemote(t *testing.T) {
	dir, p, _, head := observedFixture(t)
	p.StateStorage = "persistent"
	root := dir + "-supervisor"
	_, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	g.Journal.Status.Intent = true
	if err := writeJournal(g.Dir, g.Journal); err != nil {
		t.Fatal(err)
	}
	if err := stopState(g.Dir); err != nil {
		t.Fatal(err)
	}
	api := &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}
	ctx := context.Background()
	if err := reconcileGrantStatus(ctx, g, api); err == nil || g.Journal.Status.CommentID != 0 {
		t.Fatal("missing status accepted")
	}
	s := initialStatusSnapshot(g.Policy, g.Journal)
	body, err := s.body()
	if err != nil {
		t.Fatal(err)
	}
	c := comment(g.Policy, head)
	c.ID, c.Body, c.User.ID = 201, body, g.Policy.Publisher
	wrong := c
	wrong.User.ID = g.Policy.Author
	api.list = []Comment{wrong}
	if err := reconcileGrantStatus(ctx, g, api); err == nil {
		t.Fatal("wrong publisher accepted")
	}
	duplicate := c
	duplicate.ID++
	api.list = []Comment{c, duplicate}
	if err := reconcileGrantStatus(ctx, g, api); err == nil {
		t.Fatal("duplicate status accepted")
	}
	api.list = []Comment{c}
	if err := reconcileGrantStatus(ctx, g, api); err != nil {
		t.Fatal(err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || grants[0].Journal.Status.CommentID != c.ID || api.posts != 0 || api.patches != 0 {
		t.Fatalf("status readback not durable or made remote writes: %v", err)
	}
	if _, err := grantHistory(grants, ""); err != nil {
		t.Fatal("confirmed status still blocks history", err)
	}
}
