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
	details := fs.Bool("details", false, "add start commit, ignored count and read-only preservation steps for a permission denial (JSON unchanged)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fmt.Fprintln(out, "Usage: agent-dispatcher summary [--state ROOT] [--details] [--json] [--plain]")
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
	return writeSupervisorSummary(out, report, !*plain && summaryTerminal(out), *details)
}

// Translate existing advisory actions, rather than inventing readiness or
// independently deciding what the supervisor can execute.
func summaryNextAction(action string) string {
	switch action {
	case "VERIFY_STOP_COMPLETION":
		return "Check whether the requested stop has completed."
	case "CHECK_IN_FLIGHT_OR_UNRESOLVED":
		return "Check the current task and its history. Do not replay it."
	case "INSPECT_LOCK_AND_LIFECYCLE":
		return "Inspect the lock and lifecycle before starting or recovering."
	case "WAIT_FOR_CONNECTIVITY_OR_INSPECT":
		return "Wait for connectivity to recover, or inspect the read failure."
	case "CHECK_LIVE_STATUS_OR_SUBMIT_AUTHORIZED_TASK":
		return "Check live status on GitHub before submitting an authorized task."
	case "REVIEW_UNRESOLVED_HISTORY":
		return "Check the previous task before accepting new work."
	case "REVIEW_AND_RECOVER_SUPERVISOR":
		return "Review the last supervisor state before recovery."
	case "START_SUPERVISOR":
		return "Start the supervisor to accept authorized tasks."
	case "GRANT_CAPACITY_REACHED":
		return "No grant can be added now. Review the grant counts below. Keep the history intact."
	case "REVIEW_STATE_INTEGRITY":
		return "Review the state problems below. Nothing runs until they are resolved; do not delete history."
	case "CHECK_INVENTORY_LOCK":
		return "Check which local dispatcher command keeps the inventory lock. grant-revoke needs it; supervisor-stop does not."
	case "ADD_OR_RENEW_GRANT":
		return "Authorize or renew a grant only when more work is needed."
	default:
		return "Review the full JSON status before taking action."
	}
}

func summaryRecoveryReason(reason string) string {
	switch reason {
	case "READBACK_STATUS_INTENT", "READBACK_PUBLICATION_INTENT":
		return "Check the remote result. Do not repeat the action."
	case "APPROVE_READY_PUBLICATION":
		return "Review and explicitly approve the saved result."
	case "REVIEW_RETIRED_READY_RESULT":
		return "Review the saved result from the retired grant."
	case "REVIEW_UNKNOWN_EFFECT":
		return "The outcome is unknown. Check for side effects and do not retry."
	case "REVIEW_PERMISSION_DENIAL":
		return "A tool request was denied. The cause and any earlier effects are unknown. Do not retry."
	case "REVIEW_HISTORY_INTEGRITY":
		return "Review history integrity."
	default:
		return "Review the full JSON recovery advice."
	}
}

// Halt causes are validated fixed codes; never render free text here.
func summaryHaltStage(c *haltCause) string {
	label := map[string]string{
		"STARTUP": "startup", "LIFECYCLE_WRITE": "local lifecycle write", "INVENTORY": "local grant inventory",
		"IDENTITY": "supervisor identity check", "HISTORY": "task history check", "GRANT_ACTIVATION": "grant activation",
		"POLL": "queue poll", "TASK_FETCH": "task re-read before reservation", "WORKSPACE": "local workspace check",
		"TASK": "task (unresolved record)", "STATUS_READ": "live status read before update",
		"STATUS_WRITE": "live status update", "STATUS_IDENTITY": "live status identity check",
		"STATUS_SCAN": "live status disclosure scan",
	}[c.Stage]
	if label == "" {
		label = "unclassified stage"
	}
	if c.StatusPhase != "" {
		label += " (" + c.StatusPhase + ")"
	}
	return label
}

func summaryFailureCode(method, reason string, exit int) string {
	code := reason
	if method != "" {
		code = method + " " + reason
	}
	if exit > 0 {
		code += fmt.Sprintf(" (exit %d)", exit)
	}
	return code
}

