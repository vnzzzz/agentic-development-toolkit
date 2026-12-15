package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/vnzzzz/agentic-development-toolkit/dispatcher/internal/protocol"
)

const taskMarker = "<!-- agent-dispatch-task/v3\n"
const resultMarker = "<!-- agent-dispatch-result/v3\n"

var errStaleHead = errors.New("stale HEAD")
var errTaskExpired = errors.New("task expired")

type Comment struct {
	ID       int64  `json:"id"`
	Body     string `json:"body"`
	IssueURL string `json:"issue_url"`
	Created  string `json:"created_at"`
	Updated  string `json:"updated_at"`
	User     struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

type Task struct {
	ArtifactTaskID string
	ArtifactSHA    string
	artifactStdin  string
	artifactReady  bool
	artifactIODir  string
	ID             string
	BaseSHA        string
	Branch         string
	Language       string
	Prompt         string
	Profile        string
	CommandVariant string
	Timeout        int64
	Priority       int64
	Expires        time.Time
	CommentID      int64
	SHA            string
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func decodeJSON(data []byte, out any) error {
	return json.Unmarshal(data, out)
}

func decodeStrict(data []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func issueURL(p Policy) string {
	return "https://api.github.com/repos/" + p.Repo + "/issues/" + decimal(p.Issue)
}

// Managed tasks name an immutable local grant. Other generations on the
// same Issue are not candidates, even when they are still unexpired.
func taskForPolicy(c Comment, p Policy) bool {
	if !strings.HasPrefix(c.Body, taskMarker) {
		return false
	}
	if p.GrantID == "" {
		return true
	}
	if len(c.Body) > 16000 {
		return false
	}
	metadata, _, err := splitComment(c.Body, taskMarker)
	if err != nil {
		return false
	}
	m, err := protocol.DecodeFlat(metadata)
	return err == nil && m["grant_id"] == p.GrantID
}

func parseTask(c Comment, p Policy, head string, now time.Time) (Task, error) {
	var t Task
	if c.ID <= p.After || c.User.ID != p.Author || c.IssueURL != issueURL(p) ||
		c.Created == "" || c.Created != c.Updated || !strings.HasPrefix(c.Body, taskMarker) || len(c.Body) > 16000 {
		return t, errors.New("invalid task transport")
	}
	if _, err := time.Parse(time.RFC3339, c.Created); err != nil {
		return t, err
	}
	metadata, prompt, err := splitComment(c.Body, taskMarker)
	if err != nil {
		return t, err
	}
	m, err := protocol.DecodeFlat(metadata)
	if err != nil {
		return t, errors.New("invalid task schema")
	}
	// Preserve an unambiguous UUID for rejection journaling even when the
	// decoded object has the wrong field count. Never accept that schema.
	t.ID, _ = m["task_id"].(string)
	expectedFields := 8
	if p.GrantID != "" {
		expectedFields++
		if m["grant_id"] != p.GrantID {
			return t, errors.New("task outside grant")
		}
	}
	if len(p.ApprovedBranches) != 0 {
		expectedFields++
	}
	_, hasArtifactTask := m["artifact_task_id"]
	_, hasArtifactSHA := m["artifact_sha256"]
	if hasArtifactTask {
		expectedFields++
	}
	if hasArtifactSHA {
		expectedFields++
	}
	_, hasVariant := m["command_variant"]
	if hasVariant {
		expectedFields++
	}
	_, hasTimeout := m["timeout_seconds"]
	_, hasExpiry := m["expires_at"]
	if grantLifetimeBudget(p) {
		if !hasTimeout {
			expectedFields--
		}
		if !hasExpiry {
			expectedFields--
		}
	}
	if _, hiddenPrompt := m["prompt"]; hiddenPrompt || len(m) != expectedFields {
		return t, errors.New("invalid task schema")
	}
	s := func(k string) string { v, _ := m[k].(string); return v }
	n := func(k string) int64 { v, _ := m[k].(int64); return v }
	t = Task{ID: s("task_id"), BaseSHA: s("base_sha"), Branch: s("branch"), Language: p.CollaborationLanguage, Prompt: prompt, Timeout: n("timeout_seconds"),
		Priority: n("priority"), Profile: s("profile"), CommandVariant: s("command_variant"), ArtifactTaskID: s("artifact_task_id"), ArtifactSHA: s("artifact_sha256"), CommentID: c.ID, SHA: digest([]byte(c.Body))}
	// Require the priority field even if it is zero.
	_, priorityOK := m["priority"].(int64)
	spec, profileErr := resolveProfile(p, t.Profile)
	if hasVariant != (t.CommandVariant != "") || !validCommandSelection(spec, t.CommandVariant) {
		return t, errors.New("command variant outside local profile")
	}
	if hasArtifactTask != (t.ArtifactTaskID != "") || hasArtifactSHA != (t.ArtifactSHA != "") ||
		!validArtifactSelection(spec, t) {
		return t, errors.New("artifact input outside local profile")
	}
	if grantLifetimeBudget(p) && !hasTimeout {
		t.Timeout = profileTimeoutLimit(p, spec)
	} else if t.Timeout < 1 {
		return t, errors.New("invalid explicit task timeout")
	}
	if grantLifetimeBudget(p) && !hasExpiry {
		t.Expires = p.Expires
	} else {
		t.Expires, err = time.Parse(time.RFC3339, s("expires_at"))
	}
	if grantLifetimeBudget(p) && t.Expires.After(p.Expires) {
		return t, errors.New("task expiry outside grant lifetime")
	}
	if err != nil || n("version") != 3 || s("repo") != p.Repo || profileErr != nil ||
		!idRE.MatchString(t.ID) || !shaRE.MatchString(t.BaseSHA) ||
		!priorityOK || t.Priority < 0 || t.Priority > 100 || !validTaskTimeout(p, spec, t.Timeout) ||
		(spec.Mode == "command" && t.Prompt != commandPrompt(t)) ||
		len(t.Prompt) > 4000 || strings.TrimSpace(t.Prompt) == "" ||
		strings.HasPrefix(strings.TrimSpace(t.Prompt), "/") || strings.ContainsRune(t.Prompt, 0) {
		return t, errors.New("invalid task fields or stale HEAD")
	}
	// Policy expiry and task expiry are checked independently at launch.
	if !now.Before(p.Expires) {
		return t, errStopped
	}
	if !now.Before(t.Expires) {
		return t, errTaskExpired
	}
	if p.PRPublication != nil && spec.Mode == "goal-development" &&
		(!p.PRPublication.allowsProfile(t.Profile) || t.Branch != p.PRPublication.Branch) {
		return t, errors.New("development task outside bound PR")
	}
	if grantLifetimeBudget(p) {
		for key := range m {
			switch key {
			case "version", "task_id", "repo", "profile", "base_sha", "priority", "timeout_seconds", "expires_at", "command_variant", "artifact_task_id", "artifact_sha256":
			case "grant_id":
				if p.GrantID == "" {
					return t, errors.New("unexpected grant field")
				}
			case "branch":
				if len(p.ApprovedBranches) == 0 {
					return t, errors.New("unexpected branch field")
				}
			default:
				return t, errors.New("unknown task field")
			}
		}
	}
	if len(p.ApprovedBranches) != 0 {
		if !approvedBranch(p, t.Branch) {
			return t, errors.New("branch outside local scope")
		}
	} else if !approvedHead(p, head, t.BaseSHA) {
		return t, errStaleHead
	}
	return t, nil
}
