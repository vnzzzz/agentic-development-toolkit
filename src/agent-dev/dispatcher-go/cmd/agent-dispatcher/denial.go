package main

import (
	"fmt"
	"reflect"
	"strings"
)

// Fixed classes of denied tool requests. Never persist a tool name, input,
// command, path, diff or the CLI's own denial text: only these classes and
// their counts leave the adapter.
const (
	denialRead    = "READ"
	denialEdit    = "EDIT"
	denialShell   = "SHELL"
	denialWeb     = "WEB"
	denialMCP     = "MCP"
	denialUnknown = "UNKNOWN"
)

// Display and validation order.
var denialClasses = []string{denialRead, denialEdit, denialShell, denialWeb, denialMCP, denialUnknown}

// PermissionDenial is the CLI's structured denial evidence and nothing more.
// It does not say why a request was denied, what the worker did before it or
// whether any validation passed, and it is never proof of absent side effects.
type PermissionDenial struct {
	Total int            `json:"total"`
	Tools map[string]int `json:"tools"`
	// Partial marks an adapter that stopped reading at the first denial, so
	// Total is a lower bound rather than a count.
	Partial bool `json:"partial,omitempty"`
	// BaseSHA is the commit the task worktree was created from. Without it a
	// later inspection cannot tell commits made since the start from history.
	BaseSHA string `json:"base_sha,omitempty"`
}

// permissionDenialError keeps errors.Is(err, errPermissionDenied) true for
// every existing classification while carrying the evidence to the journal.
type permissionDenialError struct{ evidence PermissionDenial }

func (e *permissionDenialError) Error() string { return errPermissionDenied.Error() }
func (e *permissionDenialError) Unwrap() error { return errPermissionDenied }

// Classification is by exact CLI tool name. An entry that is not an object, has
// no string tool name or names a tool outside this list stays UNKNOWN rather
// than being guessed from its input.
func classifyDeniedTool(entry any) string {
	fields, ok := entry.(map[string]any)
	if !ok {
		return denialUnknown
	}
	name, ok := fields["tool_name"].(string)
	if !ok {
		return denialUnknown
	}
	switch name {
	case "Read", "Glob", "Grep", "LS", "NotebookRead":
		return denialRead
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return denialEdit
	case "Bash":
		return denialShell
	case "WebFetch", "WebSearch":
		return denialWeb
	}
	if strings.HasPrefix(name, "mcp__") {
		return denialMCP
	}
	return denialUnknown
}

func claudeDenial(entries []any) *permissionDenialError {
	tools := map[string]int{}
	for _, entry := range entries {
		tools[classifyDeniedTool(entry)]++
	}
	return &permissionDenialError{PermissionDenial{Total: len(entries), Tools: tools}}
}

func (d PermissionDenial) markdown(language string) string {
	var classes []string
	for _, class := range denialClasses {
		if n := d.Tools[class]; n > 0 {
			classes = append(classes, fmt.Sprintf("%s %d", class, n))
		}
	}
	return fmt.Sprintf(tr(language, "| Denied requests, not run | %d (%s) |\n", "| 実行前に拒否された要求 | %d（%s） |\n"), d.Total, strings.Join(classes, ", "))
}

func validDenialClass(class string) bool {
	for _, known := range denialClasses {
		if class == known {
			return true
		}
	}
	return false
}

// Older journals have no evidence, which stays valid and means "not recorded".
// A completed record keeps the denial only when its result reports the same one.
func validPermissionDenial(r Record) bool {
	d := r.PermissionDenial
	if d == nil {
		return true
	}
	if !d.valid() {
		return false
	}
	if completedOutcome(r.Outcome) {
		m, err := parseResultMetadata(r.Body)
		return err == nil && r.State != "UNCERTAIN" && reflect.DeepEqual(m.PermissionDenial, d)
	}
	return r.State == "UNCERTAIN" && (r.Outcome == "PERMISSION_DENIED" ||
		r.Outcome == "EXECUTION_UNCERTAIN" || r.Outcome == "SECRET_SCAN_BLOCKED")
}

func (d PermissionDenial) valid() bool {
	if d.Total < 1 || (d.BaseSHA != "" && !shaRE.MatchString(d.BaseSHA)) {
		return false
	}
	sum := 0
	for class, n := range d.Tools {
		if !validDenialClass(class) || n < 1 {
			return false
		}
		sum += n
	}
	return sum == d.Total
}
