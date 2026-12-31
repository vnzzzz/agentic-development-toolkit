package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// These are observations of local authorization and lifecycle snapshots,
// not proof of process liveness or a new admission/approval mechanism.
func grantAuthorizationState(g retainedGrant, rootStopped bool, now time.Time) string {
	switch {
	case g.Abandoned:
		return "ABANDONED_UNKNOWN"
	case unresolvedGrant(g):
		return "IN_FLIGHT_OR_UNRESOLVED"
	case rootStopped:
		return "SUPERVISOR_STOPPED"
	}
	if content, stopped := stopContent(g.Dir); stopped && content == sealedStop {
		return "EXPIRED"
	}
	if _, err := os.Lstat(filepath.Join(g.Dir, "STOP")); err == nil {
		return "REVOKED"
	} else if !errors.Is(err, os.ErrNotExist) {
		return "STOP_STATE_UNAVAILABLE"
	}
	if !now.Before(g.Policy.Expires) {
		return "EXPIRED"
	}
	if taskLimitReached(g.Policy, g.Journal) {
		return "TASK_LIMIT"
	}
	return "ELIGIBLE"
}

func supervisorNextAction(lifecycle *daemonLifecycle, lock string, stopped, blocked bool, eligible, enrollable int) string {
	if lock != "idle" {
		switch {
		case stopped:
			return "VERIFY_STOP_COMPLETION"
		case blocked:
			return "CHECK_IN_FLIGHT_OR_UNRESOLVED"
		case lifecycle == nil || lifecycle.Phase != "ACTIVE":
			return "INSPECT_LOCK_AND_LIFECYCLE"
		case lifecycle.ReadRecovery != nil:
			return "WAIT_FOR_CONNECTIVITY_OR_INSPECT"
		case eligible > 0:
			return "CHECK_LIVE_STATUS_OR_SUBMIT_AUTHORIZED_TASK"
		}
	} else {
		if blocked {
			return "REVIEW_UNRESOLVED_HISTORY"
		}
		if stopped || (lifecycle != nil && lifecycle.Phase != "EXITED") {
			return "REVIEW_AND_RECOVER_SUPERVISOR"
		}
		if eligible > 0 {
			return "START_SUPERVISOR"
		}
	}
	if enrollable == 0 {
		return "GRANT_CAPACITY_REACHED"
	}
	return "ADD_OR_RENEW_GRANT"
}

// Damaged state comes before any other action. A lock that is merely held
// hides nothing permanently, so it alone only asks to look at its holder.
func issueNextAction(issues []inventoryIssue) string {
	for _, issue := range issues {
		if issue.Reason != issueLocked {
			return "REVIEW_STATE_INTEGRITY"
		}
	}
	return "CHECK_INVENTORY_LOCK"
}

// What to check before recovering a HALTED supervisor. Advisory only: it
// changes neither next_action nor the authority of recovery commands. A CLI
// exit on GET is not treated as proof of a transient outage.
func supervisorHaltReview(lifecycle *daemonLifecycle) any {
	if lifecycle == nil || lifecycle.Phase != "HALTED" {
		return nil
	}
	c := lifecycle.HaltCause
	if c == nil {
		return "CAUSE_NOT_RECORDED"
	}
	switch c.Stage {
	case "POLL", "TASK_FETCH", "STATUS_READ":
		return "CHECK_GITHUB_READ"
	case "GRANT_ACTIVATION":
		if c.Method == "GET" {
			return "CHECK_GITHUB_READ"
		}
		return "CHECK_GRANT_ACTIVATION"
	case "STATUS_WRITE", "STATUS_IDENTITY":
		return "CHECK_LIVE_STATUS"
	case "STATUS_SCAN":
		return "CHECK_SECRET_SCANNER"
	case "INVENTORY", "LIFECYCLE_WRITE", "WORKSPACE":
		return "CHECK_LOCAL_STATE"
	case "HISTORY", "TASK":
		return "REVIEW_TASK_HISTORY"
	case "IDENTITY":
		return "CHECK_SUPERVISOR_IDENTITY"
	case "STARTUP":
		return "CHECK_STARTUP"
	}
	return "CAUSE_UNCLASSIFIED"
}

