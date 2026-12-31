package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type autoFixture struct {
	t    *testing.T
	root string
	p    Policy
	head string
	seq  int
}

// A saved, approved project configuration with no grant yet. dynamic adds up
// to three new work items per grant.
func newAutoFixture(t *testing.T, dynamic bool) *autoFixture {
	t.Helper()
	var dir, head string
	var p Policy
	if dynamic {
		dir, p, _, head = publicationFixture(t)
		p.ApprovedBranches = []string{"main"}
		p.PRPublication = nil
		p.DynamicWorkItems = &DynamicWorkItems{Base: "main", Profiles: []string{"develop"}, MaxItems: 3}
	} else {
		dir, p, _, head = fixture(t)
		p.ApprovedHeads = []string{head}
	}
	p.StateStorage, p.ExecutionBudget, p.LiveStatus = "persistent", "grant", true
	root := dir + "-auto"
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	f := &autoFixture{t: t, root: root, p: p, head: head}
	f.setup(p)
	return f
}

func (f *autoFixture) setup(p Policy) {
	f.t.Helper()
	plan, err := projectSetup(f.root, p, "")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := projectSetup(f.root, p, plan["approval_sha256"].(string)); err != nil {
		f.t.Fatal(err)
	}
}

func afterHundred(Policy) (int64, error) { return 100, nil }

func (f *autoFixture) authorize(deadline time.Time, perGrant int, l autoLimits) string {
	f.t.Helper()
	plan, _, err := authorizeProjectWith(f.root, deadline, perGrant, &l, "", afterHundred)
	if err != nil {
		f.t.Fatal(err)
	}
	_, id, err := authorizeProjectWith(f.root, deadline, perGrant, &l, plan["approval_sha256"].(string), afterHundred)
	if err != nil || id == "" {
		f.t.Fatal("authorization", id, err)
	}
	return id
}

