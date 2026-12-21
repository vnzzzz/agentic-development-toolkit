package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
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
	Version          int               `json:"version"`
	GrantID          string            `json:"grant_id,omitempty"`
	Language         string            `json:"collaboration_language,omitempty"`
	Repo             string            `json:"repo"`
	Issue            int64             `json:"issue"`
	SessionID        string            `json:"session_id"`
	PolicySHA        string            `json:"policy_sha256"`
	Phase            string            `json:"phase"`
	HeartbeatAt      string            `json:"heartbeat_at"`
	LastPollAt       string            `json:"last_successful_poll_at,omitempty"`
	Candidates       int               `json:"candidates_at_last_poll"`
	TaskID           string            `json:"task_id,omitempty"`
	TaskCommentID    int64             `json:"task_comment_id,omitempty"`
	TaskProfile      string            `json:"task_profile,omitempty"`
	BaseSHA          string            `json:"base_sha,omitempty"`
	StartedAt        string            `json:"task_started_at,omitempty"`
	MaxTasks         int               `json:"max_tasks"`
	Published        int               `json:"published"`
	Rejected         int               `json:"rejected"`
	LastResult       int64             `json:"last_result_comment_id,omitempty"`
	Reason           string            `json:"reason,omitempty"`
	PolicyExpiresAt  string            `json:"policy_expires_at"`
	Scope            *statusScope      `json:"scope,omitempty"`
	RecentRejections []statusRejection `json:"recent_rejections,omitempty"`
	WorkItems        *statusWorkItems  `json:"work_items,omitempty"`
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
		got.Version == 2 && got.GrantID == s.GrantID && got.Language == s.Language && got.Repo == s.Repo && got.Issue == s.Issue &&
		got.SessionID == s.SessionID && got.PolicySHA == s.PolicySHA && reflect.DeepEqual(got.Scope, s.Scope) &&
		(s.Scope == nil || (got.MaxTasks == s.MaxTasks && got.PolicyExpiresAt == s.PolicyExpiresAt))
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
	mu              sync.Mutex
	gate            chan struct{}
	api             statusRemote
	p               Policy
	id              int64
	snapshot        statusSnapshot
	failed          bool
	identityFailed  bool
	idleReadBlocked bool

	// The first status failure; later and terminal failures never replace it.
	failure error
}

