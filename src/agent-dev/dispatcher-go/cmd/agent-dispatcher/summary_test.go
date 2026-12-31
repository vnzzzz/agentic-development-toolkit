package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSummaryCLIFormatsAndHistory(t *testing.T) {
	root, p, first, _ := grantFixture(t)
	t.Setenv("AGENT_DISPATCHER_STATE_ROOT", root)
	p.Issue++
	second, err := enrollGrant(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := revokeGrant(root, first); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, g := range grants {
		sha, err := grantJournalDigest(g)
		if err != nil {
			t.Fatal(err)
		}
		before[g.Policy.GrantID] = sha
	}
	var out bytes.Buffer
	if err := summaryCLI(nil, &out); err != nil {
		t.Fatal(err)
	}
	human := out.String()
	for _, want := range []string{p.Repo, "Start required", second, "revoked: 1", "Start the supervisor", "Local snapshot only", "[##]  Tasks left  2/2", "supervisor-start --state " + summaryCommand([]string{root}, false) + " --detach"} {
		if !strings.Contains(human, want) {
			t.Fatalf("missing %q in %s", want, human)
		}
	}
	if strings.Index(human, "supervisor-start") > strings.Index(human, second) {
		t.Fatal("startup action buried below grant details", human)
	}
	if strings.Contains(human, first) || strings.Contains(human, "journal_sha256") || strings.Contains(human, "\x1b") {
		t.Fatal("retired details or terminal escapes in human summary", human)
	}
	out.Reset()
	if err := summaryCLI([]string{"--state", root, "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(out.Bytes(), &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &expected); err != nil || !reflect.DeepEqual(actual, expected) {
		t.Fatal("JSON summary differs from existing snapshot", err)
	}
	if err := revokeGrant(root, second); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := summaryCLI(nil, &out); err != nil || !strings.Contains(out.String(), "Authorize or renew a grant") || !strings.Contains(out.String(), "No active authorization") {
		t.Fatal("missing retired-grant guidance", out.String(), err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		sha, err := grantJournalDigest(g)
		if err != nil || sha != before[g.Policy.GrantID] {
			t.Fatal("summary or revocation changed the retained journal", err)
		}
	}
}

func TestSummaryCLIBlockedAndConnectivity(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	i, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: "ACTIVE", StartedAt: time.Now().UTC(), ReadRecovery: &readRecoveryEvidence{ConsecutiveTimeouts: 3, RetryAfter: time.Now().UTC().Add(time.Minute)}}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	lock, err := lockState(root)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = summaryCLI([]string{"--state", root}, &out)
	lock.Close()
	if err != nil || !strings.Contains(out.String(), "Connectivity retry:") || !strings.Contains(out.String(), "Wait for connectivity") || !strings.Contains(out.String(), "held or unavailable") {
		t.Fatal("missing connectivity guidance", out.String(), err)
	}
	g := grants[0]
	if err := transition(g.Dir, g.Journal, Record{TaskID: taskID, CommentID: 101, TaskSHA: digest([]byte("task")), State: "RESERVED"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := summaryCLI([]string{"--state", root}, &out); err != nil || !strings.Contains(out.String(), "Admission blocked") || !strings.Contains(out.String(), id) || !strings.Contains(out.String(), "Owner decision required") || !strings.Contains(out.String(), "do not retry") {
		t.Fatal("missing unresolved-history guidance", out.String(), err)
	}
	if strings.Contains(out.String(), "Start the supervisor") || strings.Contains(out.String(), "Authorize or renew a grant") {
		t.Fatal("unsafe normal guidance on blocked state", out.String())
	}
}

func summaryJSON(t *testing.T, root string) map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := summaryCLI([]string{"--state", root, "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

// A halt after a recovered GET failure shows the halt cause and the last
// remote failure separately; Owner recovery clears only the current cause.
func TestSummaryHaltCauseAndRecovery(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	i, _, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	// Recovery stamps the current time, so keep the synthetic run in the past.
	failedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	stamp := failedAt.Format(time.RFC3339)
	lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: "HALTED", StartedAt: failedAt.Add(-time.Hour), EndedAt: failedAt.Add(time.Minute),
		Transport: &transportSummary{Attempts: 4, Reads: 4, Retries: 1, Failures: 1,
			LastFailure: &transportFailure{Method: "GET", Reason: "CLI_EXIT", ExitCode: 1}, LastFailureAt: &failedAt},
		HaltCause: &haltCause{Stage: "INVENTORY", Reason: "FAILED"}}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := summaryCLI([]string{"--state", root}, &out); err != nil {
		t.Fatal(err)
	}
	human := out.String()
	t.Logf("Synthetic halted summary\n%s", human)
	for _, want := range []string{"Recovery needs review", "Halted at: local grant inventory — FAILED",
		"Check the local state directory", "Last remote failure: GET CLI_EXIT (exit 1) at " + stamp, "supervisor-recover"} {
		if !strings.Contains(human, want) {
			t.Fatalf("missing %q in %s", want, human)
		}
	}
	report := summaryJSON(t, root)
	l := report["lifecycle"].(map[string]any)
	if report["halt_review"] != "CHECK_LOCAL_STATE" || report["next_action"] != "REVIEW_AND_RECOVER_SUPERVISOR" ||
		l["halt_cause"].(map[string]any)["stage"] != "INVENTORY" ||
		l["transport"].(map[string]any)["last_failure_at"] != stamp {
		t.Fatal("JSON lacks halt cause, failure time or next action", report)
	}

	// A read failure halt does not claim that a CLI exit was transient.
	lifecycle.HaltCause = &haltCause{Stage: "STATUS_READ", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1, StatusPhase: "IDLE"}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := summaryCLI([]string{"--state", root}, &out); err != nil ||
		!strings.Contains(out.String(), "Halted at: live status read before update (IDLE) — GET CLI_EXIT (exit 1)") ||
		!strings.Contains(out.String(), "does not prove a temporary outage") {
		t.Fatal("missing read halt guidance", out.String(), err)
	}
	t.Logf("Synthetic read halt summary\n%s", out.String())

	// Older lifecycles say explicitly that no cause was recorded.
	lifecycle.HaltCause = nil
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := summaryCLI([]string{"--state", root}, &out); err != nil || !strings.Contains(out.String(), "Halted at: not recorded") ||
		summaryJSON(t, root)["halt_review"] != "CAUSE_NOT_RECORDED" {
		t.Fatal("missing unrecorded cause", out.String(), err)
	}

	lifecycle.HaltCause = &haltCause{Stage: "POLL", Reason: "CLI_EXIT", Method: "GET", ExitCode: 1}
	if err := saveLifecycle(root, lifecycle); err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(t.TempDir(), "container-lock")
	if err := recoverSupervisorMode(root, false, func() (*os.File, error) { return lockDispatcherAt(lockDir) }); err != nil {
		t.Fatal(err)
	}
	recovered, err := readLifecycle(root, i.Identity)
	if err != nil || recovered.Phase != "EXITED" || recovered.HaltCause != nil {
		t.Fatal("recovery kept the current halt cause", err)
	}
	audits, err := filepath.Glob(filepath.Join(root, "recovery-*.json"))
	if err != nil || len(audits) != 1 {
		t.Fatal("missing recovery audit", err)
	}
	data, err := os.ReadFile(audits[0])
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Previous daemonLifecycle `json:"previous"`
	}
	if err := json.Unmarshal(data, &audit); err != nil || audit.Previous.Phase != "HALTED" || audit.Previous.HaltCause == nil ||
		*audit.Previous.HaltCause != *lifecycle.HaltCause {
		t.Fatal("recovery audit lost the halt cause", err)
	}
	out.Reset()
	if err := summaryCLI([]string{"--state", root}, &out); err != nil || strings.Contains(out.String(), "Halted at") ||
		!strings.Contains(out.String(), "Start required") || summaryJSON(t, root)["halt_review"] != nil {
		t.Fatal("recovered summary still shows a halt", out.String(), err)
	}
}

func TestSummaryCLIHelpAndInvalidArguments(t *testing.T) {
	var out bytes.Buffer
	if err := summaryCLI([]string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "-json") {
		t.Fatal("help failed", err)
	}
	for _, args := range [][]string{{"--state", ""}, {"unexpected"}, {"--json", "--unknown"}, {"--state", t.TempDir()}} {
		out.Reset()
		if err := summaryCLI(args, &out); err == nil || out.Len() != 0 {
			t.Fatal("invalid arguments accepted or stdout polluted", args, err, out.String())
		}
	}
}

func TestSummaryTerminalStyling(t *testing.T) {
	root, _, _, _ := grantFixture(t)
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	var plain, styled bytes.Buffer
	if err := writeSupervisorSummary(&plain, report, false, false); err != nil {
		t.Fatal(err)
	}
	if err := writeSupervisorSummary(&styled, report, true, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.String(), "\x1b") || !strings.Contains(styled.String(), "\x1b[1mDispatcher\x1b[0m") {
		t.Fatal("incorrect terminal styling")
	}
	if summaryTerminal(&plain) {
		t.Fatal("non-file writer treated as terminal")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if summaryTerminal(devNull) {
		t.Fatal("non-terminal character device treated as terminal")
	}
	plain.Reset()
	if err := summaryCLI([]string{"--state", root, "--plain"}, &plain); err != nil || strings.Contains(plain.String(), "\x1b") {
		t.Fatal("plain output failed", err)
	}
}

func TestSummaryCommandQuotesStateRoot(t *testing.T) {
	if got := summaryCommand([]string{"agent-dispatcher", "supervisor-start", "--state", "/a b/$HOME/it's", "--detach"}, false); got != "agent-dispatcher supervisor-start --state '/a b/$HOME/it'\"'\"'s' --detach" {
		t.Fatal("incorrect POSIX command quoting", got)
	}
	if got := summaryCommand([]string{"bad\x1b[0m"}, true); got != "" {
		t.Fatal("terminal control character emitted")
	}
}

func TestSummaryRemainingBudget(t *testing.T) {
	for _, tc := range []struct {
		left, total int
		want        string
	}{
		{0, 8, "[--------]"},
		{5, 8, "[#####---]"},
		{8, 8, "[########]"},
		{1, 1000, "[#---------]"},
		{999, 1000, "[#########-]"},
	} {
		if got := summaryMeter(tc.left, tc.total, false); got != tc.want {
			t.Errorf("%d/%d remaining: got %q, want %q", tc.left, tc.total, got, tc.want)
		}
	}

	// Synthetic local snapshot for an authorized supervisor partway through a grant.
	root, _, _, _ := grantFixture(t)
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	active := &daemonLifecycle{Phase: "ACTIVE"}
	report["lifecycle"], report["lock"] = active, "locked_or_unavailable"
	report["next_action"] = supervisorNextAction(active, "locked_or_unavailable", false, false, 1, 1)
	report["recovery_advice"] = []recoveryAdvice{}
	g := report["grants"].([]map[string]any)[0]
	g["max_tasks"], g["remaining_tasks"], g["reserved"] = 8, 5, 3
	g["profile_names"] = []string{"check", "develop", "inspect"}
	var out bytes.Buffer
	if err := writeSupervisorSummary(&out, report, true, false); err != nil {
		t.Fatal(err)
	}
	t.Logf("Synthetic terminal summary\n%s", out.String())
	for _, want := range []string{"Authorization available", "█████░░░", "5/8", "check, develop, inspect", "Local snapshot only"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out.String(), "supervisor-start") || strings.Contains(out.String(), "Other grants") {
		t.Error("unexpected command or duplicate grant")
	}
}

// The grant counts are always shown, so they cost one line and no blank ones.
// The history limit adds a line only when it is lower than the free slots.
func TestSummaryGrantCountsStayCompact(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	grant := "    Grant     " + id + "  (eligible)\n"
	for _, tc := range []struct {
		retained, enrollable int
		want                 string
	}{
		{1, 31, grant + "  Grant slots   1 of 32 active  |  1 retained as history (limit 8000)\nLocal snapshot only  "},
		{7999, 1, grant + "  Grant slots   1 of 32 active  |  7999 retained as history (limit 8000)\n" +
			"  New grants    1 can still be added; the history limit is lower than the 31 free slots\nLocal snapshot only  "},
	} {
		report["retained_grants"], report["enrollable_grants"] = tc.retained, tc.enrollable
		var out bytes.Buffer
		if err := writeSupervisorSummary(&out, report, false, false); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("missing %q:\n%s (%v)", tc.want, out.String(), err)
		}
	}
}

func TestSummaryTerminalCommandWrap(t *testing.T) {
	root := "/var/lib/agentic-dev/dispatcher-state/owner's project"
	for _, argv := range [][]string{
		{"agent-dispatcher", "supervisor-recover", "--state", root, "--detach"},
		{"agent-dispatcher", "supervisor-reconcile", "--state", root, "--grant", strings.Repeat("a", 32)},
	} {
		plain, styled := summaryCommand(argv, false), summaryCommand(argv, true)
		if strings.Contains(plain, "\n") || !strings.Contains(styled, " \\\n      --state ") {
			t.Fatalf("unexpected command layout: %q vs %q", plain, styled)
		}
		for _, line := range strings.Split("  $ "+styled, "\n") {
			if len(line) > 80 {
				t.Errorf("terminal line too long: %q", line)
			}
		}
		if strings.ReplaceAll(styled, " \\\n      ", " ") != plain {
			t.Fatalf("wrapping changed arguments: %q", styled)
		}
	}
}