func summaryHaltReview(review string) string {
	switch review {
	case "CHECK_GITHUB_READ":
		return "GitHub read failed. A CLI exit alone does not prove a temporary outage; check connectivity and App access before recovery."
	case "CHECK_LIVE_STATUS":
		return "The live status update is unconfirmed. Check the status comment on GitHub before recovery; do not edit it."
	case "CHECK_SECRET_SCANNER":
		return "Check the secret scanner before recovery."
	case "CHECK_LOCAL_STATE":
		return "Check the local state directory, mount and grant inventory before recovery."
	case "REVIEW_TASK_HISTORY":
		return "Review the retained task history before recovery. Do not replay it."
	case "CHECK_SUPERVISOR_IDENTITY":
		return "The supervisor inventory identity changed. Review the state root before recovery."
	case "CHECK_GRANT_ACTIVATION":
		return "Check the grant runtime, scanner and App session before recovery."
	case "CHECK_STARTUP":
		return "Startup did not complete. Check the App session before recovery."
	case "CAUSE_NOT_RECORDED":
		return "The halt cause was not recorded. Review the full JSON before recovery."
	default:
		return "The halt cause could not be classified. Review the full JSON before recovery."
	}
}

// Linux Dev Container: use a real terminal probe, not a character-device
// approximation (e.g. /dev/null). No terminal package or external process.
func summaryTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "" && os.Getenv("TERM") != "dumb" && dispatcherTTY(f)
}

func dispatcherTTY(f *os.File) bool {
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
		return "Authorization available", "32"
	case "ADD_OR_RENEW_GRANT":
		return "No active authorization", "36"
	case "START_SUPERVISOR":
		return "Start required", "33"
	case "WAIT_FOR_CONNECTIVITY_OR_INSPECT":
		return "Waiting for connectivity", "33"
	case "VERIFY_STOP_COMPLETION":
		return "Stop requested", "33"
	case "CHECK_IN_FLIGHT_OR_UNRESOLVED":
		return "Work in flight or unresolved", "33"
	case "REVIEW_UNRESOLVED_HISTORY":
		return "Unresolved task history", "31"
	case "REVIEW_AND_RECOVER_SUPERVISOR":
		return "Recovery needs review", "33"
	case "GRANT_CAPACITY_REACHED":
		return "Grant capacity reached", "33"
	case "REVIEW_STATE_INTEGRITY":
		return "Retained state needs review", "31"
	case "CHECK_INVENTORY_LOCK":
		return "Inventory lock unavailable", "33"
	case "INSPECT_LOCK_AND_LIFECYCLE":
		return "Supervisor state unclear", "33"
	default:
		return "Check status", "33"
	}
}

// Quote one argument for a POSIX shell. Callers reject control characters first.
func shellQuote(arg string) string {
	if arg == "" || strings.ContainsFunc(arg, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:", r))
	}) {
		return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
	}
	return arg
}

// Commands are the existing advisory argv, never evaluated here. Quote
// unusual paths for a POSIX shell and avoid emitting terminal control bytes.
func summaryCommand(argv []string, styled bool) string {
	args := make([]string, 0, len(argv))
	for _, arg := range argv {
		if strings.ContainsFunc(arg, unicode.IsControl) {
			return ""
		}
		args = append(args, shellQuote(arg))
	}
	line := strings.Join(args, " ")
	if !styled || len("  $ ")+len(line) <= 80 || len(args) < 4 || args[2] != "--state" {
		return line
	}
	// Keep long recovery commands pasteable on an 80-column terminal.
	// Split only between complete arguments, never inside a quoted path.
	const indent = "      "
	const continuation = " \\\n" + indent
	tail := strings.Join(args[2:], " ")
	if len(indent)+len(tail) > 80 && len(args) > 4 {
		tail = strings.Join(args[2:4], " ") + continuation + strings.Join(args[4:], " ")
	}
	return strings.Join(args[:2], " ") + continuation + tail
}

