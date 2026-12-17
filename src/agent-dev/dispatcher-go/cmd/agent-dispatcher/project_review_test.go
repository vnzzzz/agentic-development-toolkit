package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInteractiveProjectFirstTask(t *testing.T) {
	old, p, _, head := grantFixture(t)
	root := old + "-fresh"
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	setup := func(approval string) (map[string]any, error) {
		return projectSetup(root, p, approval)
	}
	for _, input := range []string{"", "\n", "yes\n", "authorize\n", "save"} {
		if err := runProjectSteps("setup", strings.NewReader(input), &out, setup); err == nil {
			t.Fatal("incorrect or incomplete approval accepted")
		}
		if _, err := os.Stat(projectConfigPath(root)); !os.IsNotExist(err) {
			t.Fatal("cancelled setup changed state")
		}
	}
	if err := runProjectSteps("setup", strings.NewReader("save\n"), &out, setup); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("setup enrolled a grant")
	}
	p.Issue++
	out.Reset()
	if err := runProjectSteps("setup", strings.NewReader("\n"), &out, setup); err == nil || !strings.Contains(out.String(), "Replace the saved configuration") {
		t.Fatal("missing replacement review")
	}
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	var id string
	var calls int
	changed := true
	authorize := func(approval string) (map[string]any, error) {
		plan, grant, err := authorizeProject(root, expiry, 4, approval, func(Policy) (int64, error) {
			calls++
			if changed && calls == 2 {
				return 101, nil
			}
			return 100, nil
		})
		id = grant
		return plan, err
	}
	if err := runProjectSteps("authorize", strings.NewReader("authorize\n"), &out, authorize); err == nil || calls != 2 || id != "" {
		t.Fatal("changed comment boundary accepted")
	}
	changed = false
	if err := runProjectSteps("authorize", strings.NewReader("save\n"), &out, authorize); err == nil || calls != 3 || id != "" {
		t.Fatal("setup confirmation authorized a grant")
	}
	out.Reset()
	if err := runProjectSteps("authorize", strings.NewReader("authorize\n"), &out, authorize); err != nil || id == "" || calls != 5 {
		t.Fatal("authorization failed", err)
	}
	if !strings.Contains(out.String(), "4 tasks until "+expiry.Format(time.RFC3339)) || !strings.Contains(out.String(), root) {
		t.Fatal("missing authorization details")
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 || grants[0].Policy.GrantID != id || grants[0].Policy.Issue != p.Issue-1 {
		t.Fatal("unexpected grant after cancelled reconfiguration", err)
	}
	g := grants[0]
	api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}
	if worked, err := runCycleWithHistory(context.Background(), g.Dir, g.Policy, g.Journal, api, success, nil, nil); err != nil || !worked || api.posts != 1 {
		t.Fatalf("first task: worked=%v posts=%d error=%v", worked, api.posts, err)
	}
	t.Log("Offline first task published once with a fake remote and worker")
}

func TestProjectReviewInput(t *testing.T) {
	for _, cmd := range []string{"setup", "authorize"} {
		if err := projectCLI(cmd, []string{"--interactive", "--approve="}); err == nil || !strings.Contains(err.Error(), "either") {
			t.Fatal("mixed approval modes", err)
		}
	}
	fail := errors.New("preflight failed")
	if err := runProjectSteps("setup", nil, nil, func(string) (map[string]any, error) {
		return nil, fail
	}); !errors.Is(err, fail) {
		t.Fatal("lost preflight error", err)
	}
}
