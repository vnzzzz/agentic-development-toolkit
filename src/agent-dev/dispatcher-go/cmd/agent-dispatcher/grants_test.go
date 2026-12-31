package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// Synthetic retained grants, written as enrollment leaves them but with a
// single inventory write. A finished one is sealed like an expired grant.
func seedGrants(t *testing.T, root string, p Policy, n int, finished bool) []string {
	t.Helper()
	i, err := readInventoryIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range n {
		id, err := randomGrantID()
		if err != nil {
			t.Fatal(err)
		}
		p.GrantID = id
		dir := grantDir(root, id)
		if err := initState(dir, p); err != nil {
			t.Fatal(err)
		}
		_, j, err := loadHistory(dir)
		if err != nil {
			t.Fatal(err)
		}
		if finished {
			if err := sealGrant(dir); err != nil {
				t.Fatal(err)
			}
		}
		i.Grants = append(i.Grants, grantEntry{ID: id, PolicySHA: j.PolicySHA})
		ids = append(ids, id)
	}
	if err := saveInventory(root, i); err != nil {
		t.Fatal(err)
	}
	return ids
}

// Names in the root and the inventory bytes: what a refusal must not change.
func rootState(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	state := string(data)
	for _, entry := range entries {
		state += "\n" + entry.Name()
	}
	return state
}

func shortLockWait(t *testing.T, wait time.Duration) {
	t.Helper()
	before := stateLockWait
	stateLockWait = wait
	t.Cleanup(func() { stateLockWait = before })
}

func TestActiveSlotsAreSeparateFromHistory(t *testing.T) {
	root, p, first, _ := grantFixture(t)
	seedGrants(t, root, p, 40, true)
	seedGrants(t, root, p, maxActiveGrants-2, false)
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal("history used an active slot:", err)
	}
	before := rootState(t, root)
	// Every call reads the state from disk, as after a restart.
	for range 2 {
		if _, err := enrollGrant(root, p); err == nil || !strings.Contains(err.Error(), "32 of 32 active slots") {
			t.Fatal("33rd active grant:", err)
		}
	}
	if rootState(t, root) != before {
		t.Fatal("refused enrollment changed the state root")
	}
	report := summaryJSON(t, root)
	for key, want := range map[string]float64{"grant_capacity": 32, "active_grants": 32, "grant_slots_remaining": 0,
		"enrollable_grants": 0, "retained_grants": 72, "retained_grant_capacity": maxRetainedGrants} {
		if report[key] != want {
			t.Errorf("%s = %v, want %v", key, report[key], want)
		}
	}
	var out bytes.Buffer
	if err := summaryCLI([]string{"--state", root}, &out); err != nil || !strings.Contains(out.String(), "32 of 32 active  |  72 retained as history") {
		t.Fatal("summary does not separate slots from history", out.String(), err)
	}
	if err := revokeGrant(root, first); err != nil {
		t.Fatal(err)
	}
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal("revocation did not free a slot:", err)
	}
	if _, grants, err := snapshotInventory(root); err != nil || len(grants) != 73 || grants[0].Policy.GrantID != first {
		t.Fatal("history not retained", len(grants), err)
	}
}

// A slot given away on expiry stays given away when the clock goes back.
func TestExpiredSlotIsNotRevivedByEarlierClock(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	seedGrants(t, root, p, maxActiveGrants-1, false)
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	later := p.Expires.Add(time.Second)
	next := p
	next.Expires = p.Expires.Add(time.Hour)
	if err := enrollGrantAs(root, i, grants, next, strings.Repeat("a", 32), later); err != nil {
		t.Fatal(err)
	}
	// time.Now is again before the first expiry.
	_, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != maxActiveGrants+1 {
		t.Fatal(len(grants), err)
	}
	open := 0
	for _, g := range grants {
		if allowed(g.Dir, g.Policy) {
			open++
		}
	}
	if open != 1 || activeGrants(grants, time.Now()) != 1 {
		t.Fatal("earlier clock revived expired grants", open, activeGrants(grants, time.Now()))
	}

	// The Supervisor seals on its own, without any new grant.
	root, p, id, _ := grantFixture(t)
	if _, _, err := pollInventory(root, nil, p.Expires.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if content, _ := stopContent(grantDir(root, id)); content != sealedStop {
		t.Fatal("expired grant not sealed", content)
	}
}

func TestUnresolvedGrantKeepsItsSlot(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	if err := transition(g.Dir, g.Journal, Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "RESERVED"}); err != nil {
		t.Fatal(err)
	}
	later := p.Expires.Add(time.Second)
	if activeGrants(grants, later) != 1 {
		t.Fatal("unresolved work freed its slot")
	}
	if err := sealExpired(grants, later); err != nil {
		t.Fatal(err)
	}
	if _, stopped := stopContent(g.Dir); stopped {
		t.Fatal("unresolved work closed without the Owner")
	}
}