func (f *autoFixture) grant(id string) retainedGrant {
	f.t.Helper()
	_, grants, err := snapshotInventory(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, g := range grants {
		if g.Policy.GrantID == id {
			return g
		}
	}
	f.t.Fatal("unknown grant", id)
	return retainedGrant{}
}

func (f *autoFixture) grants() []retainedGrant {
	f.t.Helper()
	_, grants, err := snapshotInventory(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	return grants
}

// Durable consumption as an executed grant leaves it: published reservations
// and registered work items.
func (f *autoFixture) consume(id string, tasks, items int) {
	f.t.Helper()
	g := f.grant(id)
	for n := range tasks {
		f.seq++
		task := fmt.Sprintf("6b90c027-ea3c-4b82-96d7-%012d", f.seq)
		g.Journal.Records[task] = Record{TaskID: task, CommentID: int64(1000 + 2*f.seq), TaskSHA: strings.Repeat("a", 64),
			State: "PUBLISHED", Outcome: "GOAL_CLI_OK", Body: "result", RemoteID: int64(1001 + 2*f.seq)}
		if n < items {
			if g.Journal.DynamicItems == nil {
				g.Journal.DynamicItems = map[string]string{}
			}
			g.Journal.DynamicItems[dynamicNamespace(g.Policy)+task] = f.head
		}
	}
	if err := writeJournal(g.Dir, g.Journal); err != nil {
		f.t.Fatal(err)
	}
	if _, _, err := loadHistory(g.Dir); err != nil {
		f.t.Fatal("fixture journal", err)
	}
}

func (f *autoFixture) issue(at time.Time) string {
	f.t.Helper()
	lock, err := lockNamedState(f.root, "inventory.lock")
	if err != nil {
		f.t.Fatal(err)
	}
	defer lock.Close()
	id, err := issueAutoLocked(f.root, at, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *autoFixture) status(at time.Time) autoStatus {
	f.t.Helper()
	a, err := readAuto(f.root)
	if err != nil || a == nil {
		f.t.Fatal("automatic authorization", err)
	}
	s, err := evaluateAuto(f.root, a, f.grants(), at)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, b := range []autoBudget{s.Tasks, s.WorkItems} {
		if b.Used+b.Held+b.Unissued != b.Total || b.Used < 0 || b.Held < 0 {
			f.t.Fatalf("budget not conserved: %+v", s)
		}
	}
	return s
}

func deadline() time.Time { return time.Now().UTC().Add(7 * 24 * time.Hour).Truncate(time.Second) }

// The Issue's example: seven days, 20 tasks, 6 new work items, one approval.
func TestAutoGrantsRefillWorkItemSlotsWithinTotals(t *testing.T) {
	f := newAutoFixture(t, true)
	first := f.authorize(deadline(), 0, autoLimits{TotalTasks: 20, TotalItems: 6})
	a := f.grant(first)
	if a.Policy.MaxTasks != 10 || a.Policy.DynamicWorkItems.MaxItems != 3 || !a.Policy.Expires.Equal(f.status(time.Now()).Expires) {
		t.Fatalf("first grant: %+v", a.Policy)
	}
	if id := f.issue(time.Now()); id != "" {
		t.Fatal("issued while the latest grant has slots", id)
	}
	f.consume(first, 3, 3)
	second := f.issue(time.Now())
	if second == "" {
		t.Fatal("work-item slots not refilled", f.status(time.Now()))
	}
	b := f.grant(second)
	s := f.status(time.Now())
	// 3 used, 7 still held by the first grant for its existing items.
	if b.Policy.MaxTasks != 10 || b.Policy.DynamicWorkItems.MaxItems != 3 || s.Last.Reason != "WORK_ITEM_SLOTS_USED" ||
		s.Tasks != (autoBudget{20, 3, 17, 0}) || s.WorkItems != (autoBudget{6, 3, 3, 0}) || s.State != "ACTIVE" {
		t.Fatalf("second grant: %+v %+v", b.Policy, s)
	}
	if !allowed(a.Dir, a.Policy) || dynamicNamespace(a.Policy) == dynamicNamespace(b.Policy) {
		t.Fatal("first grant retired or its namespace transferred")
	}
	if f.issue(time.Now()) != "" {
		t.Fatal("duplicate issuance")
	}
	f.consume(second, 10, 3)
	f.consume(first, 7, 0)
	s = f.status(time.Now())
	if s.State != "TASK_BUDGET_EXHAUSTED" || s.Tasks != (autoBudget{20, 20, 0, 0}) || f.issue(time.Now()) != "" || len(f.grants()) != 2 {
		t.Fatalf("totals exceeded: %+v", s)
	}
}

func TestAutoGrantsStopAtTaskAndItemTotals(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 2, autoLimits{TotalTasks: 5})
	var caps []int
	for id != "" {
		caps = append(caps, f.grant(id).Policy.MaxTasks)
		f.consume(id, f.grant(id).Policy.MaxTasks, 0)
		id = f.issue(time.Now())
	}
	if fmt.Sprint(caps) != "[2 2 1]" || f.status(time.Now()).State != "TASK_BUDGET_EXHAUSTED" {
		t.Fatal(caps, f.status(time.Now()))
	}

	d := newAutoFixture(t, true)
	first := d.authorize(deadline(), 4, autoLimits{TotalTasks: 30, TotalItems: 2})
	if d.grant(first).Policy.DynamicWorkItems.MaxItems != 2 {
		t.Fatal("item total not applied to the grant")
	}
	d.consume(first, 4, 2)
	if s := d.status(time.Now()); s.State != "WORK_ITEM_BUDGET_EXHAUSTED" || d.issue(time.Now()) != "" {
		t.Fatalf("new items beyond the total: %+v", s)
	}
}

// Expiry renews into a new grant; only the unspent part returns, once.
func TestAutoGrantsRenewExpiredGrantAndStopAtDeadline(t *testing.T) {
	f := newAutoFixture(t, false)
	end := deadline()
	first := f.authorize(end, 4, autoLimits{TotalTasks: 6, GrantDuration: 24 * time.Hour})
	if until := f.grant(first).Policy.Expires; !until.Before(end) {
		t.Fatal("grant duration ignored", until)
	}
	f.consume(first, 1, 0)
	later := time.Now().Add(25 * time.Hour)
	second := f.issue(later)
	b := f.grant(second)
	s := f.status(later)
	if second == "" || s.Last.Reason != "GRANT_EXPIRED" || s.Tasks != (autoBudget{6, 1, 4, 1}) || b.Policy.Expires.After(end) {
		t.Fatalf("renewal: %+v %+v", s, b.Policy)
	}
	// The returned allocation cannot come back with an earlier clock.
	old := f.grant(first)
	if allowed(old.Dir, old.Policy) || grantAuthorizationState(old, false, time.Now()) != "EXPIRED" {
		t.Fatal("expired grant not sealed")
	}
	if s := f.status(time.Now()); s.State != "ACTIVE" || s.Tasks.Used != 1 || s.Tasks.Held != 4 {
		t.Fatalf("earlier clock revived budget: %+v", s)
	}
	after := end.Add(time.Second)
	if f.issue(after) != "" || f.status(after).State != "DEADLINE_REACHED" {
		t.Fatal("issued past the absolute deadline")
	}
}

func TestAutoGrantsConcurrencyAndInterruptedIssuance(t *testing.T) {
	f := newAutoFixture(t, false)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 3})
	f.consume(first, 1, 0)

	lock, err := lockNamedState(f.root, "inventory.lock")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := replenishGrants(f.root, nil); err != nil || id != "" {
		t.Fatal("contention must only defer", id, err)
	}
	lock.Close()

	var wg sync.WaitGroup
	ids := make(chan string, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := replenishGrants(f.root, nil)
			if err != nil {
				t.Error(err)
			}
			if id != "" {
				ids <- id
			}
		}()
	}
	wg.Wait()
	if len(ids) != 1 || len(f.grants()) != 2 {
		t.Fatal("concurrent issuance", len(ids), len(f.grants()))
	}
	second := <-ids
	f.consume(second, 1, 0)

	// Interrupted after the intent: restart completes that ID only.
	a, err := readAuto(f.root)
	if err != nil {
		t.Fatal(err)
	}
	pending := autoGrant{ID: strings.Repeat("c", 32), Tasks: 1, Expires: a.Expires, Reason: "TASK_LIMIT_REACHED"}
	a.Grants = append(a.Grants, pending)
	if err := writeAuto(f.root, a); err != nil {
		t.Fatal(err)
	}
	if s := f.status(time.Now()); s.Tasks != (autoBudget{3, 2, 1, 0}) {
		t.Fatalf("intent not counted: %+v", s)
	}
	if id := f.issue(time.Now()); id != pending.ID || len(f.grants()) != 3 || f.issue(time.Now()) != "" {
		t.Fatal("interrupted issuance not completed exactly once", id)
	}
	if s := f.status(time.Now()); s.Tasks != (autoBudget{3, 2, 1, 0}) {
		t.Fatalf("resume allocated twice: %+v", s)
	}

	// Interrupted between grant directory and inventory stays fail-closed.
	orphan := filepath.Join(f.root, "grant-"+strings.Repeat("d", 32))
	if err := os.Mkdir(orphan, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := replenishGrants(f.root, nil); err == nil {
		t.Fatal("unregistered grant state accepted")
	}
}

