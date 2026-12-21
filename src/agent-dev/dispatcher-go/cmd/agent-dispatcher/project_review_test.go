package main

import (
	"bytes"
	"context"
	"encoding/json"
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

// Grant A stays eligible while the Owner prepares, reviews and adds B on
// another Issue of the same Supervisor. Owner actions are counted as
// commands plus typed confirmations, through the same functions the CLI
// calls (not the CLI process, terminal or App wrapper), for the normal path
// and for one where the first setup is rejected.
func TestProjectSecondGrantWhileFirstActive(t *testing.T) {
	root, a, first, head := grantFixture(t)
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	aDir := filepath.Join(root, "grant-"+first)
	frozen := func() string {
		var all []byte
		for _, name := range []string{"policy.json", "journal.json"} {
			data, err := os.ReadFile(filepath.Join(aDir, name))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, data...)
		}
		return digest(all)
	}
	before := frozen()

	// The same Issue as A: the setup preview warns before any confirmation.
	var out bytes.Buffer
	sameIssue := func(approval string) (map[string]any, error) { return projectSetup(root, a, approval) }
	if err := runProjectSteps("setup", strings.NewReader("\n"), &out, sameIssue); err == nil ||
		!strings.Contains(out.String(), "already has eligible grant "+first) {
		t.Fatal("same-Issue overlap not shown before approval", err)
	}

	b := a
	b.Issue++
	b.Profile = ""
	b.LiveStatus, b.PublishScope, b.ExecutionBudget = true, true, "grant"
	// The variant name "small" differs from its single argument "small fixture".
	variants := map[string][]string{"small": {"small fixture"}, "large": {"large", "fixture"}}
	withArgv := func(argv []string, variants map[string][]string) {
		b.Profiles = map[string]ExecutionProfile{"check": {Mode: "command", Argv: argv, CommandVariants: variants}}
	}
	// Count the same steps for both paths: commands the Owner runs and words
	// the Owner types to approve. Only the rejected path adds a command.
	var commands, approvals, rejected int
	// Misconfiguration first: executable and argument given as one
	// --command-arg. Rejected with the fix, nothing saved, no approval.
	rejected++
	withArgv([]string{"/usr/bin/printf %s", "x"}, variants)
	if _, err := projectSetup(root, b, ""); err == nil || !strings.Contains(err.Error(), "not parsed by a shell") {
		t.Fatal("missing argv boundary guidance", err)
	}
	// Not counted: a relative executable gets the same kind of guidance.
	withArgv([]string{"printf", "%s"}, variants)
	if _, err := projectSetup(root, b, ""); err == nil || !strings.Contains(err.Error(), "--command-arg=/usr/bin/make") {
		t.Fatal("missing executable guidance", err)
	}
	if _, err := os.Stat(projectConfigPath(root)); !os.IsNotExist(err) {
		t.Fatal("rejected setup saved configuration")
	}
	// An approval for different argument boundaries cannot save the fix.
	withArgv([]string{"/usr/bin/printf", "%s"}, map[string][]string{"small": {"small", "fixture"}, "large": {"large", "fixture"}})
	stale, err := projectSetup(root, b, "")
	if err != nil {
		t.Fatal(err)
	}
	withArgv([]string{"/usr/bin/printf", "%s"}, variants)
	if _, err := projectSetup(root, b, stale["approval_sha256"].(string)); err == nil {
		t.Fatal("stale setup approval accepted for changed argv")
	}

	// Fixed setup: the confirmation shows the resolved argv, not a shell string.
	out.Reset()
	commands, approvals = commands+1, approvals+1
	setup := func(approval string) (map[string]any, error) { return projectSetup(root, b, approval) }
	if err := runProjectSteps("setup", strings.NewReader("save\n"), &out, setup); err != nil {
		t.Fatal(err)
	}
	reviewed, err := reviewedCommands(b)
	if err != nil || len(reviewed) != 2 {
		t.Fatal("reviewed commands", err)
	}
	for _, want := range []string{
		`"check" variant "small"`, `argv ["/usr/bin/printf","%s","small fixture"]`,
		`"check" variant "large"`, `argv ["/usr/bin/printf","%s","large","fixture"]`,
		`exec "/usr/bin/printf"`, "no shell", "Executables and argv stay local",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("setup review lacks %q:\n%s", want, out.String())
		}
	}

	// Explicit authorization of B while A remains eligible.
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	preflight := func(Policy) (int64, error) { return 100, nil }
	preview, _, err := authorizeProject(root, expiry, 4, "", preflight)
	if err != nil {
		t.Fatal(err)
	}
	var second string
	authorize := func(approval string) (map[string]any, error) {
		plan, id, err := authorizeProject(root, expiry, 4, approval, preflight)
		second = id
		return plan, err
	}
	out.Reset()
	if err := runProjectSteps("authorize", strings.NewReader("\n"), &out, authorize); err == nil || second != "" {
		t.Fatal("authorization without confirmation")
	}
	out.Reset()
	commands, approvals = commands+1, approvals+1
	if err := runProjectSteps("authorize", strings.NewReader("authorize\n"), &out, authorize); err != nil || second == "" {
		t.Fatal("second grant", err)
	}
	if !strings.Contains(out.String(), `argv ["/usr/bin/printf","%s","small fixture"]`) ||
		!strings.Contains(out.String(), "Existing grants keep their policy and journal") {
		t.Fatal("authorization review lacks argv or isolation note", out.String())
	}
	if _, _, err := authorizeProject(root, expiry, 4, preview["approval_sha256"].(string), preflight); err == nil {
		t.Fatal("old authorization approval replayed")
	}
	if _, _, err := authorizeProject(root, expiry, 4, "", preflight); err == nil ||
		!strings.HasSuffix(err.Error(), summaryCommand([]string{"agent-dispatcher", "grant-revoke", "--state", root, "--grant", second}, false)) {
		t.Fatal("same-Issue authorization not refused with guidance", err)
	}
	if frozen() != before {
		t.Fatal("enrollment changed grant A policy or journal")
	}

	// No restart: the next inventory snapshot routes both grants by grant_id.
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 || grants[0].Policy.GrantID != first || grants[1].Policy.GrantID != second {
		t.Fatal("inventory after enrollment", err)
	}
	ctx := context.Background()
	gb := grants[1]
	apiA := &fakeRemote{p: grants[0].Policy, postBase: 399, list: []Comment{grantComment(grants[0].Policy, head, taskID, 101)}}
	apiB := &statusFixture{fakeRemote: &fakeRemote{p: gb.Policy}}
	o, err := openLiveObserver(ctx, gb.Dir, gb.Policy, gb.Journal, apiB)
	if err != nil {
		t.Fatal(err)
	}
	if body := apiB.list[0].Body; strings.Contains(body, "printf") || strings.Contains(body, "small fixture") ||
		!strings.Contains(body, "small") {
		t.Fatal("scope status disclosed argv or lacks variant names", body)
	}
	taskIDs := []string{"6b90c027-ea3c-4b82-96d7-121220260051", "6b90c027-ea3c-4b82-96d7-121220260052"}
	for n, name := range []string{"small", "large"} {
		c := variantComment(t, gb.Policy, head, name, true)
		c.ID = int64(111 + n)
		c.Body = strings.Replace(c.Body, taskID, taskIDs[n], 1)
		apiB.list = append(apiB.list, c)
	}
	// A task naming A's grant on B's Issue is not delivered to B.
	misrouted := grantComment(grants[0].Policy, head, "6b90c027-ea3c-4b82-96d7-121220260059", 113)
	misrouted.IssueURL = issueURL(gb.Policy)
	apiB.list = append(apiB.list, misrouted)
	launches := map[string]int{}
	next := 0
	for pass := 0; pass < 3; pass++ {
		_, grants, err = snapshotInventory(root)
		if err != nil {
			t.Fatal(err)
		}
		worked, _, err := supervisorPass(ctx, grants, &next, func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
			run := func(ctx context.Context, p Policy, task Task) (Terminal, error) {
				launches[g.Policy.GrantID]++
				if g.Policy.GrantID == first {
					return success(ctx, p, task)
				}
				return execute(ctx, p, task)
			}
			if g.Policy.GrantID == first {
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, apiA, run, nil, prior)
			}
			return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, apiB, run, o, prior)
		})
		if err != nil || !worked {
			t.Fatal("supervisor pass", pass, err)
		}
	}
	if launches[first] != 1 || launches[second] != 2 {
		t.Fatal("unexpected launches", launches)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	records := grants[1].Journal.Records
	if len(records) != 2 {
		t.Fatal("misrouted or duplicated task admitted", len(records))
	}
	for _, c := range reviewed {
		data, _ := json.Marshal(c.Argv)
		found := false
		for _, r := range records {
			found = found || strings.Contains(r.Result, digest(data))
		}
		if !found {
			t.Fatal("reviewed argv differs from executed argv", c.Variant)
		}
	}
	// The rejection adds one command and no approval; it saves nothing.
	if commands != 2 || approvals != 2 || rejected != 1 {
		t.Fatal("unexpected Owner action count", commands, approvals, rejected)
	}
	t.Logf("Owner actions for grant B: normal %d (%d commands + %d typed approvals); "+
		"after one rejected setup %d (one more command, same %d approvals)",
		commands+approvals, commands, approvals, commands+approvals+rejected, approvals)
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
