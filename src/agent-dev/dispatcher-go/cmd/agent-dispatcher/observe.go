package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
)

const statusMarker = "<!-- agent-dispatch-status/v2\n"

var sessionIDRE = regexp.MustCompile("^[0-9a-f]{32}$")
var errPollUnavailable = errors.New("queue poll unavailable")
var errStatusUnavailable = errors.New("live status unavailable; no new task")

// Bound to the immutable policy and local journal. Intent precedes the sole
// POST; uncertain creation is reconciled by GET, never another POST.
type StatusBinding struct {
	SessionID string `json:"session_id"`
	Intent    bool   `json:"intent"`
	CommentID int64  `json:"comment_id,omitempty"`
}

func newStatusBinding() (*StatusBinding, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return &StatusBinding{SessionID: hex.EncodeToString(id[:])}, nil
}

func validateStatusBinding(p Policy, b *StatusBinding) error {
	if !p.LiveStatus && b == nil {
		return nil
	}
	if !p.LiveStatus || b == nil || !sessionIDRE.MatchString(b.SessionID) ||
		b.CommentID < 0 || (b.CommentID != 0 && (!b.Intent || b.CommentID <= p.After)) {
		return errors.New("invalid live status binding")
	}
	return nil
}

type statusSnapshot struct {
	Version         int    `json:"version"`
	Language        string `json:"collaboration_language,omitempty"`
	Repo            string `json:"repo"`
	Issue           int64  `json:"issue"`
	SessionID       string `json:"session_id"`
	PolicySHA       string `json:"policy_sha256"`
	Phase           string `json:"phase"`
	HeartbeatAt     string `json:"heartbeat_at"`
	LastPollAt      string `json:"last_successful_poll_at,omitempty"`
	Candidates      int    `json:"candidates_at_last_poll"`
	TaskID          string `json:"task_id,omitempty"`
	TaskCommentID   int64  `json:"task_comment_id,omitempty"`
	TaskProfile     string `json:"task_profile,omitempty"`
	BaseSHA         string `json:"base_sha,omitempty"`
	StartedAt       string `json:"task_started_at,omitempty"`
	MaxTasks        int    `json:"max_tasks"`
	Published       int    `json:"published"`
	Rejected        int    `json:"rejected"`
	LastResult      int64  `json:"last_result_comment_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
	PolicyExpiresAt string `json:"policy_expires_at"`
}

type statusRemote interface {
	remote
	patchStatus(context.Context, int64, string) (Comment, error)
}

func (g github) patchStatus(ctx context.Context, id int64, body string) (Comment, error) {
	var c Comment
	data, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return c, err
	}
	err = g.call(ctx, "api-comment", data, &c, "--method", "PATCH", "repos/"+g.p.Repo+"/issues/comments/"+decimal(id), "--input", "-")
	return c, err
}

func (s statusSnapshot) body() (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return joinComment(statusMarker, b, s.markdown()), nil
}

func statusIdentity(c Comment, p Policy, s statusSnapshot) bool {
	got, err := parseStatus(c.Body)
	return err == nil && c.ID > p.After && c.User.ID == p.Publisher && c.IssueURL == issueURL(p) &&
		c.Created != "" && c.Updated != "" &&
		got.Version == 2 && got.Language == s.Language && got.Repo == s.Repo && got.Issue == s.Issue &&
		got.SessionID == s.SessionID && got.PolicySHA == s.PolicySHA
}

func findStatus(all []Comment, p Policy, binding *StatusBinding, s statusSnapshot) (int64, error) {
	var found int64
	for _, c := range all {
		candidate, err := parseStatus(c.Body)
		if c.ID > p.After && c.User.ID == p.Publisher && strings.HasPrefix(c.Body, statusMarker) && err != nil {
			return 0, errors.New("malformed publisher status")
		}
		sameSession := err == nil && candidate.SessionID == s.SessionID
		if !sameSession && (binding.CommentID == 0 || c.ID != binding.CommentID) {
			continue
		}
		if !statusIdentity(c, p, s) || found != 0 || (binding.CommentID != 0 && c.ID != binding.CommentID) {
			return 0, errors.New("conflicting live status comment")
		}
		found = c.ID
	}
	if binding.CommentID != 0 && found != binding.CommentID {
		return 0, errors.New("bound live status missing")
	}
	return found, nil
}

type liveObserver struct {
	mu             sync.Mutex
	gate           chan struct{}
	api            statusRemote
	p              Policy
	id             int64
	snapshot       statusSnapshot
	failed         bool
	identityFailed bool
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func openLiveObserver(ctx context.Context, dir string, p Policy, j *Journal, api statusRemote) (*liveObserver, error) {
	if !p.LiveStatus {
		return nil, nil
	}
	if err := validateStatusBinding(p, j.Status); err != nil {
		return nil, err
	}
	b := j.Status
	s := statusSnapshot{Version: 2, Language: p.CollaborationLanguage, Repo: p.Repo, Issue: p.Issue, SessionID: b.SessionID,
		PolicySHA: j.PolicySHA, Phase: "STARTING", HeartbeatAt: nowStamp(),
		PolicyExpiresAt: p.Expires.UTC().Format(time.RFC3339), MaxTasks: p.MaxTasks}
	all, err := api.comments(ctx)
	if err != nil {
		return nil, errStatusUnavailable
	}
	id, err := findStatus(all, p, b, s)
	if err != nil {
		return nil, err
	}
	if !b.Intent {
		if id != 0 {
			return nil, errors.New("live status without local intent")
		}
		body, err := s.body()
		if err != nil {
			return nil, err
		}
		b.Intent = true
		if err := writeJournal(dir, j); err != nil {
			return nil, err
		}
		if ctx.Err() != nil || !allowed(dir, p) {
			return nil, errStopped
		}
		// A lost response is reconciled by reading the exact session marker.
		c, postErr := api.post(ctx, body)
		if postErr == nil && (!statusIdentity(c, p, s) || c.Body != body) {
			return nil, errors.New("unexpected live status POST response")
		}
		all, err = api.comments(ctx)
		if err != nil {
			return nil, errStatusUnavailable
		}
		id, err = findStatus(all, p, b, s)
		if err != nil {
			return nil, err
		}
		if postErr == nil && c.ID != id {
			return nil, errors.New("live status POST identity mismatch")
		}
	}
	if id == 0 {
		return nil, errors.New("unresolved live status creation; no retry")
	}
	if b.CommentID == 0 {
		b.CommentID = id
		if err := writeJournal(dir, j); err != nil {
			return nil, err
		}
	}
	o := &liveObserver{api: api, p: p, id: id, snapshot: s, gate: make(chan struct{}, 1)}
	if err := o.phase(ctx, j, "STARTING", nil, ""); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *liveObserver) healthy() error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failed {
		return errStatusUnavailable
	}
	return nil
}

func (o *liveObserver) polled(candidates int) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.snapshot.LastPollAt = nowStamp()
	o.snapshot.Candidates = candidates
}

// The gate serializes remote updates, but waiting for it is cancellable.
// The metadata mutex never spans an API request.
func (o *liveObserver) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case o.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			o.release()
			return err
		}
		return nil
	}
}

func (o *liveObserver) release() { <-o.gate }

func (o *liveObserver) fail(identity bool) error {
	o.mu.Lock()
	o.failed = true
	o.identityFailed = o.identityFailed || identity
	o.mu.Unlock()
	return errStatusUnavailable
}

// Caller owns the gate. Copy metadata under a short lock before doing I/O.
func (o *liveObserver) sendLocked(ctx context.Context, terminal bool) error {
	o.mu.Lock()
	if o.identityFailed || (o.failed && !terminal) {
		o.mu.Unlock()
		return errStatusUnavailable
	}
	if err := ctx.Err(); err != nil {
		o.mu.Unlock()
		return err
	}
	o.snapshot.HeartbeatAt = nowStamp()
	snapshot := o.snapshot
	o.mu.Unlock()
	body, err := snapshot.body()
	if err != nil {
		return o.fail(true)
	}
	// Recheck the exact bot-owned target before editing.
	previous, err := o.api.fetch(ctx, o.id)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return o.fail(false)
	}
	if previous.ID != o.id || !statusIdentity(previous, o.p, snapshot) {
		return o.fail(true)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := o.api.patchStatus(ctx, o.id, body)
	if err != nil {
		if ctx.Err() != nil {
			return o.fail(false)
		}
		// Lost PATCH response: an exact readback proves this same update.
		// Do not repeat the mutation or accept merely a matching session.
		c, err = o.api.fetch(ctx, o.id)
		if err != nil {
			return o.fail(false)
		}
		if c.ID != o.id || !statusIdentity(c, o.p, snapshot) {
			return o.fail(true)
		}
		if c.Body != body {
			return o.fail(false)
		}
	}
	if c.ID != o.id || c.Body != body || !statusIdentity(c, o.p, snapshot) {
		return o.fail(true)
	}
	return nil
}

func (o *liveObserver) phase(ctx context.Context, j *Journal, phase string, t *Task, reason string) error {
	return o.setPhase(ctx, j, phase, t, reason, false)
}

func (o *liveObserver) setPhase(ctx context.Context, j *Journal, phase string, t *Task, reason string, terminal bool) error {
	if o == nil {
		return nil
	}
	if err := o.acquire(ctx); err != nil {
		return err
	}
	defer o.release()
	o.mu.Lock()
	if o.identityFailed || (o.failed && !terminal) {
		o.mu.Unlock()
		return errStatusUnavailable
	}
	before := o.snapshot
	s := &o.snapshot
	s.Phase, s.Reason = phase, reason
	s.Published, s.Rejected = 0, len(j.Rejections)
	for _, r := range j.Records {
		if r.State == "PUBLISHED" {
			s.Published++
			if r.RemoteID > s.LastResult {
				s.LastResult = r.RemoteID
			}
		}
	}
	if t == nil {
		s.TaskID, s.BaseSHA, s.StartedAt, s.TaskProfile, s.TaskCommentID = "", "", "", "", 0
	} else {
		if s.TaskID != t.ID || s.StartedAt == "" {
			s.StartedAt = nowStamp()
			s.BaseSHA, s.TaskProfile, s.TaskCommentID = "", "", 0
		}
		s.TaskID = t.ID
		if t.CommentID > 0 {
			s.TaskCommentID = t.CommentID
		}
		if t.Profile != "" {
			s.TaskProfile = t.Profile
		}
		if t.BaseSHA != "" {
			s.BaseSHA = t.BaseSHA
		}
	}
	unchanged := before == *s && phase != "STARTING"
	o.mu.Unlock()
	if unchanged {
		return ctx.Err()
	}
	return o.sendLocked(ctx, terminal)
}

func (o *liveObserver) beat(ctx context.Context) error {
	if err := o.acquire(ctx); err != nil {
		return err
	}
	defer o.release()
	return o.sendLocked(ctx, false)
}

func (o *liveObserver) heartbeat(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := o.beat(ctx); err != nil {
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// Final telemetry only; this context cannot admit or publish a task result.
// A killed process or unavailable GitHub leaves the last heartbeat stale.
func (o *liveObserver) finish(j *Journal, runErr error, complete bool) error {
	phase, reason := "STOPPED", "SESSION_EXIT"
	if complete {
		phase, reason = "COMPLETE", "TASK_LIMIT"
	} else if runErr != nil && !errors.Is(runErr, errStopped) {
		phase, reason = "BLOCKED", "RUN_HALTED"
	}
	var task *Task
	for _, r := range j.Records {
		if r.State != "PUBLISHED" {
			phase, reason = "BLOCKED", r.State
			if r.Failure != nil {
				reason = r.Failure.Stage + "_" + r.Failure.Reason
			}
			task = &Task{ID: r.TaskID}
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalStatusBudget)
	defer cancel()
	return o.setPhase(ctx, j, phase, task, reason, true)
}

// Count only unseen possible task comments. The full list still goes through
// selectTask for replay, rejected comment integrity and publisher checks.
func pendingCandidates(all []Comment, j *Journal, p Policy) int {
	known := map[int64]bool{}
	for _, r := range j.Records {
		known[r.CommentID] = true
	}
	n := 0
	for _, c := range all {
		if c.ID > p.After && c.User.ID == p.Author && strings.HasPrefix(c.Body, taskMarker) && !known[c.ID] {
			if _, rejected := j.Rejections[c.ID]; !rejected {
				n++
			}
		}
	}
	return n
}

func pollDelay(idle, jitter int) time.Duration {
	seconds := 30 << min(max(idle, 0), 2)
	return time.Duration(min(seconds+min(max(jitter, 0), 5), 120)) * time.Second
}

func pausePoll(ctx context.Context, deadline time.Time, delay time.Duration) error {
	timer := time.NewTimer(min(delay, max(time.Until(deadline), 0)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errStopped
	case <-timer.C:
		return nil
	}
}

// Verify retained immutable published evidence before admitting new work,
// even during an otherwise idle poll.
func verifyPublishedHistory(all []Comment, j *Journal, p Policy) error {
	tasks := map[int64]Record{}
	results := map[int64]Record{}
	for _, r := range j.Records {
		if r.State == "PUBLISHED" {
			tasks[r.CommentID] = r
			results[r.RemoteID] = r
		}
	}
	for _, c := range all {
		if r, ok := tasks[c.ID]; ok {
			if c.User.ID != p.Author || c.IssueURL != issueURL(p) ||
				c.Created == "" || c.Created != c.Updated || digest([]byte(c.Body)) != r.TaskSHA {
				return errors.New("published task evidence changed")
			}
			delete(tasks, c.ID)
		}
		if r, ok := results[c.ID]; ok {
			if c.User.ID != p.Publisher || c.IssueURL != issueURL(p) ||
				c.Created == "" || c.Created != c.Updated || c.Body != r.Body {
				return errors.New("published result evidence changed")
			}
			delete(results, c.ID)
		}
	}
	if len(tasks) != 0 || len(results) != 0 {
		return errors.New("published evidence missing")
	}
	return nil
}