func TestAutoGrantsPauseAndStop(t *testing.T) {
	blocked := func(f *autoFixture, state string) {
		t.Helper()
		before := len(f.grants())
		if s := f.status(time.Now()); s.State != state || f.issue(time.Now()) != "" || len(f.grants()) != before {
			t.Fatalf("want %s: %+v", state, s)
		}
	}
	start := func() (*autoFixture, string) {
		f := newAutoFixture(t, false)
		id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 6})
		f.consume(id, 1, 0) // a refill would now be due
		return f, id
	}

	f, _ := start()
	if err := stopState(f.root); err != nil {
		t.Fatal(err)
	}
	blocked(f, "SUPERVISOR_STOPPED")

	f, id := start()
	if err := revokeGrant(f.root, id); err != nil {
		t.Fatal(err)
	}
	blocked(f, "GRANT_REVOKED")

	f, id = start()
	g := f.grant(id)
	for key, r := range g.Journal.Records {
		r.State, r.RemoteID = "UNCERTAIN", 0
		g.Journal.Records[key] = r
	}
	if err := writeJournal(g.Dir, g.Journal); err != nil {
		t.Fatal(err)
	}
	blocked(f, "UNRESOLVED_HISTORY")
	// Abandoning is the Owner's decision about that work, not a resume.
	if err := revokeGrant(f.root, id); err != nil {
		t.Fatal(err)
	}
	if err := abandonLocked(f.grant(id), mustDigest(t, f.grant(id))); err != nil {
		t.Fatal(err)
	}
	blocked(f, "GRANT_REVOKED")

	// A different saved scope, wider or not, pauses; restoring it resumes.
	f, _ = start()
	wider := f.p
	wider.ApprovedHeads = append([]string{strings.Repeat("1", 40)}, f.head)
	preview, err := projectSetup(f.root, wider, "")
	if err != nil || preview["pauses_automatic_grants"] != true {
		t.Fatal("setup does not disclose the pause", err)
	}
	f.setup(wider)
	blocked(f, "CONFIGURATION_CHANGED")
	f.setup(f.p)
	if f.issue(time.Now()) == "" {
		t.Fatal("approved configuration did not resume")
	}

	// A separately approved grant on the Issue is never doubled.
	f, _ = start()
	manual := f.p
	manual.MaxTasks, manual.After = 1, 100
	manualID, err := enrollGrant(f.root, manual)
	if err != nil {
		t.Fatal(err)
	}
	blocked(f, "MANUAL_GRANT_ACTIVE")
	f.consume(manualID, 1, 0)
	if f.issue(time.Now()) == "" {
		t.Fatal("did not resume after the manual grant ended")
	}

	// Owner stop ends issuance and leaves issued grants usable.
	f, id = start()
	live := f.issue(time.Now())
	var out bytes.Buffer
	if err := autoStopCLI([]string{"--state", f.root}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Still usable: grant "+live) || !strings.Contains(out.String(), "grant-revoke") || strings.Contains(out.String(), id) {
		t.Fatalf("stop report:\n%s", out.String())
	}
	if g := f.grant(live); !allowed(g.Dir, g.Policy) {
		t.Fatal("auto-stop revoked an issued grant")
	}
	f.consume(live, 1, 0)
	blocked(f, "OWNER_STOPPED")
}

func mustDigest(t *testing.T, g retainedGrant) string {
	t.Helper()
	sha, err := grantJournalDigest(g)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// The Supervisor step issues the next grant itself. A task already executed, or
// addressed to the ended grant, does not run again under the new one.
func TestSupervisorStepContinuesOnNewGrantWithoutReplay(t *testing.T) {
	f := newAutoFixture(t, false)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 2})
	old := grantComment(f.grant(first).Policy, f.head, taskID, 101)
	list := []Comment{old}
	launches, next := 0, 0
	step := func() (bool, bool) {
		t.Helper()
		worked, active, err := supervisorStep(context.Background(), f.root, nil, f.grants(), &next,
			func(ctx context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
				api := &fakeRemote{p: g.Policy, list: list, postBase: 200 + 100*int64(launches)}
				return runCycleWithHistory(ctx, g.Dir, g.Policy, g.Journal, api,
					func(ctx context.Context, p Policy, task Task) (Terminal, error) {
						launches++
						return success(ctx, p, task)
					}, nil, prior)
			})
		if err != nil {
			t.Fatal(err)
		}
		return worked, active
	}
	if worked, _ := step(); !worked || launches != 1 {
		t.Fatal("first task")
	}
	if worked, _ := step(); !worked || len(f.grants()) != 2 || launches != 1 {
		t.Fatal("no automatic grant after the cap", worked, launches)
	}
	// The published task and its result are still on the Issue.
	g := f.grant(first)
	for _, r := range g.Journal.Records {
		result := old
		result.ID, result.Body, result.User.ID = r.RemoteID, r.Body, f.p.Publisher
		list = append(list, result)
	}
	if worked, active := step(); worked || !active || launches != 1 {
		t.Fatal("ended grant's task ran again", worked, launches)
	}
}

