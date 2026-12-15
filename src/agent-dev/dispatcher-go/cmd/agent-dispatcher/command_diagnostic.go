package main

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"

	"github.com/vnzzzz/agentic-development-toolkit/dispatcher/internal/protocol"
)

const maxDiagnosticBytes = 4096
const maxDiagnosticCount = 1000000

// This is a command's self-reported observation, not a Dispatcher inference
// or proof that the command is correct. Unknown text is never projected.
type commandDiagnostic struct {
	State  string `json:"state"`
	Stage  string `json:"stage,omitempty"`
	Reason string `json:"reason,omitempty"`
	Passed *int64 `json:"passed,omitempty"`
	Failed *int64 `json:"failed,omitempty"`
}

func validateDiagnosticCatalog(p Policy) error {
	for _, s := range p.Profiles {
		if s.DiagnosticStdout && (s.Mode != "command" || !sessionMode(p) || p.StateStorage != "persistent" ||
			p.PublishText || artifactOutputLimit(s) != 0) {
			return errors.New("structured stdout diagnostics require a private bounded command without artifact output")
		}
	}
	return nil
}

func (d commandDiagnostic) valid(exit int) bool {
	switch d.State {
	case "ABSENT", "INVALID":
		return d.Stage == "" && d.Reason == "" && d.Passed == nil && d.Failed == nil
	case "REPORTED":
	default:
		return false
	}
	switch d.Stage {
	case "SETUP", "DEPENDENCIES", "PRECONDITIONS", "BUILD", "TEST", "VALIDATION", "CLEANUP":
	default:
		return false
	}
	switch d.Reason {
	case "OK":
		if exit != 0 || (d.Failed != nil && *d.Failed != 0) {
			return false
		}
	case "DEPENDENCY_MISSING", "PRECONDITION_FAILED", "BUILD_FAILED", "TEST_FAILED", "VALIDATION_FAILED", "OTHER_FAILURE":
		if exit == 0 {
			return false
		}
	default:
		return false
	}
	for _, n := range []*int64{d.Passed, d.Failed} {
		if n != nil && (*n < 0 || *n > maxDiagnosticCount) {
			return false
		}
	}
	return true
}

func collectCommandDiagnostic(data []byte, exit int) *commandDiagnostic {
	if len(data) > maxDiagnosticBytes {
		return &commandDiagnostic{State: "INVALID"}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return &commandDiagnostic{State: "ABSENT"}
	}
	fields, err := protocol.DecodeFlat(data)
	if err != nil || fields["version"] != int64(1) {
		return &commandDiagnostic{State: "INVALID"}
	}
	d := &commandDiagnostic{State: "REPORTED"}
	d.Stage, _ = fields["stage"].(string)
	d.Reason, _ = fields["reason"].(string)
	for key, value := range fields {
		switch key {
		case "version", "stage", "reason":
		case "passed", "failed":
			n, ok := value.(int64)
			if !ok {
				return &commandDiagnostic{State: "INVALID"}
			}
			if key == "passed" {
				d.Passed = &n
			} else {
				d.Failed = &n
			}
		default:
			return &commandDiagnostic{State: "INVALID"}
		}
	}
	if !d.valid(exit) {
		return &commandDiagnostic{State: "INVALID"}
	}
	return d
}

func validDiagnosticResult(m resultMetadata) bool {
	return m.CommandDiagnostic == nil || (m.Agent == "command" && m.ExitCode != nil &&
		m.Outcome == "COMMAND_EXITED" && m.StdoutArtifact == nil && m.FileArtifact == nil &&
		m.CommandDiagnostic.valid(*m.ExitCode))
}

func (d commandDiagnostic) markdown(language string) string {
	out := fmt.Sprintf(tr(language, "| Command-reported diagnostic | `%s` |\n", "| コマンド自己申告診断 | `%s` |\n"), d.State)
	if d.State == "REPORTED" {
		out += fmt.Sprintf(tr(language, "| Reported stage | `%s` |\n| Reported reason | `%s` |\n", "| 申告段階 | `%s` |\n| 申告理由 | `%s` |\n"), d.Stage, d.Reason)
		if d.Passed != nil {
			out += fmt.Sprintf(tr(language, "| Reported passed | %d |\n", "| 申告成功数 | %d |\n"), *d.Passed)
		}
		if d.Failed != nil {
			out += fmt.Sprintf(tr(language, "| Reported failed | %d |\n", "| 申告失敗数 | %d |\n"), *d.Failed)
		}
	}
	return out
}

// The retained report and immutable result must agree before either normal
// publication or explicit read-only reconciliation. No raw diagnostic text
// or stderr is needed for this check.
func verifyCommandDiagnostic(p Policy, j *Journal, r Record) error {
	enabled := false
	for _, s := range p.Profiles {
		enabled = enabled || s.DiagnosticStdout
	}
	if !enabled {
		return nil
	}
	m, err := parseResultMetadata(r.Body)
	if err != nil || m.TaskID != r.TaskID || m.CommentID != r.CommentID || m.TaskSHA != r.TaskSHA ||
		m.PolicySHA != j.PolicySHA || m.Repo != p.Repo || m.ResultSHA != digest([]byte(r.Result)) {
		return errors.New("invalid diagnostic result binding")
	}
	s, err := resolveProfile(p, m.Profile)
	if err != nil {
		return err
	}
	if !s.DiagnosticStdout {
		if m.CommandDiagnostic != nil {
			return errors.New("unexpected command diagnostic")
		}
		return nil
	}
	var report struct {
		ExitCode          int                `json:"exit_code"`
		ArgvSHA           string             `json:"argv_sha256"`
		StdoutBytes       int64              `json:"stdout_bytes"`
		StdoutSHA         string             `json:"stdout_sha256"`
		StdoutTail        string             `json:"stdout_tail"`
		CommandDiagnostic *commandDiagnostic `json:"command_diagnostic"`
	}
	if m.CommandDiagnostic == nil || m.ExitCode == nil || r.Execution == nil || r.Execution.ExitCode == nil ||
		*r.Execution.ExitCode != *m.ExitCode || decodeStrict([]byte(r.Result), &report) != nil ||
		report.ExitCode != *m.ExitCode || report.StdoutBytes < 0 || report.StdoutBytes > 16<<20 ||
		report.StdoutTail != "" || !artifactSHA256RE.MatchString(report.ArgvSHA) ||
		!artifactSHA256RE.MatchString(report.StdoutSHA) || !reflect.DeepEqual(report.CommandDiagnostic, m.CommandDiagnostic) {
		return errors.New("diagnostic report differs from authorized command evidence")
	}
	return nil
}
