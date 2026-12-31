package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStatusScopeOptInAndBinding(t *testing.T) {
	dir, p, j, head := observedFixture(t)
	legacy := initialStatusSnapshot(p, j)
	old, err := legacy.body()
	if err != nil || strings.Contains(old, "\"scope\"") {
		t.Fatal("legacy status changed", err)
	}
	if _, err := parseStatus(old); err != nil {
		t.Fatal(err)
	}
	p.StateStorage, p.ExecutionBudget, p.PublishScope = "persistent", "grant", true
	p.Profile = ""
	p.Profiles = map[string]ExecutionProfile{"inspect": {Mode: "goal-readonly"}, "check": {Mode: "command", Argv: []string{"/private/command", "PRIVATE_ARGUMENT"}}}
	s := initialStatusSnapshot(p, j)
	body, err := s.body()
	if err != nil || !strings.Contains(body, head) || !strings.Contains(body, "Authorized profiles") ||
		strings.Contains(body, "PRIVATE_ARGUMENT") || strings.Contains(body, "/private/command") || strings.Contains(body, p.Workspace) {
		t.Fatal("bad scope projection", err)
	}
	parsed, err := parseStatus(body)
	if err != nil || parsed.Scope == nil || !parsed.Scope.GrantBudget {
		t.Fatal("scope parse", err)
	}
	c := Comment{ID: p.After + 1, Body: body, IssueURL: issueURL(p), Created: "x", Updated: "x"}
	c.User.ID = p.Publisher
	if !statusIdentity(c, p, s) || statusIdentity(c, p, legacy) {
		t.Fatal("scope binding not enforced")
	}
	parsed.Scope.ApprovedHeads = []string{strings.Repeat("a", 40)}
	c.Body, _ = parsed.body()
	if statusIdentity(c, p, s) {
		t.Fatal("changed scope accepted")
	}
	p.LiveStatus = false
	if err := validatePolicyShape(p, dir); err == nil {
		t.Fatal("scope disclosure without live status")
	}
}

func TestScopeScanBeforeStatusMutation(t *testing.T) {
	dir, p, j, _ := observedFixture(t)
	p.StateStorage, p.PublishScope = "persistent", true
	p.ApprovedHeads = nil
	p.ApprovedBranches = []string{scanMarker}
	api := &statusFixture{fakeRemote: &fakeRemote{p: p}}
	_, err := openLiveObserver(context.Background(), dir, p, j, api)
	if scanReason(err) != "SECRET_SCAN_FINDING" || api.posts != 0 || api.patches != 0 || j.Status.Intent {
		t.Fatal("scope finding allowed status mutation", err)
	}
}

func TestSupervisorActionAndGrantState(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[0]
	now := time.Now()
	if grantAuthorizationState(g, false, now) != "ELIGIBLE" ||
		grantAuthorizationState(g, false, g.Policy.Expires) != "EXPIRED" ||
		grantAuthorizationState(g, true, now) != "SUPERVISOR_STOPPED" {
		t.Fatal("wrong grant state")
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	if grantAuthorizationState(g, false, now) != "REVOKED" {
		t.Fatal("revocation not visible")
	}
	active := &daemonLifecycle{Phase: "ACTIVE"}
	recovery := &daemonLifecycle{Phase: "ACTIVE", ReadRecovery: &readRecoveryEvidence{ConsecutiveTimeouts: 1}}
	for _, tc := range []struct {
		state                *daemonLifecycle
		lock                 string
		stopped, blocked     bool
		eligible, enrollable int
		want                 string
	}{
		{nil, "idle", false, false, 1, 1, "START_SUPERVISOR"},
		{active, "idle", false, false, 1, 1, "REVIEW_AND_RECOVER_SUPERVISOR"},
		{active, "locked_or_unavailable", false, true, 1, 1, "CHECK_IN_FLIGHT_OR_UNRESOLVED"},
		{active, "idle", false, true, 1, 1, "REVIEW_UNRESOLVED_HISTORY"},
		{active, "locked_or_unavailable", true, false, 1, 1, "VERIFY_STOP_COMPLETION"},
		{recovery, "locked_or_unavailable", false, false, 1, 1, "WAIT_FOR_CONNECTIVITY_OR_INSPECT"},
		{active, "locked_or_unavailable", false, false, 1, 1, "CHECK_LIVE_STATUS_OR_SUBMIT_AUTHORIZED_TASK"},
		{active, "locked_or_unavailable", false, false, 0, 1, "ADD_OR_RENEW_GRANT"},
		{active, "locked_or_unavailable", false, false, 0, 0, "GRANT_CAPACITY_REACHED"},
	} {
		if got := supervisorNextAction(tc.state, tc.lock, tc.stopped, tc.blocked, tc.eligible, tc.enrollable); got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}

func TestPublishedScopeOnManagedGrant(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	p.Issue++
	p.LiveStatus, p.PublishScope, p.ExecutionBudget = true, true, "grant"
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	api := &statusFixture{fakeRemote: &fakeRemote{p: g.Policy}}
	o, err := openLiveObserver(context.Background(), g.Dir, g.Policy, g.Journal, api)
	if err != nil || api.posts != 1 {
		t.Fatal("scope status startup", err)
	}
	s, err := parseStatus(api.list[0].Body)
	if err != nil || s.Scope == nil || !s.Scope.GrantBudget || !strings.Contains(scanLog(t, g.Policy.SecretScanner), "approved_heads") {
		t.Fatal("scope was not published and scanned", err)
	}
	// A canonical but tampered advertised budget must not be overwritten.
	s.MaxTasks++
	api.list[0].Body, _ = s.body()
	patches := api.patches
	if err := o.beat(context.Background()); err == nil || api.patches != patches {
		t.Fatal("tampered authorized budget accepted", err)
	}
}