func TestAutoGrantsDisabledByDefaultAndCompatible(t *testing.T) {
	f := newAutoFixture(t, false)
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	plan, _, err := authorizeProject(f.root, expiry, 1, "", afterHundred)
	if err != nil {
		t.Fatal(err)
	}
	_, id, err := authorizeProject(f.root, expiry, 1, plan["approval_sha256"].(string), afterHundred)
	if err != nil {
		t.Fatal(err)
	}
	f.consume(id, 1, 0)
	if got, err := replenishGrants(f.root, nil); err != nil || got != "" || len(f.grants()) != 1 {
		t.Fatal("disabled state issued a grant", got, err)
	}
	report, err := supervisorStatusSnapshot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := report["automatic_grants"]; ok || report["next_action"] != "ADD_OR_RENEW_GRANT" {
		t.Fatal("disabled status changed", report["next_action"])
	}
	if _, err := stopAuto(f.root); err == nil {
		t.Fatal("stopped something never enabled")
	}
	// Enabling on existing state keeps the earlier grant and its journal as they were.
	before := f.grant(id)
	digestBefore := mustDigest(t, before)
	f.authorize(deadline(), 1, autoLimits{TotalTasks: 2})
	if after := f.grant(id); mustDigest(t, after) != digestBefore || after.Journal.PolicySHA != before.Journal.PolicySHA || f.status(time.Now()).Tasks.Used != 0 {
		t.Fatal("existing grant changed or counted")
	}
	// Without the file, as an older version sees it, issued grants are ordinary.
	if err := os.Remove(autoPath(f.root)); err != nil {
		t.Fatal(err)
	}
	if len(f.grants()) != 2 {
		t.Fatal("issued grant depends on the automatic authorization")
	}
}

func TestAutoGrantApprovalAndReview(t *testing.T) {
	f := newAutoFixture(t, true)
	end := deadline()
	limits := autoLimits{TotalTasks: 20, TotalItems: 6}
	var out bytes.Buffer
	steps := 0
	step := func(approval string) (map[string]any, error) {
		steps++
		plan, _, err := authorizeProjectWith(f.root, end, 0, &limits, approval, afterHundred)
		return plan, err
	}
	if err := runProjectSteps("authorize", strings.NewReader("\n"), &out, step); err == nil {
		t.Fatal("enabled without approval")
	}
	if _, err := os.Stat(f.root); !os.IsNotExist(err) {
		t.Fatal("preview wrote state")
	}
	for _, want := range []string{"Authorize automatic grants on #50, up to 20 tasks until", "Total 20 tasks and 6 new work items",
		"absolute deadline", "Each grant: up to 10 tasks, until the deadline", "PRs of an ended grant are not transferred",
		"agent-dispatcher auto-stop --state"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("review lacks %q:\n%s", want, out.String())
		}
	}
	plan, _, err := authorizeProjectWith(f.root, end, 0, &limits, "", afterHundred)
	if err != nil {
		t.Fatal(err)
	}
	wider := autoLimits{TotalTasks: 21, TotalItems: 6}
	if _, _, err := authorizeProjectWith(f.root, end, 0, &wider, plan["approval_sha256"].(string), afterHundred); err == nil {
		t.Fatal("approval reused for a larger total")
	}
	if err := runProjectSteps("authorize", strings.NewReader("y\n"), io.Discard, step); err != nil {
		t.Fatal(err)
	}
	if _, _, err := authorizeProjectWith(f.root, end, 0, &limits, plan["approval_sha256"].(string), afterHundred); err == nil {
		t.Fatal("approval replayed")
	}

	// One confirmation covered both grants; manual operation needs one each.
	first := f.grants()[0].Policy.GrantID
	f.consume(first, 3, 3)
	if f.issue(time.Now()) == "" {
		t.Fatal("refill")
	}
	if report, err := supervisorStatusSnapshot(f.root); err != nil {
		t.Fatal(err)
	} else {
		var summary bytes.Buffer
		if err := writeSupervisorSummary(&summary, report, false, false); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Automatic grants  #50  ACTIVE until", "No Owner action needed.",
			"Tasks       3 used, 17 held by grants, 0 unissued of 20", "Work items  3 used, 3 held by grants, 0 unissued of 6",
			"(new work-item slots used up)"} {
			if !strings.Contains(summary.String(), want) {
				t.Fatalf("summary lacks %q:\n%s", want, summary.String())
			}
		}
	}

	for _, bad := range []autoLimits{{TotalTasks: 0}, {TotalTasks: maxAutoTasks + 1, TotalItems: 1}, {TotalTasks: 5},
		{TotalTasks: 5, TotalItems: 6}, {TotalTasks: 5, TotalItems: 1, GrantDuration: time.Second},
		{TotalTasks: 5, TotalItems: 1, GrantDuration: time.Hour}} {
		if _, _, err := authorizeProjectWith(newAutoFixture(t, true).root, end, 0, &bad, "", afterHundred); err == nil {
			t.Fatalf("unbounded limits accepted: %+v", bad)
		}
	}
}

