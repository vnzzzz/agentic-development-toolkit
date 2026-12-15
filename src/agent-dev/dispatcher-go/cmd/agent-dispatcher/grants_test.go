package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func grantFixture(t *testing.T) (string, Policy, string, string) {
	t.Helper()
	dir, p, _, head := fixture(t)
	p.StateStorage = "persistent"
	p.ApprovedHeads = []string{head}
	p.MaxTasks = 2
	root := dir + "-supervisor"
	id, err := initSupervisor(root, p)
	if err != nil {
		t.Fatal(err)
	}
	return root, p, id, head
}

func grantComment(p Policy, head, id string, commentID int64) Comment {
	c := comment(p, head)
	fields := map[string]any{"version": 3, "grant_id": p.GrantID, "task_id": id,
		"repo": p.Repo, "profile": "goal-readonly", "base_sha": head, "timeout_seconds": 10,
		"priority": 0, "expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}
	b, _ := json.Marshal(fields)
	c.Body = joinComment(taskMarker, b, "Read README")
	c.ID = commentID
	return c
}

func TestGrantInventoryAndReplayAcrossIssues(t *testing.T) {
	root, p, first, head := grantFixture(t)
	p.Issue++
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 || grants[0].Policy.GrantID != first || grants[1].Policy.GrantID != second {
		t.Fatalf("inventory: %v", err)
	}
	g := grants[0]
	if _, _, err := loadState(g.Dir); err == nil {
		t.Fatal("legacy runner accepted managed grant")
	}
	api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}
	if worked, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api, success, nil, nil); err != nil || !worked {
		t.Fatalf("first grant: %v %v", worked, err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g = grants[1]
	prior, err := grantHistory(grants, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := selectTaskWithHistory([]Comment{grantComment(g.Policy, head, taskID, 102)}, g.Journal, g.Policy, head, time.Now(), prior); err == nil {
		t.Fatal("cross-grant replay accepted")
	}
	wrong := grantComment(grants[0].Policy, head, "6b90c027-ea3c-4b82-96d7-121220260011", 103)
	wrong.IssueURL = issueURL(g.Policy)
	if got, err := selectTaskWithHistory([]Comment{wrong}, g.Journal, g.Policy, head, time.Now(), prior); err != nil || got != nil {
		t.Fatalf("other grant routed: %v %v", got, err)
	}
	fresh := grantComment(g.Policy, head, "6b90c027-ea3c-4b82-96d7-121220260012", 104)
	if got, err := selectTaskWithHistory([]Comment{fresh}, g.Journal, g.Policy, head, time.Now(), prior); err != nil || got == nil {
		t.Fatalf("fresh task rejected: %v %v", got, err)
	}
	if err := stopState(root); err != nil || allowed(g.Dir, g.Policy) {
		t.Fatal("supervisor STOP did not close grant gate")
	}
}

func TestGrantInventoryMissingAndOrphanFailClosed(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	if err := os.Mkdir(filepath.Join(root, "grant-unknown"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("unregistered grant ignored")
	}
	if err := os.Remove(filepath.Join(root, "grant-unknown")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "grant-"+id), filepath.Join(root, "missing")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("missing grant ignored")
	}
}

func TestGrantInventoryUnresolvedBlocksAll(t *testing.T) {
	root, p, id, _ := grantFixture(t)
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
	if g.Policy.GrantID != id {
		t.Fatal("fixture order")
	}
	r := Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "RESERVED"}
	if err := transition(g.Dir, g.Journal, r); err != nil {
		t.Fatal(err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantHistory(grants, other); err == nil {
		t.Fatal("unresolved prior grant did not block admission")
	}
}