// A full meter means the entire budget remains. Scale larger budgets to
// ten cells, keeping a partial budget distinct from both empty and full.
func summaryMeter(left, total int, styled bool) string {
	width := min(10, total)
	if width <= 0 {
		return ""
	}
	filled := 0
	if left >= total {
		filled = width
	} else if left > 0 {
		filled = min(width-1, max(1, (left*width+total/2)/total))
	}
	if styled {
		return summaryAccent(true, "36", strings.Repeat("█", filled)+strings.Repeat("░", width-filled))
	}
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", width-filled) + "]"
}

// report is built exclusively by supervisorStatusSnapshot, not decoded from
// remote or user-supplied JSON. Keep all raw metadata in the existing format.
func writeSupervisorSummary(out io.Writer, report map[string]any, styled, details bool) error {
	var b strings.Builder
	accent := func(code, text string) string { return summaryAccent(styled, code, text) }
	action := report["next_action"].(string)
	headline, tone := summaryHeadline(action)
	mark, next := "", "Next  "
	if styled {
		mark, next = "●  ", accent(tone, "›  ")
	}
	fmt.Fprintf(&b, "%s  %s  %s\n\n", accent("1", "Dispatcher"), report["repo"], accent("2", version))
	fmt.Fprintf(&b, "  %s\n", accent("1;"+tone, mark+headline))
	fmt.Fprintf(&b, "  %s%s\n", next, summaryNextAction(action))

	phase := "not recorded"
	lifecycle := report["lifecycle"].(*daemonLifecycle)
	if lifecycle != nil {
		phase = lifecycle.Phase
	}
	lock := "idle"
	if report["lock"] != "idle" {
		lock = "held or unavailable"
	}
	if issues, ok := report["state_issues"].([]inventoryIssue); ok {
		// Many grants can share one cause; the JSON lists them all.
		const shown = 5
		for _, issue := range issues[:min(shown, len(issues))] {
			fmt.Fprintf(&b, "  %s %s\n", accent("31", "Problem:"), issue.Error())
		}
		if more := len(issues) - shown; more > 0 {
			fmt.Fprintf(&b, "  %s more; see --json\n", plural(more, "problem"))
		}
	}
	if report["stopped"] == true && action != "VERIFY_STOP_COMPLETION" {
		fmt.Fprintln(&b, accent("33", "  Stop requested"))
	}
	if report["admission_blocked_by_history"] == true {
		fmt.Fprintln(&b, accent("31", "  Admission blocked until the task history is resolved."))
	}
	if lifecycle != nil && lifecycle.ReadRecovery != nil {
		fmt.Fprintf(&b, "  Connectivity retry: %s (%d consecutive timeouts)\n", lifecycle.ReadRecovery.RetryAfter.UTC().Format(time.RFC3339), lifecycle.ReadRecovery.ConsecutiveTimeouts)
	}
	if lifecycle != nil && lifecycle.Phase == "HALTED" {
		cause := "not recorded (older lifecycle)"
		if c := lifecycle.HaltCause; c != nil {
			cause = summaryHaltStage(c) + " — " + summaryFailureCode(c.Method, c.Reason, c.ExitCode)
		}
		fmt.Fprintf(&b, "  %s %s\n", accent("33", "Halted at:"), cause)
		if review, ok := report["halt_review"].(string); ok {
			fmt.Fprintf(&b, "  %s\n", summaryHaltReview(review))
		}
	}
	// The latest transport failure is shown separately: it may have been
	// retried successfully and is not by itself the halt cause.
	if lifecycle != nil && lifecycle.Transport != nil && lifecycle.Transport.LastFailure != nil {
		f := lifecycle.Transport.LastFailure
		at := "time not recorded"
		if lifecycle.Transport.LastFailureAt != nil {
			at = lifecycle.Transport.LastFailureAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&b, "  Last remote failure: %s at %s\n", summaryFailureCode(f.Method, f.Reason, f.ExitCode), at)
	}

	// Keep the selected root and any required decision beside the action,
	// even with many grants. Never suggest a command absent from the snapshot.
	for _, advice := range report["recovery_advice"].([]recoveryAdvice) {
		if advice.OwnerDecision {
			fmt.Fprintln(&b, accent("1;33", "  Owner decision required"))
		}
		if advice.GrantID != "" {
			fmt.Fprintf(&b, "  Grant %s\n", advice.GrantID)
		}
		if advice.Reason != action {
			fmt.Fprintf(&b, "  %s\n", summaryRecoveryReason(advice.Reason))
		}
		if advice.PermissionDenial != nil {
			writePermissionDiagnosis(&b, advice.PermissionDenial, accent, details)
			if len(advice.Commands) > 0 {
				fmt.Fprintln(&b, "  One reviewed step retires the task and recovers the supervisor. It asks [y/N]; Enter cancels:")
			}
		}
		for _, argv := range advice.Commands {
			if cmd := summaryCommand(argv, styled); cmd != "" {
				fmt.Fprintf(&b, "  %s %s\n", accent("36", "$"), cmd)
			} else {
				fmt.Fprintln(&b, "  See --json for the exact command arguments.")
			}
		}
	}

	if s, ok := report["automatic_grants"].(*autoStatus); ok {
		fmt.Fprintf(&b, "\n  %s  #%d  %s until %s\n", accent("1", "Automatic grants"), s.Issue, s.State, s.Expires.UTC().Format("2006-01-02 15:04:05 UTC"))
		fmt.Fprintf(&b, "    %s\n", autoStateText[s.State])
		budget := func(label string, v autoBudget) {
			if v.Total > 0 {
				fmt.Fprintf(&b, "    %-10s  %d used, %d held by grants, %d unissued of %d\n", label, v.Used, v.Held, v.Unissued, v.Total)
			}
		}
		budget("Tasks", s.Tasks)
		budget("Work items", s.WorkItems)
		if s.Last != nil {
			fmt.Fprintf(&b, "    Last issued %s (%s)\n", s.Last.ID, autoReasonText[s.Last.Reason])
		}
	}

	counts := map[string]int{}
	for _, g := range report["grants"].([]map[string]any) {
		state := g["authorization_state"].(string)
		label := strings.ReplaceAll(strings.ToLower(state), "_", " ")
		switch state {
		case "ELIGIBLE", "IN_FLIGHT_OR_UNRESOLVED", "STOP_STATE_UNAVAILABLE":
			left, total := g["remaining_tasks"].(int), g["max_tasks"].(int)
			budget := fmt.Sprintf("%d/%d", left, total)
			fmt.Fprintf(&b, "\n  %s   %s  Tasks left  %s\n", accent("1", fmt.Sprintf("Issue #%d", g["issue"])), summaryMeter(left, total, styled), accent("1", budget))
			if names := g["profile_names"].([]string); len(names) > 0 {
				fmt.Fprintf(&b, "    Profiles  %s\n", strings.Join(names, ", "))
			}
			fmt.Fprintf(&b, "    Expires   %s\n", g["expires_at"].(time.Time).UTC().Format("2006-01-02 15:04:05 UTC"))
			fmt.Fprintf(&b, "    Grant     %s  (%s)\n", g["grant_id"], label)
		default:
			counts[label]++
		}
	}
	if len(counts) > 0 {
		var other []string
		for label, n := range counts {
			other = append(other, fmt.Sprintf("%s: %d", label, n))
		}
		sort.Strings(other)
		fmt.Fprintf(&b, "\n  Other grants  %s\n", strings.Join(other, "  |  "))
	}
	// Always shown, so no blank lines around it: the view must stay concise.
	fmt.Fprintf(&b, "  Grant slots   %d of %d active  |  %d retained as history (limit %d)\n",
		report["active_grants"], report["grant_capacity"], report["retained_grants"], report["retained_grant_capacity"])
	// Free slots alone would suggest more than a nearly full history can take.
	if room, slots := report["enrollable_grants"].(int), report["grant_slots_remaining"].(int); room < slots {
		fmt.Fprintf(&b, "  New grants    %d can still be added; the history limit is lower than the %d free slots\n", room, slots)
	}
	fmt.Fprintf(&b, "%s  %s  |  lock %s  |  see --json\n", accent("2", "Local snapshot only"), phase, lock)
	_, err := io.WriteString(out, b.String())
	return err
}