// Sealing an expired grant must not swallow the Owner's later revocation.
func TestAutoGrantsRevokingSealedGrantStopsIssuance(t *testing.T) {
	f := newAutoFixture(t, false)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 4, GrantDuration: 24 * time.Hour})
	later := time.Now().Add(25 * time.Hour)
	second := f.issue(later)
	if second == "" || f.status(later).State != "ACTIVE" {
		t.Fatal("renewal")
	}
	if err := revokeGrant(f.root, first); err != nil {
		t.Fatal(err)
	}
	f.consume(second, 1, 0)
	if s := f.status(later); s.State != "GRANT_REVOKED" || f.issue(later) != "" {
		t.Fatalf("revocation of a sealed grant ignored: %+v", s)
	}
}

// Revocation waits for a brief holder of the inventory lock instead of failing.
func TestRevocationWaitsForInventoryLock(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 2})
	lock, err := lockNamedState(f.root, "inventory.lock")
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { lock.Close() })
	if err := revokeGrant(f.root, id); err != nil {
		t.Fatal(err)
	}
	if g := f.grant(id); allowed(g.Dir, g.Policy) {
		t.Fatal("not revoked")
	}
}

// A first issuance interrupted on a new root cannot be started; the advice is
// to authorize again, which works.
func TestAutoGrantsInterruptedFirstIssuance(t *testing.T) {
	f := newAutoFixture(t, false)
	p := f.p
	p.MaxTasks, p.After = 1, 100
	if err := createSupervisor(f.root, p); err != nil {
		t.Fatal(err)
	}
	c, _, err := readProject(f.root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := newAutoAuthorization(c, deadline(), 1, autoLimits{TotalTasks: 2})
	if err != nil {
		t.Fatal(err)
	}
	a.After = 100
	a.Grants = []autoGrant{{ID: strings.Repeat("e", 32), Tasks: 1, Expires: a.Expires, Reason: "INITIAL"}}
	if err := writeAuto(f.root, a); err != nil {
		t.Fatal(err)
	}
	report, err := supervisorStatusSnapshot(f.root)
	if err != nil || report["next_action"] != "ADD_OR_RENEW_GRANT" {
		t.Fatal("advised a start that cannot succeed", report["next_action"], err)
	}
	f.authorize(deadline(), 1, autoLimits{TotalTasks: 2})
}

// Replacing the envelope and failing to issue leaves the earlier one in force.
func TestAutoGrantsFailedReplacementKeepsPreviousApproval(t *testing.T) {
	f := newAutoFixture(t, false)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 3})
	f.consume(first, 1, 0)
	before, err := readPrivate(autoPath(f.root), maxAutoFile)
	if err != nil {
		t.Fatal(err)
	}
	other := f.p
	other.Issue++
	f.setup(other)
	limits := autoLimits{TotalTasks: 2}
	end := deadline()
	plan, _, err := authorizeProjectWith(f.root, end, 1, &limits, "", afterHundred)
	if err != nil {
		t.Fatal(err)
	}
	// Enrollment, after the approval is accepted, cannot use this scanner.
	breaking := func(p Policy) (int64, error) { return 100, os.Remove(p.scannerPath()) }
	if _, _, err := authorizeProjectWith(f.root, end, 1, &limits, plan["approval_sha256"].(string), breaking); err == nil {
		t.Fatal("enrollment unexpectedly succeeded")
	}
	after, err := readPrivate(autoPath(f.root), maxAutoFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("previous approval changed by a failed command", err)
	}
}

// A root for replacing an approval (3 tasks, 1 used by a finished grant), or a
// new one. Returns the approval file as it was, nil without one.
func (f *autoFixture) earlierApproval(exists bool) []byte {
	f.t.Helper()
	if !exists {
		return nil
	}
	f.consume(f.authorize(deadline(), 1, autoLimits{TotalTasks: 3}), 1, 0)
	before, err := os.ReadFile(autoPath(f.root))
	if err != nil {
		f.t.Fatal(err)
	}
	return before
}

// Approve 5 tasks, one per grant, while inject makes a state change fail.
func (f *autoFixture) failAuthorize(inject func()) error {
	f.t.Helper()
	limits, end := autoLimits{TotalTasks: 5}, deadline()
	plan, _, err := authorizeProjectWith(f.root, end, 1, &limits, "", afterHundred)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(healState)
	inject()
	_, id, err := authorizeProjectWith(f.root, end, 1, &limits, plan["approval_sha256"].(string), afterHundred)
	healState()
	if !errors.Is(err, errInjected) || id != "" {
		f.t.Fatal("failure not reported", id, err)
	}
	return err
}