// Advisory local status, not authority to run an action. Commands are argv
// arrays, so callers need not parse policy/journal JSON or shell fragments.
type recoveryAdvice struct {
	Reason        string     `json:"reason"`
	GrantID       string     `json:"grant_id,omitempty"`
	JournalSHA    string     `json:"journal_sha256,omitempty"`
	Commands      [][]string `json:"commands,omitempty"`
	OwnerDecision bool       `json:"owner_decision_required"`
	// Local diagnosis of a denied task. It adds no command and no authority.
	PermissionDenial *permissionDiagnosis `json:"permission_denial,omitempty"`
}

func supervisorRecoveryAdvice(root string, grants []retainedGrant, action, lockStatus string) ([]recoveryAdvice, error) {
	advice := []recoveryAdvice{}
	if lockStatus != "idle" {
		// A locked or unavailable root may still have a live task.
		return advice, nil
	}
	command := func(name string, args ...string) []string {
		return append([]string{"agent-dispatcher", name, "--state", root}, args...)
	}
	switch action {
	case "REVIEW_STATE_INTEGRITY":
		advice = append(advice, recoveryAdvice{Reason: action, OwnerDecision: true})
	case "START_SUPERVISOR":
		advice = append(advice, recoveryAdvice{Reason: action, Commands: [][]string{command("supervisor-start", "--detach")}})
	case "REVIEW_AND_RECOVER_SUPERVISOR":
		advice = append(advice, recoveryAdvice{Reason: action, OwnerDecision: true, Commands: [][]string{command("supervisor-recover", "--detach")}})
	case "REVIEW_UNRESOLVED_HISTORY":
		for _, g := range grants {
			if g.Abandoned || !unresolvedGrant(g) {
				continue
			}
			sha, err := grantJournalDigest(g)
			if err != nil {
				return nil, err
			}
			a := recoveryAdvice{GrantID: g.Policy.GrantID, JournalSHA: sha, OwnerDecision: true}
			args := []string{"--grant", g.Policy.GrantID}
			switch {
			case g.Journal.Status != nil && g.Journal.Status.Intent && g.Journal.Status.CommentID == 0:
				a.Reason = "READBACK_STATUS_INTENT"
				a.Commands = [][]string{command("supervisor-reconcile", args...)}
			default:
				a.Reason = "REVIEW_UNKNOWN_EFFECT"
				for _, r := range g.Journal.Records {
					switch r.State {
					case "UNCERTAIN":
						// The diagnosis resolves nothing. The only command is the reviewed
						// `recover`, offered when the very decision it makes allows it;
						// it asks the Owner before it changes anything.
						if r.Outcome == "PERMISSION_DENIED" {
							a.Reason = "REVIEW_PERMISSION_DENIAL"
							a.PermissionDenial = diagnosePermissionDenial(context.Background(), g, r)
							if _, err := guidedRecoveryCheck(context.Background(), root, grants, a.PermissionDenial); err == nil {
								a.Commands = [][]string{command("recover")}
							}
						}
					case "ADVANCING", "PUBLISHING":
						a.Reason = "READBACK_PUBLICATION_INTENT"
						a.Commands = [][]string{command("supervisor-reconcile", args...)}
					case "READY":
						if allowed(g.Dir, g.Policy) {
							a.Reason = "APPROVE_READY_PUBLICATION"
							a.Commands = [][]string{command("supervisor-publish", args...)}
						} else {
							a.Reason = "REVIEW_RETIRED_READY_RESULT"
						}
					}
				}
			}
			// Do not present abandonment as an automatic fallback.
			// The exact digest is available for the existing explicit
			// revoke/abandon procedure after the Owner checks evidence.
			advice = append(advice, a)
		}
		if len(advice) == 0 {
			advice = append(advice, recoveryAdvice{Reason: "REVIEW_HISTORY_INTEGRITY", OwnerDecision: true})
		}
	}
	return advice, nil
}
