package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

func summaryCLI(args []string, out io.Writer) error {
	root := os.Getenv("AGENT_DISPATCHER_STATE_ROOT")
	if root == "" {
		root = defaultSupervisorRoot
	}
	fs := flag.NewFlagSet("summary", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // parse failures belong on stderr, not JSON stdout
	state := fs.String("state", root, "absolute supervisor state directory")
	asJSON := fs.Bool("json", false, "full supervisor status JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fmt.Fprintln(out, "Usage: agent-dispatcher summary [--state ROOT] [--json]")
			fs.PrintDefaults()
			return nil
		}
		return err
	}
	if *state == "" || fs.NArg() != 0 {
		return errors.New("invalid summary arguments")
	}
	report, err := supervisorStatusSnapshot(*state)
	if err != nil {
		return fmt.Errorf("cannot read supervisor state; check --state and project setup: %w", err)
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	return writeSupervisorSummary(out, report)
}

// Translate existing advisory actions, rather than inventing readiness or
// independently deciding what the supervisor can execute.
func summaryNextAction(action string) string {
	switch action {
	case "VERIFY_STOP_COMPLETION":
		return "Check whether the requested stop has completed."
	case "CHECK_IN_FLIGHT_OR_UNRESOLVED":
		return "Check the current task or unresolved history; do not replay it."
	case "INSPECT_LOCK_AND_LIFECYCLE":
		return "Inspect the lock and lifecycle before starting or recovering."
	case "WAIT_FOR_CONNECTIVITY_OR_INSPECT":
		return "Wait for connectivity to recover, or inspect the read failure."
	case "CHECK_LIVE_STATUS_OR_SUBMIT_AUTHORIZED_TASK":
		return "Check the GitHub live status or submit an authorized task."
	case "REVIEW_UNRESOLVED_HISTORY":
		return "Review unresolved history before admitting new work."
	case "REVIEW_AND_RECOVER_SUPERVISOR":
		return "Review the stopped or stale lifecycle before explicit recovery."
	case "START_SUPERVISOR":
		return "Start the supervisor with supervisor-start --detach."
	case "GRANT_CAPACITY_REACHED":
		return "Review retained grant capacity; do not delete history."
	case "ADD_OR_RENEW_GRANT":
		return "Authorize or renew a grant when more work is needed."
	default:
		return "Review the full JSON status before taking action."
	}
}

func summaryRecoveryReason(reason string) string {
	switch reason {
	case "START_SUPERVISOR", "REVIEW_AND_RECOVER_SUPERVISOR":
		return summaryNextAction(reason)
	case "READBACK_STATUS_INTENT", "READBACK_PUBLICATION_INTENT":
		return "Read back the existing remote intent; do not repeat it."
	case "APPROVE_READY_PUBLICATION":
		return "Review and explicitly approve the saved result."
	case "REVIEW_RETIRED_READY_RESULT":
		return "Review the saved result from the retired grant."
	case "REVIEW_UNKNOWN_EFFECT":
		return "Review unknown execution effects; do not retry."
	case "REVIEW_HISTORY_INTEGRITY":
		return "Review history integrity."
	default:
		return "Review the full JSON recovery advice."
	}
}

// report is built exclusively by supervisorStatusSnapshot, not decoded from
// remote or user-supplied JSON. Keep all raw metadata in the existing format.
func writeSupervisorSummary(out io.Writer, report map[string]any) error {
	var b strings.Builder
	phase := "Not recorded"
	lifecycle := report["lifecycle"].(*daemonLifecycle)
	if lifecycle != nil {
		phase = lifecycle.Phase
	}
	lock := "Idle"
	if report["lock"] != "idle" {
		lock = "Held or unavailable"
	}
	fmt.Fprintf(&b, "Dispatcher %s\nProject: %s\nLifecycle: %s (local snapshot)\nLock: %s\n", version, report["repo"], phase, lock)
	fmt.Fprintf(&b, "Open grant gates: %d\nRetained grant slots: %d/%d remaining\n", report["eligible_grants"], report["grant_slots_remaining"], report["grant_capacity"])
	if report["stopped"] == true {
		fmt.Fprintln(&b, "Stop requested: yes")
	}
	if report["admission_blocked_by_history"] == true {
		fmt.Fprintln(&b, "Admission blocked: unresolved history")
	}
	if lifecycle != nil && lifecycle.ReadRecovery != nil {
		fmt.Fprintf(&b, "Connectivity retry: %s (%d consecutive timeouts)\n", lifecycle.ReadRecovery.RetryAfter.UTC().Format(time.RFC3339), lifecycle.ReadRecovery.ConsecutiveTimeouts)
	}

	// Show relevant grants in inventory order; summarize retired history
	// rather than printing every digest and old task by default.
	counts := map[string]int{}
	for _, g := range report["grants"].([]map[string]any) {
		state := g["authorization_state"].(string)
		counts[state]++
		switch state {
		case "ELIGIBLE", "IN_FLIGHT_OR_UNRESOLVED", "STOP_STATE_UNAVAILABLE":
			fmt.Fprintf(&b, "\nGrant %s (issue #%d)\n", g["grant_id"], g["issue"])
			fmt.Fprintf(&b, "  Authorization: %s\n  Tasks: %d/%d reserved; %d remaining\n", strings.ReplaceAll(strings.ToLower(state), "_", " "), g["reserved"], g["max_tasks"], g["remaining_tasks"])
			fmt.Fprintf(&b, "  Expires: %s\n  Profiles: %s\n", g["expires_at"].(time.Time).UTC().Format(time.RFC3339), strings.Join(g["profile_names"].([]string), ", "))
		}
	}
	states := make([]string, 0, len(counts))
	for state := range counts {
		states = append(states, state)
	}
	sort.Strings(states)
	if len(states) > 0 {
		fmt.Fprintln(&b, "\nGrant history:")
		for _, state := range states {
			fmt.Fprintf(&b, "  %s: %d\n", strings.ReplaceAll(strings.ToLower(state), "_", " "), counts[state])
		}
	}
	fmt.Fprintf(&b, "\nNext: %s\n", summaryNextAction(report["next_action"].(string)))
	for _, advice := range report["recovery_advice"].([]recoveryAdvice) {
		if advice.GrantID != "" {
			fmt.Fprintf(&b, "  Grant %s: ", advice.GrantID)
		} else {
			fmt.Fprint(&b, "  ")
		}
		fmt.Fprint(&b, summaryRecoveryReason(advice.Reason))
		if advice.OwnerDecision {
			fmt.Fprint(&b, " Owner decision required.")
		}
		fmt.Fprintln(&b)
	}
	fmt.Fprintln(&b, "\nLocal snapshot only; check GitHub live status for liveness. Use --json for exact metadata and recovery arguments.")
	_, err := io.WriteString(out, b.String())
	return err
}