// Every state change of the first issuance fails once. Either the grant does
// not exist and the earlier approval is back, or it exists and only the new
// approval counts it.
func TestAutoGrantsFirstIssuanceFailure(t *testing.T) {
	for _, tc := range []struct {
		target      string
		nth         int
		afterRename bool
		registered  bool
	}{
		// The approval, then the recorded ID.
		{"auto.json", 1, false, false}, {"auto.json", 1, true, false},
		{"auto.json", 2, false, false}, {"auto.json", 2, true, false},
		// The commit, then the final name.
		{"inventory.json", 1, false, false}, {"inventory.json", 1, true, true},
		{"grant-", 1, false, true}, {"grant-", 1, true, true},
	} {
		for _, replacing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-%d-sync=%t-replacing=%t", tc.target, tc.nth, tc.afterRename, replacing), func(t *testing.T) {
				f := newAutoFixture(t, false)
				before := f.earlierApproval(replacing)
				err := f.failAuthorize(func() { failState(t, tc.target, tc.nth, tc.afterRename) })
				var unconfirmed *unconfirmedEnrollment
				if errors.As(err, &unconfirmed) != tc.registered {
					t.Fatal("outcome", err)
				}
				retained := 0
				if replacing {
					retained = 1
				}

				if !tc.registered {
					if len(f.grants()) != retained {
						t.Fatal("grant registered", len(f.grants()))
					}
					if !replacing {
						if s := f.status(time.Now()); s.State != "OWNER_STOPPED" || f.issue(time.Now()) != "" {
							t.Fatalf("failed command left authority: %+v", s)
						}
						f.authorize(deadline(), 1, autoLimits{TotalTasks: 5})
						return
					}
					if after, err := os.ReadFile(autoPath(f.root)); err != nil || !bytes.Equal(before, after) {
						t.Fatal("earlier approval not kept", err)
					}
					if f.issue(time.Now()) == "" || f.status(time.Now()).Tasks != (autoBudget{3, 1, 1, 1}) {
						t.Fatalf("earlier approval: %+v", f.status(time.Now()))
					}
					return
				}

				if !unconfirmed.Registered || !strings.Contains(err.Error(), unconfirmed.ID) || !strings.Contains(err.Error(), "check summary") {
					t.Fatal("Owner cannot identify the grant:", err)
				}
				// The Owner checks first, before anything else reads the state.
				var out bytes.Buffer
				if err := summaryCLI([]string{"--state", f.root}, &out); err != nil || !strings.Contains(out.String(), "Last issued "+unconfirmed.ID) || !strings.Contains(out.String(), "of 5") {
					t.Fatalf("summary: %v\n%s", err, out.String())
				}
				if g := f.grant(unconfirmed.ID); !allowed(g.Dir, g.Policy) {
					t.Fatal("registered grant not usable")
				}
				limits := autoLimits{TotalTasks: 5}
				if _, _, err := authorizeProjectWith(f.root, deadline(), 1, &limits, "", afterHundred); err == nil || !strings.Contains(err.Error(), unconfirmed.ID) {
					t.Fatal("repeated command not refused:", err)
				}
				if f.issue(time.Now()) != "" || len(f.grants()) != retained+1 || f.status(time.Now()).Tasks != (autoBudget{5, 0, 1, 4}) {
					t.Fatalf("issued twice or not counted: %d %+v", len(f.grants()), f.status(time.Now()))
				}
				f.consume(unconfirmed.ID, 1, 0)
				if f.issue(time.Now()) == "" || f.status(time.Now()).Tasks != (autoBudget{5, 1, 1, 3}) {
					t.Fatalf("budget after the uncertain grant: %+v", f.status(time.Now()))
				}
			})
		}
	}
}

// The inventory cannot be read back, so nobody knows whether the grant exists.
// Nothing is issued meanwhile, and either way only the recorded ID remains.
func TestAutoGrantsUnknownFirstIssuance(t *testing.T) {
	for _, written := range []bool{false, true} {
		f := newAutoFixture(t, false)
		f.earlierApproval(true)
		inventory := filepath.Join(f.root, "inventory.json")
		err := f.failAuthorize(func() {
			renameState = func(from, to string) error {
				if to != inventory {
					return os.Rename(from, to)
				}
				if written {
					if err := os.Rename(from, to); err != nil {
						return err
					}
				}
				if err := os.Chmod(to, 0644); err != nil {
					return err
				}
				return errInjected
			}
		})
		var unconfirmed *unconfirmedEnrollment
		if !errors.As(err, &unconfirmed) || unconfirmed.Registered || !strings.Contains(err.Error(), "may be registered") {
			t.Fatal("unknown outcome not reported:", err)
		}
		if id, err := replenishGrants(f.root, nil); err == nil || id != "" {
			t.Fatal("issued on unknown state", id, err)
		}
		a, err := readAuto(f.root)
		if err != nil || a.TotalTasks != 5 || len(a.Grants) != 1 || a.Grants[0].ID != unconfirmed.ID {
			t.Fatalf("recorded ID lost: %+v %v", a, err)
		}
		if err := os.Chmod(inventory, 0600); err != nil {
			t.Fatal(err)
		}
		want := unconfirmed.ID // completed under the same ID
		if written {
			want = "" // already registered
		}
		if id := f.issue(time.Now()); id != want || f.issue(time.Now()) != "" {
			t.Fatal("not resolved to the recorded grant", id)
		}
		f.grant(unconfirmed.ID)
		if s := f.status(time.Now()); len(f.grants()) != 2 || s.Tasks != (autoBudget{5, 0, 1, 4}) {
			t.Fatalf("budget: %d %+v", len(f.grants()), s)
		}
	}
}

