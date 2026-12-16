package main

import (
	"reflect"
	"testing"
)

func TestSupervisorRecoveryAdvice(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	a, err := supervisorRecoveryAdvice(root, grants, "REVIEW_AND_RECOVER_SUPERVISOR", "idle")
	if err != nil || len(a) != 1 || !a[0].OwnerDecision ||
		!reflect.DeepEqual(a[0].Commands, [][]string{{"agent-dispatcher", "supervisor-recover", "--state", root, "--detach"}}) {
		t.Fatal("missing explicit recovery and startup advice", a, err)
	}
	a, err = supervisorRecoveryAdvice(root, grants, "REVIEW_AND_RECOVER_SUPERVISOR", "locked_or_unavailable")
	if err != nil || len(a) != 0 {
		t.Fatal("recovery advised while locked", a, err)
	}
	g := grants[0]
	for _, tc := range []struct {
		state, reason, command string
	}{
		{"RESERVED", "REVIEW_UNKNOWN_EFFECT", ""},
		{"UNCERTAIN", "REVIEW_UNKNOWN_EFFECT", ""},
		{"ADVANCING", "READBACK_PUBLICATION_INTENT", "supervisor-reconcile"},
		{"PUBLISHING", "READBACK_PUBLICATION_INTENT", "supervisor-reconcile"},
		{"READY", "APPROVE_READY_PUBLICATION", "supervisor-publish"},
	} {
		g.Journal.Records = map[string]Record{taskID: {TaskID: taskID, State: tc.state}}
		grants[0] = g
		sha, err := grantJournalDigest(g)
		if err != nil {
			t.Fatal(err)
		}
		a, err := supervisorRecoveryAdvice(root, grants, "REVIEW_UNRESOLVED_HISTORY", "idle")
		if err != nil || len(a) != 1 || a[0].Reason != tc.reason || a[0].GrantID != id ||
			a[0].JournalSHA != sha || !a[0].OwnerDecision {
			t.Fatal("wrong recovery advice", tc.state, a, err)
		}
		if tc.command == "" {
			if len(a[0].Commands) != 0 {
				t.Fatal("unknown execution was given a mutation command")
			}
		} else if !reflect.DeepEqual(a[0].Commands, [][]string{{"agent-dispatcher", tc.command, "--state", root, "--grant", id}}) {
			t.Fatal("wrong recovery command", tc.state, a)
		}
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	a, err = supervisorRecoveryAdvice(root, grants, "REVIEW_UNRESOLVED_HISTORY", "idle")
	if err != nil || len(a) != 1 || a[0].Reason != "REVIEW_RETIRED_READY_RESULT" || len(a[0].Commands) != 0 {
		t.Fatal("retired READY result offered publication", a, err)
	}
}