// Caller holds o.mu.
func (o *liveObserver) failureLocked() error {
	if o.failure != nil {
		return o.failure
	}
	return errStatusUnavailable
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func initialStatusSnapshot(p Policy, j *Journal) statusSnapshot {
	return statusSnapshot{Version: 2, GrantID: p.GrantID, Language: p.CollaborationLanguage, Repo: p.Repo, Issue: p.Issue, SessionID: j.Status.SessionID,
		PolicySHA: j.PolicySHA, Phase: "STARTING", HeartbeatAt: nowStamp(),
		PolicyExpiresAt: p.Expires.UTC().Format(time.RFC3339), MaxTasks: p.MaxTasks, Scope: disclosedScope(p)}
}

func openLiveObserver(ctx context.Context, dir string, p Policy, j *Journal, api statusRemote) (*liveObserver, error) {
	if !p.LiveStatus {
		return nil, nil
	}
	if err := validateStatusBinding(p, j.Status); err != nil {
		return nil, err
	}
	b := j.Status
	s := initialStatusSnapshot(p, j)
	// Scope is immutable and explicitly disclosed; inspect the exact new
	// metadata and Markdown projection once before any status mutation.
	if s.Scope != nil {
		if err := scanStatusScope(ctx, p, s); err != nil {
			return nil, err
		}
	}
	all, err := api.comments(ctx)
	if err != nil {
		// Only the first read, before any status creation intent or POST.
		if p.GrantID != "" && isGETDeadline(err) {
			return nil, errSupervisorReadUnavailable
		}
		return nil, stageFailure("GRANT_ACTIVATION", err, errStatusUnavailable)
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
			return nil, stageFailure("GRANT_ACTIVATION", err, errStatusUnavailable)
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
		return o.failureLocked()
	}
	if o.idleReadBlocked {
		return errSupervisorReadUnavailable
	}
	return nil
}

// Recover only a failed pre-PATCH read in IDLE or PUBLISHED. No status mutation was attempted.
// Keep the status writer gate across the fresh read and identity check.
func (o *liveObserver) recoverIdleRead(ctx context.Context) error {
	// Preserve the normal nonblocking health check; only an observed
	// recoverable read failure needs to acquire the status writer gate.
	if err := o.healthy(); !errors.Is(err, errSupervisorReadUnavailable) {
		return err
	}
	if err := o.acquire(ctx); err != nil {
		return err
	}
	defer o.release()
	o.mu.Lock()
	blocked, failed, snapshot := o.idleReadBlocked, o.failed, o.snapshot
	failure := o.failureLocked()
	o.mu.Unlock()
	if failed {
		return failure
	}
	if !blocked {
		return nil
	}
	c, err := o.api.fetch(ctx, o.id)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isGETDeadline(err) {
			return errSupervisorReadUnavailable
		}
		return o.fail("STATUS_READ", snapshot.Phase, err, false)
	}
	if c.ID != o.id || !statusIdentity(c, o.p, snapshot) {
		return o.fail("STATUS_IDENTITY", snapshot.Phase, errStatusIdentity, true)
	}
	o.mu.Lock()
	o.idleReadBlocked = false
	o.mu.Unlock()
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

// Fixed observations for status failures that carry no transport code.
var errStatusIdentity = errors.New("IDENTITY_MISMATCH")
var errStatusUnconfirmed = errors.New("UNCONFIRMED")

// Record the stage and status phase of the first failure only. observed
// contributes fixed codes; its text is never retained.
func (o *liveObserver) fail(stage, phase string, observed error, identity bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failed = true
	o.identityFailed = o.identityFailed || identity
	if o.failure == nil {
		c := newHaltCause(stage, phase, observed)
		switch observed {
		case errStatusIdentity, errStatusUnconfirmed:
			c.Reason = observed.Error()
		}
		o.failure = &haltError{cause: c, err: errStatusUnavailable}
	}
	return o.failure
}

// Caller owns the gate. Copy metadata under a short lock before doing I/O.
func (o *liveObserver) sendLocked(ctx context.Context, terminal bool) error {
	o.mu.Lock()
	if o.identityFailed || (o.failed && !terminal) {
		defer o.mu.Unlock()
		return o.failureLocked()
	}
	if o.idleReadBlocked && !terminal {
		o.mu.Unlock()
		return errSupervisorReadUnavailable
	}
	if err := ctx.Err(); err != nil {
		o.mu.Unlock()
		return err
	}
	o.snapshot.HeartbeatAt = nowStamp()
	snapshot, failed := o.snapshot, o.failed
	o.mu.Unlock()
	phase := snapshot.Phase
	body, err := snapshot.body()
	if err != nil {
		return o.fail("STATUS_WRITE", phase, err, true)
	}
	// Recheck the exact bot-owned target before editing.
	previous, err := o.api.fetch(ctx, o.id)
	if err != nil {
		// Terminal telemetry owns a separate deadline. The GET retry
		// may exhaust it before returning, but no PATCH was attempted.
		// A previous unresolved update must still fail closed.
		if o.p.GrantID != "" && terminal && !failed &&
			(isGETDeadline(err) || (errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded))) {
			return errFinalStatusReadUnavailable
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if o.p.GrantID != "" && !terminal && (snapshot.Phase == "IDLE" || snapshot.Phase == "PUBLISHED") && isGETDeadline(err) {
			o.mu.Lock()
			o.idleReadBlocked = true
			o.mu.Unlock()
			return errSupervisorReadUnavailable
		}
		// Pre-update GET: no PATCH was attempted in this call.
		return o.fail("STATUS_READ", phase, err, false)
	}
	if previous.ID != o.id || !statusIdentity(previous, o.p, snapshot) {
		return o.fail("STATUS_IDENTITY", phase, errStatusIdentity, true)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c, patchErr := o.api.patchStatus(ctx, o.id, body)
	if patchErr != nil {
		observed := patchErr
		if transportReason(patchErr) == "" && ctx.Err() != nil {
			observed = ctx.Err()
		}
		if ctx.Err() != nil {
			return o.fail("STATUS_WRITE", phase, observed, false)
		}
		// Lost PATCH response: an exact readback proves this same update.
		// Do not repeat the mutation or accept merely a matching session.
		c, err = o.api.fetch(ctx, o.id)
		if err != nil {
			return o.fail("STATUS_WRITE", phase, observed, false)
		}
		if c.ID != o.id || !statusIdentity(c, o.p, snapshot) {
			return o.fail("STATUS_IDENTITY", phase, errStatusIdentity, true)
		}
		if c.Body != body {
			return o.fail("STATUS_WRITE", phase, errStatusUnconfirmed, false)
		}
	}
	if c.ID != o.id || c.Body != body || !statusIdentity(c, o.p, snapshot) {
		return o.fail("STATUS_IDENTITY", phase, errStatusIdentity, true)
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
		defer o.mu.Unlock()
		return o.failureLocked()
	}
	if o.idleReadBlocked && !terminal {
		o.mu.Unlock()
		return errSupervisorReadUnavailable
	}
	before := o.snapshot
	recent := recentRejections(o.p, j)
	if !reflect.DeepEqual(before.RecentRejections, recent) {
		// The writer gate remains held, but do not hold the metadata
		// mutex across the scanner process. Never publish unscanned IDs.
		projection := before
		projection.Rejected, projection.RecentRejections = len(j.Rejections), recent
		o.mu.Unlock()
		if err := scanRejectionProjection(ctx, o.p, projection); err != nil {
			return o.fail("STATUS_SCAN", phase, err, false)
		}
		o.mu.Lock()
		before = o.snapshot
	}
	items := disclosedWorkItems(o.p, j)
	if !reflect.DeepEqual(before.WorkItems, items) {
		projection := before
		projection.WorkItems = items
		o.mu.Unlock()
		if err := scanWorkItemsProjection(ctx, o.p, projection); err != nil {
			return o.fail("STATUS_SCAN", phase, err, false)
		}
		o.mu.Lock()
		before = o.snapshot
	}
	s := &o.snapshot
	s.RecentRejections = recent
	s.WorkItems = items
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
	unchanged := reflect.DeepEqual(before, *s) && phase != "STARTING"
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
				if err := o.beat(ctx); err != nil && !errors.Is(err, errSupervisorReadUnavailable) {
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