// The new approval could not be withdrawn: the Owner is told how to end it.
func TestAutoGrantsFailedWithdrawalIsReported(t *testing.T) {
	f := newAutoFixture(t, false)
	f.earlierApproval(true)
	approvals := 0
	err := f.failAuthorize(func() {
		renameState = func(from, to string) error {
			switch filepath.Base(to) {
			case "inventory.json":
				return errInjected
			case "auto.json":
				if approvals++; approvals > 2 {
					return errInjected
				}
			}
			return os.Rename(from, to)
		}
	})
	if !strings.Contains(err.Error(), "may still be in force") || !strings.Contains(err.Error(), "auto-stop") {
		t.Fatal(err)
	}
	if _, err := stopAuto(f.root); err != nil {
		t.Fatal(err)
	}
	if s := f.status(time.Now()); s.State != "OWNER_STOPPED" || f.issue(time.Now()) != "" || len(f.grants()) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestAutoGrantsHandMadeStopIsARevocation(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 3})
	stop := filepath.Join(f.grant(id).Dir, "STOP")
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stop, 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := replenishGrants(f.root, nil); err != nil || got != "" {
		t.Fatal("hand-made STOP halted or refilled", got, err)
	}
	if s := f.status(time.Now()); s.State != "GRANT_REVOKED" {
		t.Fatal(s.State)
	}
	if _, err := supervisorStatusSnapshot(f.root); err != nil {
		t.Fatal("status lost", err)
	}
	if err := revokeGrant(f.root, id); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetSealIsCompleteAndNeverReplacesOwnerStop(t *testing.T) {
	dir := t.TempDir()
	if err := sealGrant(dir); err != nil {
		t.Fatal(err)
	}
	if content, _ := stopContent(dir); content != sealedStop {
		t.Fatal("seal", content)
	}
	other := t.TempDir()
	path := filepath.Join(other, "STOP")
	if err := writeNew(path, []byte("OWNER_STOP\n")); err != nil {
		t.Fatal(err)
	}
	if err := sealGrant(other); err != nil {
		t.Fatal(err)
	}
	if content, _ := stopContent(other); content != "OWNER_STOP\n" {
		t.Fatal("seal replaced the Owner's STOP", content)
	}
	for _, d := range []string{dir, other} {
		entries, err := os.ReadDir(d)
		if err != nil || len(entries) != 1 {
			t.Fatal("temporary seal left behind", entries, err)
		}
	}
}

func TestAutoGrantsTotalsMustFitOneApproval(t *testing.T) {
	for _, bad := range []struct {
		dynamic bool
		tasks   int
		l       autoLimits
	}{{false, 1, autoLimits{TotalTasks: maxAutoGrants + 1}}, {true, 1, autoLimits{TotalTasks: 40, TotalItems: 33}}} {
		f := newAutoFixture(t, bad.dynamic)
		if _, _, err := authorizeProjectWith(f.root, deadline(), bad.tasks, &bad.l, "", afterHundred); err == nil || !strings.Contains(err.Error(), "can issue only 32") {
			t.Fatal("unreachable totals accepted", err)
		}
	}
	f := newAutoFixture(t, false)
	l := autoLimits{TotalTasks: maxAutoGrants}
	if _, _, err := authorizeProjectWith(f.root, deadline(), 1, &l, "", afterHundred); err != nil {
		t.Fatal(err)
	}
}

func (f *autoFixture) editAuto(change func(*autoAuthorization)) {
	f.t.Helper()
	a, err := readAuto(f.root)
	if err != nil || a == nil {
		f.t.Fatal("automatic authorization", err)
	}
	change(a)
	if err := writeAuto(f.root, a); err != nil {
		f.t.Fatal(err)
	}
}

// The policy of a separately authorized grant on another Issue.
func (f *autoFixture) manual() Policy {
	p := f.p
	p.Issue++
	p.MaxTasks, p.After = 1, 100
	return p
}

// Issuance continues past 32 retained grants under a new approval only.
func TestAutoGrantsBeyondRetainedHistory(t *testing.T) {
	f := newAutoFixture(t, false)
	first := f.authorize(deadline(), 1, autoLimits{TotalTasks: 4})
	f.consume(first, 1, 0)
	seedGrants(t, f.root, f.manual(), legacyRetainedGrants-1, true)

	// An approval from before max_grants was given for 32 grants in total.
	f.editAuto(func(a *autoAuthorization) { a.MaxGrants = 0 })
	if data, err := os.ReadFile(autoPath(f.root)); err != nil || strings.Contains(string(data), "max_grants") {
		t.Fatal("earlier format not reproduced", err)
	}
	if s := f.status(time.Now()); s.State != "APPROVAL_GRANT_LIMIT_REACHED" || f.issue(time.Now()) != "" || len(f.grants()) != legacyRetainedGrants {
		t.Fatalf("earlier approval widened: %+v", s)
	}
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 4})
	f.consume(id, 1, 0)
	if f.issue(time.Now()) == "" || len(f.grants()) != legacyRetainedGrants+2 {
		t.Fatal("new approval still bound by retained history", f.status(time.Now()))
	}
}

