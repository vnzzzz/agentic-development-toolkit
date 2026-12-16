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
	"syscall"
	"time"
	"unicode"
	"unsafe"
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
	plain := fs.Bool("plain", false, "disable terminal styling")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fmt.Fprintln(out, "Usage: agent-dispatcher summary [--state ROOT] [--json] [--plain]")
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
	return writeSupervisorSummary(out, report, !*plain && summaryTerminal(out))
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
		return "Start the supervisor using the command below."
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

// Linux Dev Container: use a real terminal probe, not a character-device
// approximation (e.g. /dev/null). No terminal package or external process.
func summaryTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	var term syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&term)))
	return errno == 0
}

func summaryAccent(styled bool, code, text string) string {
	if !styled {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func summaryHeadline(action string) (string, string) {
	switch action {
	case "CHECK_LIVE_STATUS_OR_SUBMIT_AUTHORIZED_TASK":
		return ">> Authorized work available", "36"
	case "ADD_OR_RENEW_GRANT":
		return "-- Authorization needed", "33"
	case "START_SUPERVISOR":
		return "-- Supervisor not started", "33"
	case "WAIT_FOR_CONNECTIVITY_OR_INSPECT":
		return "-- Waiting for connectivity", "33"
	case "VERIFY_STOP_COMPLETION":
		return "-- Stop requested", "33"
	case "CHECK_IN_FLIGHT_OR_UNRESOLVED":
		return "-- Work in flight or unresolved", "33"
	case "REVIEW_UNRESOLVED_HISTORY", "REVIEW_AND_RECOVER_SUPERVISOR", "GRANT_CAPACITY_REACHED", "INSPECT_LOCK_AND_LIFECYCLE":
		return "!! Review required", "31"
	default:
		return "-- Check status", "33"
	}
}

// Commands are the existing advisory argv, never evaluated here. Quote
// unusual paths for a POSIX shell and avoid emitting terminal control bytes.
func summaryCommand(argv []string) string {
	args := make([]string, 0, len(argv))
	for _, arg := range argv {
		if strings.ContainsFunc(arg, unicode.IsControl) {
			return ""
		}
		if arg == "" || strings.ContainsFunc(arg, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:", r))
		}) {
			arg = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
		}
		args = append(args, arg)
	}
	return strings.Join(args, " ")
}

// report is built exclusively by supervisorStatusSnapshot, not decoded from
// remote or user-supplied JSON. Keep all raw metadata in the existing format.
func writeSupervisorSummary(out io.Writer, report map[string]any, styled bool) error {
	var b strings.Builder
	accent := func(code, text string) string { return summaryAccent(styled, code, text) }
	action := report["next_action"].(string)
	headline, tone := summaryHeadline(action)
	phase := "Not recorded"
	lifecycle := report["lifecycle"].(*daemonLifecycle)
	if lifecycle != nil {
		phase = lifecycle.Phase
	}
	lock := "Idle"
	if report["lock"] != "idle" {
		lock = "Held or unavailable"
	}
	fmt.Fprintf(&b, "%s  %s\n", accent("1;36", "==> Dispatcher"), version)
	fmt.Fprintln(&b, accent("1;"+tone, headline))
	fmt.Fprintf(&b, "  %-16s %s\n  %-16s %s (local snapshot)\n  %-16s %s\n", "Project", report["repo"], "Lifecycle", phase, "Lock", lock)
	fmt.Fprintf(&b, "  %s %d\n  %-16s %d/%d remaining\n", "Open grant gates:", report["eligible_grants"], "Retained slots", report["grant_slots_remaining"], report["grant_capacity"])
	if report["stopped"] == true {
		fmt.Fprintln(&b, accent("33", "  Stop requested: yes"))
	}
	if report["admission_blocked_by_history"] == true {
		fmt.Fprintln(&b, accent("31", "  Admission blocked: unresolved history"))
	}
	if lifecycle != nil && lifecycle.ReadRecovery != nil {
		fmt.Fprintf(&b, "  Connectivity retry: %s (%d consecutive timeouts)\n", lifecycle.ReadRecovery.RetryAfter.UTC().Format(time.RFC3339), lifecycle.ReadRecovery.ConsecutiveTimeouts)
	}

	// Show relevant grants in inventory order; summarize retired history
	// rather than printing every digest and old task by default.
	counts := map[string]int{}
	shown := false
	for _, g := range report["grants"].([]map[string]any) {
		state := g["authorization_state"].(string)
		counts[state]++
		switch state {
		case "ELIGIBLE", "IN_FLIGHT_OR_UNRESOLVED", "STOP_STATE_UNAVAILABLE":
			if !shown {
				fmt.Fprintf(&b, "\n%s\n", accent("1;36", "==> Grants"))
				shown = true
			}
			fmt.Fprintf(&b, "  %s  (issue #%d)\n", g["grant_id"], g["issue"])
			fmt.Fprintf(&b, "    %-14s %s\n", "Authorization", strings.ReplaceAll(strings.ToLower(state), "_", " "))
			reserved, total := g["reserved"].(int), g["max_tasks"].(int)
			used := 0
			if total > 0 {
				used = min(10, max(0, reserved*10/total))
			}
			meter := strings.Repeat("#", used) + strings.Repeat("-", 10-used)
			fmt.Fprintf(&b, "    %-14s [%s] %d/%d reserved; %d remaining\n", "Tasks", meter, reserved, total, g["remaining_tasks"])
			fmt.Fprintf(&b, "    %-14s %s\n    %-14s %s\n", "Expires (UTC)", g["expires_at"].(time.Time).UTC().Format(time.RFC3339), "Profiles", strings.Join(g["profile_names"].([]string), ", "))
		}
	}
	states := make([]string, 0, len(counts))
	for state := range counts {
		states = append(states, state)
	}
	sort.Strings(states)
	if len(states) > 0 {
		history := make([]string, 0, len(states))
		for _, state := range states {
			history = append(history, fmt.Sprintf("%s: %d", strings.ReplaceAll(strings.ToLower(state), "_", " "), counts[state]))
		}
		fmt.Fprintf(&b, "\n  Grant history: %s\n", strings.Join(history, " | "))
	}
	fmt.Fprintf(&b, "\n%s\n  %s\n", accent("1;36", "==> Next"), summaryNextAction(action))
	for _, advice := range report["recovery_advice"].([]recoveryAdvice) {
		if advice.GrantID != "" {
			fmt.Fprintf(&b, "  Grant %s: ", advice.GrantID)
		} else if advice.Reason != action || advice.OwnerDecision {
			fmt.Fprint(&b, "  ")
		}
		if advice.GrantID != "" || advice.Reason != action || advice.OwnerDecision {
			fmt.Fprint(&b, summaryRecoveryReason(advice.Reason))
			if advice.OwnerDecision {
				fmt.Fprint(&b, " Owner decision required.")
			}
			fmt.Fprintln(&b)
		}
		for _, argv := range advice.Commands {
			if cmd := summaryCommand(argv); cmd != "" {
				fmt.Fprintf(&b, "    $ %s\n", cmd)
			} else {
				fmt.Fprintln(&b, "    See --json for the exact command arguments.")
			}
		}
	}
	fmt.Fprintln(&b, "\nLocal snapshot only; check GitHub live status for liveness. Use --json for exact metadata.")
	_, err := io.WriteString(out, b.String())
	return err
}
