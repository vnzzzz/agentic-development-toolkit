package main

import (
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

func supervisorNextAction(lifecycle *daemonLifecycle, lock string, stopped, blocked bool, eligible, slots int) string {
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
	if slots == 0 {
		return "GRANT_CAPACITY_REACHED"
	}
	return "ADD_OR_RENEW_GRANT"
}