func TestAutoGrantsStopAtApprovalGrantLimit(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 5})
	f.editAuto(func(a *autoAuthorization) {
		if a.MaxGrants != maxAutoGrants {
			t.Fatal("approval does not record its grant limit", a.MaxGrants)
		}
		a.MaxGrants = 2
	})
	f.consume(id, 1, 0)
	id = f.issue(time.Now())
	f.consume(id, 1, 0)
	if s := f.status(time.Now()); s.State != "APPROVAL_GRANT_LIMIT_REACHED" || s.Tasks != (autoBudget{5, 2, 0, 3}) || f.issue(time.Now()) != "" {
		t.Fatalf("issued beyond the approval: %+v", s)
	}
}

// Without an active slot nothing is written, including the approval file.
func TestAutoGrantsWaitForActiveSlot(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 3})
	f.consume(id, 1, 0)
	others := seedGrants(t, f.root, f.manual(), maxActiveGrants, false)
	before, err := os.ReadFile(autoPath(f.root))
	if err != nil {
		t.Fatal(err)
	}
	root := rootState(t, f.root)
	if s := f.status(time.Now()); s.State != "ACTIVE_GRANT_LIMIT_REACHED" || f.issue(time.Now()) != "" {
		t.Fatalf("33rd active grant issued: %+v", s)
	}
	limits := autoLimits{TotalTasks: 2}
	if _, _, err := authorizeProjectWith(f.root, deadline(), 1, &limits, "", afterHundred); err == nil || !strings.Contains(err.Error(), "grant capacity reached") {
		t.Fatal("authorized without an active slot", err)
	}
	if after, err := os.ReadFile(autoPath(f.root)); err != nil || !bytes.Equal(before, after) || rootState(t, f.root) != root {
		t.Fatal("refusal changed state", err)
	}
	if err := revokeGrant(f.root, others[0]); err != nil {
		t.Fatal(err)
	}
	if f.issue(time.Now()) == "" {
		t.Fatal("did not continue once a slot was free")
	}
}

func TestAutoGrantsInterruptedEnrollmentKeepsBudget(t *testing.T) {
	f := newAutoFixture(t, false)
	id := f.authorize(deadline(), 1, autoLimits{TotalTasks: 3})
	f.consume(id, 1, 0)

	// Intent recorded and enrollment begun, but not committed.
	pending := strings.Repeat("c", 32)
	f.editAuto(func(a *autoAuthorization) {
		a.Grants = append(a.Grants, autoGrant{ID: pending, Tasks: 1, Expires: a.Expires, Reason: "TASK_LIMIT_REACHED"})
	})
	if err := os.Mkdir(enrollmentDir(f.root, pending), 0700); err != nil {
		t.Fatal(err)
	}
	want := autoBudget{3, 1, 1, 1}
	if s := f.status(time.Now()); s.Tasks != want {
		t.Fatalf("intent not counted: %+v", s)
	}
	if got := f.issue(time.Now()); got != pending || len(f.grants()) != 2 {
		t.Fatal("not completed under the same ID", got)
	}

	// Committed, but not renamed.
	if err := os.Rename(grantDir(f.root, pending), enrollmentDir(f.root, pending)); err != nil {
		t.Fatal(err)
	}
	if got := f.issue(time.Now()); got != "" || len(f.grants()) != 2 || f.status(time.Now()).Tasks != want {
		t.Fatalf("allocated twice: %q %+v", got, f.status(time.Now()))
	}
}

// A new approval does not end older grants, so it names them, and auto-stop
// still lists them while the supervisor is stopped.
func TestAutoGrantsOlderGrantsAreDisclosed(t *testing.T) {
	f := newAutoFixture(t, false)
	old := f.authorize(deadline(), 1, autoLimits{TotalTasks: 2})
	other := f.p
	other.Issue++
	f.setup(other)
	limits := autoLimits{TotalTasks: 2}
	end := deadline()
	var out bytes.Buffer
	err := runProjectSteps("authorize", strings.NewReader("y\n"), &out, func(approval string) (map[string]any, error) {
		plan, _, err := authorizeProjectWith(f.root, end, 1, &limits, approval, afterHundred)
		return plan, err
	})
	if err != nil || !strings.Contains(out.String(), "Already usable, not counted here: "+old) {
		t.Fatalf("older grant not disclosed: %v\n%s", err, out.String())
	}
	if err := stopState(f.root); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := autoStopCLI([]string{"--state", f.root}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Still usable: grant "+old) || !strings.Contains(out.String(), "after recovery") {
		t.Fatalf("usable grants hidden by the supervisor STOP:\n%s", out.String())
	}
}