func TestRetainedHistoryLimitFitsInventoryFile(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, err := readInventoryIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	i.Workspace = "/" + strings.Repeat("w", 4095)
	entry := func(n int) grantEntry {
		return grantEntry{ID: fmt.Sprintf("%032x", n), PolicySHA: strings.Repeat("f", 64)}
	}
	for n := len(i.Grants); n < maxRetainedGrants; n++ {
		i.Grants = append(i.Grants, entry(n))
	}
	if err := saveInventory(root, i); err != nil {
		t.Fatal("full history does not fit:", err)
	}
	if got, err := readInventoryIndex(root); err != nil || len(got.Grants) != maxRetainedGrants {
		t.Fatal("full history unreadable:", len(got.Grants), err)
	}
	full := make([]retainedGrant, maxRetainedGrants)
	if err := enrollmentCapacity(full, time.Now()); err == nil || !strings.Contains(err.Error(), "history is full") {
		t.Fatal(err)
	}
	if got := (&autoAuthorization{MaxGrants: 1}).grantLimit(0, full, time.Now()); got != "GRANT_CAPACITY_REACHED" {
		t.Fatal(got)
	}
	i.Grants = append(i.Grants, entry(maxRetainedGrants))
	if err := saveInventory(root, i); err != nil {
		t.Fatal(err)
	}
	if _, err := readInventoryIndex(root); err == nil {
		t.Fatal("history beyond the limit accepted")
	}
}

// Free slots do not depend on history; what can still be added does.
func TestLastRetainedGrantAndFreeSlots(t *testing.T) {
	for _, tc := range []struct{ active, retained, slots, enrollable int }{
		{0, 0, 32, 32}, {0, 7968, 32, 32}, {0, 7969, 32, 31}, {2, 7998, 30, 2}, {0, 7999, 32, 1}, {31, 7999, 1, 1},
		{32, 7999, 0, 0}, {0, 8000, 32, 0}, {33, 100, 0, 0}, {0, 8001, 32, 0},
	} {
		if slots, enrollable := grantSlotsLeft(tc.active), enrollableGrants(tc.active, tc.retained); slots != tc.slots || enrollable != tc.enrollable {
			t.Errorf("%+v: %d free slots, %d enrollable", tc, slots, enrollable)
		}
	}

	root, p, _, _ := grantFixture(t)
	i, err := readInventoryIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	for n := len(i.Grants); n < maxRetainedGrants-1; n++ {
		i.Grants = append(i.Grants, grantEntry{ID: fmt.Sprintf("%032x", n), PolicySHA: strings.Repeat("f", 64)})
	}
	if err := saveInventory(root, i); err != nil {
		t.Fatal(err)
	}
	finished := make([]retainedGrant, maxRetainedGrants)
	for n := range finished {
		finished[n] = retainedGrant{Abandoned: true, Journal: &Journal{}}
	}
	if got := (&autoAuthorization{MaxGrants: 1}).grantLimit(0, finished[1:], time.Now()); got != "" {
		t.Fatal("automatic issuance refused the last grant:", got)
	}
	if err := enrollGrantAs(root, i, finished[1:], p, strings.Repeat("a", 32), time.Now()); err != nil {
		t.Fatal("grant 8000 refused:", err)
	}
	if i, err = readInventoryIndex(root); err != nil || len(i.Grants) != maxRetainedGrants {
		t.Fatal(len(i.Grants), err)
	}
	before := rootState(t, root)
	if err := enrollGrantAs(root, i, finished, p, strings.Repeat("b", 32), time.Now()); err == nil || !strings.Contains(err.Error(), "history is full") || rootState(t, root) != before {
		t.Fatal("grant 8001:", err)
	}

	// The synthetic entries have no directories, so only two grants are intact.
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if report["active_grants"] != 2 || report["grant_slots_remaining"] != 30 || report["enrollable_grants"] != 0 || report["retained_grants"] != maxRetainedGrants {
		t.Fatal("status", report["active_grants"], report["grant_slots_remaining"], report["enrollable_grants"], report["retained_grants"])
	}
	var out bytes.Buffer
	if err := writeSupervisorSummary(&out, report, false, false); err != nil || !strings.Contains(out.String(), "0 can still be added; the history limit is lower than the 30 free slots") {
		t.Fatal(out.String(), err)
	}
}

