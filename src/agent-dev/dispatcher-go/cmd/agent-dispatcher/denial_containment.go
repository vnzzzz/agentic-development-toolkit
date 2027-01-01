package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
)

// Whether the CLI's own event stream accounts for every tool request of the
// session, with each denied request refused before it ran and every executed
// one limited to reading or to regular files in the candidate scope.
//
// The caller has already checked the offered tool set, the CLI exit and the
// terminal event. None of those, nor a tool class, is enough on its own. The
// stream is still evidence from the CLI, not an OS observation, so anything
// unfamiliar or unaccounted for answers false and the task stays uncertain.
//
// Only an entry in permission_denials says that a request was refused before
// it ran. An error answer alone does not: a tool can fail after taking effect.
func deniedBeforeExecution(data []byte, workspace string, offered, scopes []string, denied []any) bool {
	type call struct {
		name           string
		input          json.RawMessage
		results        int
		failed, denied bool
	}
	calls := map[string]*call{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e struct {
			Type    string          `json:"type"`
			Subtype string          `json:"subtype"`
			Message json.RawMessage `json:"message"`
		}
		if decodeJSON(line, &e) != nil {
			return false
		}
		switch e.Type {
		case "assistant", "user":
		case "system":
			// Only init has a checked contract (verifyClaudeInit). Others can
			// report work outside the tool set, such as hooks.
			if e.Subtype != "init" {
				return false
			}
			continue
		case "result", "rate_limit_event":
			continue
		default:
			return false
		}
		// Missing, null, empty or plain-text content could stand for a request
		// that is not shown, so only a list of known blocks is accepted.
		var message struct {
			Content []struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				ToolUseID string          `json:"tool_use_id"`
				IsError   bool            `json:"is_error"`
				Content   any             `json:"content"`
			} `json:"content"`
		}
		if decodeJSON(e.Message, &message) != nil || len(message.Content) == 0 {
			return false
		}
		for _, b := range message.Content {
			switch {
			case b.Type == "text", e.Type == "assistant" && (b.Type == "thinking" || b.Type == "redacted_thinking"):
			case e.Type == "assistant" && b.Type == "tool_use":
				if b.ID == "" || b.Name == "" || calls[b.ID] != nil {
					return false
				}
				calls[b.ID] = &call{name: b.Name, input: b.Input}
			case e.Type == "user" && b.Type == "tool_result":
				c := calls[b.ToolUseID]
				if c == nil || b.Content == nil {
					return false
				}
				c.results++
				c.failed = b.IsError
			default:
				return false
			}
		}
	}
	for _, entry := range denied {
		fields, _ := entry.(map[string]any)
		id, _ := fields["tool_use_id"].(string)
		name, _ := fields["tool_name"].(string)
		c := calls[id]
		if c == nil || c.name != name || c.denied {
			return false
		}
		c.denied = true
	}
	available := map[string]bool{}
	for _, tool := range offered {
		available[tool] = true
	}
	for _, c := range calls {
		if c.results != 1 {
			return false
		}
		if c.denied {
			if !c.failed {
				return false
			}
			continue
		}
		// Without its own denial entry, a request for a tool this session does
		// not have is unexplained, even if it was answered with an error.
		if !available[c.name] {
			return false
		}
		switch c.name {
		case "Read", "Glob", "Grep":
		case "Edit", "Write":
			if !editWithinScope(c.input, workspace, scopes) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// The scope check of candidate capture cannot see an edit that left the
// worktree, so the requested path itself is checked, including symlinks.
func editWithinScope(input json.RawMessage, workspace string, scopes []string) bool {
	var in struct {
		Path string `json:"file_path"`
	}
	if decodeJSON(input, &in) != nil || !filepath.IsAbs(in.Path) || filepath.Clean(in.Path) != in.Path {
		return false
	}
	path, ok := strings.CutPrefix(in.Path, workspace+"/")
	if !ok || !candidatePathAllowed(path, scopes) {
		return false
	}
	_, err := candidateFileSize(workspace, path)
	return err == nil
}