var errInjected = errors.New("injected failure")

func healState() { renameState, syncStateDir = os.Rename, syncDir }

// Fail the nth rename onto a name with this prefix, or, with afterRename, let
// it happen and fail the directory sync that follows it.
func failState(t *testing.T, prefix string, nth int, afterRename bool) {
	t.Helper()
	t.Cleanup(healState)
	armed := false
	renameState = func(from, to string) error {
		if strings.HasPrefix(filepath.Base(to), prefix) {
			if nth--; nth == 0 {
				if !afterRename {
					return errInjected
				}
				armed = true
			}
		}
		return os.Rename(from, to)
	}
	syncStateDir = func(dir string) error {
		if armed {
			armed = false
			return errInjected
		}
		return syncDir(dir)
	}
}

func TestEnrollmentFailureReportsItsOutcome(t *testing.T) {
	for _, tc := range []struct {
		target      string
		afterRename bool
		registered  bool
	}{{"inventory.json", false, false}, {"inventory.json", true, true}, {"grant-", false, true}, {"grant-", true, true}} {
		root, p, _, _ := grantFixture(t)
		failState(t, tc.target, 1, tc.afterRename)
		_, err := enrollGrant(root, p)
		healState()
		var unconfirmed *unconfirmedEnrollment
		if !errors.Is(err, errInjected) || errors.As(err, &unconfirmed) != tc.registered {
			t.Fatalf("%+v: %v", tc, err)
		}
		_, grants, readErr := snapshotInventory(root)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !tc.registered {
			if len(grants) != 1 {
				t.Fatalf("%+v: enrolled after all", tc)
			}
			continue
		}
		if len(grants) != 2 || !unconfirmed.Registered || grants[1].Policy.GrantID != unconfirmed.ID || !strings.Contains(err.Error(), unconfirmed.ID) {
			t.Fatalf("%+v: %d grants, %v", tc, len(grants), err)
		}
	}
}

// A visible but unsynced inventory entry must become durable before its grant
// can run.
func TestUnsyncedEnrollmentDoesNotRun(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	t.Cleanup(healState)
	syncStateDir = func(string) error { return errInjected }
	_, err := enrollGrant(root, p)
	var unconfirmed *unconfirmedEnrollment
	if !errors.As(err, &unconfirmed) {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("grant usable before its enrollment was durable")
	}
	if _, err := os.Lstat(grantDir(root, unconfirmed.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("grant renamed", err)
	}
	healState()
	if _, grants, err := snapshotInventory(root); err != nil || len(grants) != 2 {
		t.Fatal("enrollment not finished", len(grants), err)
	}
}

func TestInterruptedEnrollmentRecovers(t *testing.T) {
	root, p, first, _ := grantFixture(t)
	// Before the commit: the leftover grants nothing and blocks nothing.
	leftover := enrollmentDir(root, strings.Repeat("b", 32))
	if err := os.Mkdir(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal("leftover blocked enrollment:", err)
	}
	if _, err := os.Lstat(leftover); err != nil {
		t.Fatal("unrelated leftover removed:", err)
	}

	// After the commit, before the rename: the next reader finishes it.
	if err := os.Rename(grantDir(root, second), enrollmentDir(root, second)); err != nil {
		t.Fatal(err)
	}
	if _, _, issues, err := scanInventory(root, nil, false); err != nil || len(issues) != 1 || issues[0] != (inventoryIssue{issueGrantInvalid, second}) {
		t.Fatal("reader without the lock:", issues, err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 || !allowed(grants[1].Dir, grants[1].Policy) {
		t.Fatal("committed enrollment not finished:", len(grants), err)
	}

	// A revocation finishes it as well, so the grant never runs.
	if err := os.Rename(grantDir(root, second), enrollmentDir(root, second)); err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, second); err != nil {
		t.Fatal(err)
	}
	if content, _ := stopContent(grantDir(root, second)); content != "OWNER_STOP\n" {
		t.Fatal("interrupted grant not revoked", content)
	}

	// Changed content is never adopted.
	if err := os.Rename(grantDir(root, first), enrollmentDir(root, first)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(enrollmentDir(root, first), "policy.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("changed enrollment adopted")
	}
}

func TestEnrollmentSaveFailureCanBeRepeated(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("c", 32)
	path := filepath.Join(root, "inventory.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	var unconfirmed *unconfirmedEnrollment
	if err := enrollGrantAs(root, i, grants, p, id, time.Now()); err == nil || errors.As(err, &unconfirmed) {
		t.Fatal("a write that never started must be a certain failure:", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	i, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("failed save left state behind:", len(grants), err)
	}
	if err := enrollGrantAs(root, i, grants, p, id, time.Now()); err != nil {
		t.Fatal("repeat after a failed save:", err)
	}
	i, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 2 {
		t.Fatal(len(grants), err)
	}
	if err := enrollGrantAs(root, i, grants, p, id, time.Now()); err == nil {
		t.Fatal("same grant enrolled twice")
	}
}

// Damage blocks execution, never the Owner's view, revocation or STOP.
func TestDamagedStateKeepsStatusRevocationAndStop(t *testing.T) {
	root, p, first, _ := grantFixture(t)
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(grantDir(root, first), "policy.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotInventory(root); err == nil {
		t.Fatal("damaged grant accepted")
	}
	if _, err := enrollGrant(root, p); err == nil {
		t.Fatal("enrolled beside a damaged grant")
	}
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	issues, _ := report["state_issues"].([]inventoryIssue)
	if len(issues) != 1 || issues[0] != (inventoryIssue{issueGrantInvalid, first}) || report["next_action"] != "REVIEW_STATE_INTEGRITY" ||
		len(report["grants"].([]map[string]any)) != 1 || report["retained_grants"] != 2 {
		t.Fatal("damage not reported beside the intact grant", issues, report["next_action"])
	}
	var out bytes.Buffer
	if err := summaryCLI([]string{"--state", root}, &out); err != nil || !strings.Contains(out.String(), "Problem: retained grant missing, invalid or changed: grant "+first) ||
		!strings.Contains(out.String(), second) || strings.Contains(out.String(), "supervisor-start") {
		t.Fatal("summary", out.String(), err)
	}
	if err := revokeGrant(root, second); err != nil {
		t.Fatal("revocation blocked by another grant:", err)
	}
	if err := revokeGrant(root, strings.Repeat("0", 32)); err == nil {
		t.Fatal("unknown grant revoked")
	}
	if err := os.WriteFile(filepath.Join(root, "inventory.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, first); err != nil {
		t.Fatal("revocation needs the inventory file:", err)
	}
	if err := revokeGrant(root, "../"+filepath.Base(root)); err == nil {
		t.Fatal("path accepted as a grant")
	}
	for _, id := range []string{first, second} {
		if content, _ := stopContent(grantDir(root, id)); content != "OWNER_STOP\n" {
			t.Fatal("not revoked", id, content)
		}
	}
	if err := stopState(root); err != nil || !supervisorStopped(root) {
		t.Fatal("STOP blocked by damaged state:", err)
	}
}

func TestHeldInventoryLockIsReportedAndDoesNotBlockStop(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	shortLockWait(t, 50*time.Millisecond)
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	issues, _ := report["state_issues"].([]inventoryIssue)
	if len(issues) != 1 || issues[0].Reason != issueLocked || report["next_action"] != "CHECK_INVENTORY_LOCK" || report["retained_grants"] != 1 {
		t.Fatal("held lock not diagnosed", issues, report["next_action"])
	}
	if _, _, err := pollInventory(root, nil, time.Now()); !errors.Is(err, errDispatcherLocked) {
		t.Fatal("contention not distinguishable from a failure:", err)
	}
	if err := revokeGrant(root, id); err == nil || !strings.Contains(err.Error(), "inventory.lock stayed held") {
		t.Fatal("holder not named:", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lockStateWait(ctx, root, "inventory.lock"); err == nil {
		t.Fatal("wait ignored the stop")
	}
	if err := stopState(root); err != nil {
		t.Fatal("STOP needs the inventory lock:", err)
	}
	if _, grants, err := finalInventory(root, newGrantCache()); err != nil || len(grants) != 1 {
		t.Fatal("clean stop turned into a halt:", err)
	}
	lock.Close()
	if _, _, err := pollInventory(root, nil, time.Now()); err != nil {
		t.Fatal("did not resume after contention:", err)
	}
}

func TestConcurrentEnrollmentStaysWithinActiveSlots(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	seedGrants(t, root, p, maxActiveGrants-5, false)
	shortLockWait(t, 2*time.Minute) // refusals must come from capacity only
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range cap(errs) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := enrollGrant(root, p)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	enrolled := 0
	for err := range errs {
		if err == nil {
			enrolled++
		} else if !strings.Contains(err.Error(), "grant capacity reached") {
			t.Error(err)
		}
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || enrolled != 4 || activeGrants(grants, time.Now()) != maxActiveGrants {
		t.Fatal("concurrent enrollment", enrolled, len(grants), err)
	}
}
