package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const ghPath = "/usr/local/lib/agent-dev/auth-bin/gh"

var version = "dev"

func decimal(n int64) string { return strconv.FormatInt(n, 10) }

type github struct {
	p     Policy
	stats *transportStats
}

func (g github) call(ctx context.Context, purpose string, input []byte, out any, args ...string) error {
	if len(args) < 3 || args[0] != "--method" || (args[1] != "GET" && args[1] != "POST" && args[1] != "PATCH") {
		return errors.New("unsupported API method")
	}
	method := args[1]
	// Each fixed callsite selects its least-privilege scope explicitly.
	// The auth wrapper rejects incompatible purpose/method combinations.
	return withReadRetry(ctx, method, g.stats, func(parent context.Context) error {
		callCtx, cancel := context.WithTimeout(parent, apiCallBudget)
		defer cancel()
		start := time.Now()
		data, code, err := runCommandExitWithNotice(callCtx, apiCallBudget, 16<<20, g.p.Workspace, dispatcherTransportEnv(purpose), input, ghPath, g.stats.recordRevocation,
			append([]string{"api", "--hostname", "github.com"}, args...)...)
		if err != nil || code != 0 {
			return transportCallFailure(method, err, code, callCtx.Err(), time.Since(start))
		}
		if err := decodeJSON(data, out); err != nil {
			return transportCallFailure(method, nil, 0, nil, time.Since(start))
		}
		return nil
	})
}

func (g github) verify(ctx context.Context) error {
	p := g.p
	if os.Getenv("AGENT_GITHUB_PROFILE") != "dispatcher" ||
		os.Getenv("AGENT_GITHUB_REPOSITORY") != p.Repo ||
		os.Getenv("AGENT_GITHUB_BOT_ID") != decimal(p.Publisher) ||
		!strings.HasSuffix(os.Getenv("AGENT_GITHUB_BOT_LOGIN"), "[bot]") {
		return errors.New("dedicated App session required")
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"} {
		if os.Getenv(k) != "" {
			return errors.New("ambient token denied")
		}
	}
	// Require the scoped-helper contract even for validation-only sessions.
	// Never fall back to an older helper or an unscoped token.
	if p.PRPublication != nil {
		if err := verifyPublicationPermissions(ctx, p); err != nil {
			return err
		}
	} else if err := verifyCommentPermissions(ctx, p); err != nil {
		return err
	}
	var scope struct {
		Count int `json:"total_count"`
		Repos []struct {
			Name string `json:"full_name"`
		} `json:"repositories"`
	}
	if err := g.call(ctx, "metadata-read", nil, &scope, "--method", "GET", "installation/repositories?per_page=100"); err != nil {
		return err
	}
	if scope.Count != 1 || len(scope.Repos) != 1 || scope.Repos[0].Name != p.Repo {
		return errors.New("installation scope mismatch")
	}
	return nil
}

func (g github) comments(ctx context.Context) ([]Comment, error) {
	var pages [][]Comment
	if err := g.call(ctx, "issues-read", nil, &pages, "--method", "GET", "--paginate", "--slurp",
		"repos/"+g.p.Repo+"/issues/"+decimal(g.p.Issue)+"/comments?per_page=100"); err != nil {
		return nil, err
	}
	if pages == nil {
		return nil, errors.New("invalid comment list")
	}
	var all []Comment
	for _, page := range pages {
		all = append(all, page...)
	}
	return all, nil
}

func (g github) fetch(ctx context.Context, id int64) (Comment, error) {
	var c Comment
	err := g.call(ctx, "issues-read", nil, &c, "--method", "GET", "repos/"+g.p.Repo+"/issues/comments/"+decimal(id))
	return c, err
}

func (g github) post(ctx context.Context, body string) (Comment, error) {
	var c Comment
	data, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return c, err
	}
	err = g.call(ctx, "api-comment", data, &c, "--method", "POST", "repos/"+g.p.Repo+"/issues/"+decimal(g.p.Issue)+"/comments", "--input", "-")
	return c, err
}

type remote interface {
	comments(context.Context) ([]Comment, error)
	fetch(context.Context, int64) (Comment, error)
	post(context.Context, string) (Comment, error)
}

func resultTask(c Comment, p Policy) (string, error) {
	if c.User.ID != p.Publisher || !strings.HasPrefix(c.Body, resultMarker) {
		return "", nil
	}
	r, err := parseResultMetadata(c.Body)
	if err != nil || r.Repo != p.Repo || !idRE.MatchString(r.TaskID) ||
		c.ID < 1 || c.IssueURL != issueURL(p) || c.Created == "" || c.Created != c.Updated {
		return "", errors.New("invalid publisher record")
	}
	return r.TaskID, nil
}

func selectTask(comments []Comment, j *Journal, p Policy, head string, now time.Time) (*Task, error) {
	known := map[int64]bool{}
	for _, r := range j.Records {
		known[r.CommentID] = true
	}
	results := map[string]bool{}
	for _, c := range comments {
		id, err := resultTask(c, p)
		if err != nil {
			return nil, err
		}
		if id != "" {
			results[id] = true
		}
	}
	if j.Rejections == nil {
		j.Rejections = map[int64]Rejection{}
	}
	ids := map[string]bool{}
	for _, r := range j.Rejections {
		if r.TaskID != "" {
			if results[r.TaskID] {
				return nil, errors.New("result for rejected task")
			}
			ids[r.TaskID] = true
		}
	}
	var candidates []Task
	for _, c := range comments {
		if r, ok := j.Rejections[c.ID]; ok {
			if digest([]byte(c.Body)) != r.BodySHA || c.User.ID != p.Author || c.Created != c.Updated || c.IssueURL != issueURL(p) {
				// Rejected comments are terminal; never treat edits as new work.
				return nil, errors.New("rejected comment changed")
			}
			continue
		}
		if c.ID <= p.After || c.User.ID != p.Author || !strings.HasPrefix(c.Body, taskMarker) || known[c.ID] {
			continue
		}
		// An API/transport identity inconsistency is not an ordinary invalid task.
		if c.IssueURL != issueURL(p) || c.Created == "" || c.Created != c.Updated {
			return nil, errors.New("invalid task transport")
		}
		t, err := parseTask(c, p, head, now)
		if errors.Is(err, errStopped) {
			return nil, err
		}
		if idRE.MatchString(t.ID) {
			if _, ok := j.Records[t.ID]; ok {
				return nil, errors.New("task identity reused")
			}
			if ids[t.ID] || results[t.ID] {
				return nil, errors.New("duplicate task or existing result without reservation")
			}
			ids[t.ID] = true
		}
		if err != nil {
			reason := "INVALID_TASK"
			if errors.Is(err, errStaleHead) {
				reason = "STALE_HEAD"
			}
			if errors.Is(err, errTaskExpired) {
				reason = "EXPIRED_TASK"
			}
			id := ""
			if idRE.MatchString(t.ID) {
				id = t.ID
			}
			j.Rejections[c.ID] = Rejection{CommentID: c.ID, TaskID: id, BodySHA: digest([]byte(c.Body)), Reason: reason}
			continue
		}
		candidates = append(candidates, t)
	}
	sort.Slice(candidates, func(i, k int) bool {
		if candidates[i].Priority != candidates[k].Priority {
			return candidates[i].Priority > candidates[k].Priority
		}
		return candidates[i].CommentID < candidates[k].CommentID
	})
	if len(candidates) == 0 {
		return nil, nil
	}
	return &candidates[0], nil
}

func matchResult(comments []Comment, r Record, p Policy) (int64, error) {
	var found int64
	for _, c := range comments {
		id, err := resultTask(c, p)
		if err != nil {
			return 0, err
		}
		if id != r.TaskID {
			continue
		}
		if c.Body != r.Body || found != 0 {
			return 0, errors.New("conflicting result")
		}
		found = c.ID
	}
	return found, nil
}

// A cap is bound to the immutable policy and durable reservations, not a
// process-local counter. An unresolved task must be reconciled before exit.
func taskLimitReached(p Policy, j *Journal) bool {
	if p.MaxTasks == 0 || len(j.Records) < p.MaxTasks {
		return false
	}
	for _, r := range j.Records {
		if r.State != "PUBLISHED" {
			return false
		}
	}
	return true
}

func runCycle(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error)) (bool, error) {
	return runObservedCycle(ctx, dir, p, j, api, launch, nil)
}

func runObservedCycle(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error), obs *liveObserver) (worked bool, runErr error) {
	if ctx.Err() != nil || !allowed(dir, p) {
		return false, errStopped
	}
	for _, r := range j.Records {
		switch r.State {
		case "RESERVED", "UNCERTAIN":
			return false, errors.New("unresolved execution; owner review required")
		case "ADVANCING":
			started := time.Now()
			if err := reconcileAdvance(ctx, dir, publicationForRecord(p, j, r), j, r, api); err != nil {
				// Preserve the original mutation diagnostic on read-only reconciliation.
				if r.Failure != nil {
					return false, err
				}
				return false, recordFailure(dir, j, r.TaskID, "PR_ADVANCE", err, ctx.Err(), time.Since(started))
			}
			r = j.Records[r.TaskID]
			fallthrough
		case "READY", "PUBLISHING":
			defer func() {
				notifyTaskFinished(ctx, dir, p, api, j.Records[r.TaskID], runErr)
			}()
			started := time.Now()
			if err := obs.phase(ctx, j, "PUBLISHING", &Task{ID: r.TaskID}, ""); err != nil {
				return false, recordFailure(dir, j, r.TaskID, "PUBLISHING_STATUS", err, ctx.Err(), time.Since(started))
			}
			if err := publish(ctx, dir, j, p, r, api); err != nil {
				return false, err
			}
			return true, obs.phase(ctx, j, "PUBLISHED", &Task{ID: r.TaskID}, "")
		}
	}
	if taskLimitReached(p, j) {
		return false, nil
	}
	all, err := api.comments(ctx)
	if err != nil {
		return false, errPollUnavailable
	}
	if err := verifyPublishedHistory(all, j, p); err != nil {
		return false, err
	}
	pending := pendingCandidates(all, j, p)
	obs.polled(pending)
	// Reconcile every snapshot, but skip Git status/diff on idle polls.
	var head string
	if pending > 0 {
		head, _, err = workspaceState(ctx, p)
		if err != nil {
			return false, err
		}
	}
	before := len(j.Rejections)
	t, err := selectTask(all, j, p, head, time.Now())
	if err != nil {
		return false, err
	}
	// Persist rejections before reserving any executable task, even if none remain.
	if len(j.Rejections) != before {
		if err := writeJournal(dir, j); err != nil {
			return false, err
		}
	}
	if t == nil {
		return false, obs.phase(ctx, j, "IDLE", nil, "")
	}
	if err := obs.healthy(); err != nil {
		return false, err
	}
	c, err := api.fetch(ctx, t.CommentID)
	if err != nil {
		if readRetryable(err) && ctx.Err() == nil {
			return false, errPollUnavailable
		}
		return false, err
	}
	fresh, err := parseTask(c, p, head, time.Now())
	if err != nil || fresh != *t {
		return false, errors.New("task changed before launch")
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return false, errStopped
	}
	// Bootstrap PR discovery is read-only and occurs before reservation.
	// A not-yet-created PR is a normal wait, not an uncertain execution.
	if publicationTask(p, *t) {
		var ready bool
		p, ready, err = admitPublication(ctx, dir, p, j, *t, api)
		if err != nil {
			return false, err
		}
		if !ready {
			return false, obs.phase(ctx, j, "IDLE", nil, "")
		}
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return false, errStopped
	}
	r := Record{TaskID: t.ID, CommentID: t.CommentID, TaskSHA: t.SHA, State: "RESERVED"}
	if err = transition(dir, j, r); err != nil {
		return false, err
	}
	taskDeadlineCtx, cancel := context.WithDeadline(ctx, t.Expires)
	defer cancel()
	defer func() {
		notifyTaskFinished(ctx, dir, p, api, j.Records[t.ID], runErr)
	}()
	notifyTaskReaction(taskDeadlineCtx, dir, p, api, t.CommentID, "eyes")
	taskCtx := taskDeadlineCtx
	workerPolicy := p
	var terminal Terminal
	started := time.Now()
	stage := "PREPARING_STATUS"
	if sessionMode(p) {
		seconds := t.Timeout
		if p.PreparationSeconds > 0 {
			seconds = p.PreparationSeconds
		}
		var cancelBudget context.CancelFunc
		taskCtx, cancelBudget = context.WithTimeout(taskDeadlineCtx, time.Duration(seconds)*time.Second)
		defer cancelBudget()
	}
	err = obs.phase(taskCtx, j, "PREPARING", t, "")
	if err == nil && publicationTask(p, *t) {
		stage = "PR_HEAD"
		err = requirePRHead(taskCtx, p, t.BaseSHA, api)
	}
	if err == nil && sessionMode(p) {
		// Preparation and status transitions share the reserved task budget.
		if len(p.ApprovedBranches) != 0 {
			stage = "BRANCH_ACQUIRE"
			acquirer, ok := api.(branchAcquirer)
			if !ok {
				err = errors.New("branch acquisition unavailable")
			} else {
				err = acquirer.acquireBranch(taskCtx, p, *t)
			}
		}
		if err == nil && taskCtx.Err() == nil && allowed(dir, p) {
			stage = "WORKTREE"
			workerPolicy, err = prepareTaskWorkspace(taskCtx, dir, p, *t)
		} else if err == nil {
			err = errStopped
		}
	}
	if err == nil && taskCtx.Err() == nil && allowed(dir, p) {
		stage = "RUNNING_STATUS"
		err = obs.phase(taskCtx, j, "RUNNING", t, "")
	}
	if err == nil && taskCtx.Err() == nil && allowed(dir, p) {
		notifyTaskReaction(taskDeadlineCtx, dir, p, api, t.CommentID, "rocket")
		if p.PreparationSeconds > 0 {
			// The explicit local preparation budget does not extend absolute
			// task/session expiry. Execution still has its original bound.
			var cancelExecution context.CancelFunc
			taskCtx, cancelExecution = context.WithTimeout(taskDeadlineCtx, time.Duration(t.Timeout)*time.Second)
			defer cancelExecution()
		}
		stage = "EXECUTE"
		if taskCtx.Err() == nil && allowed(dir, p) {
			// Persist launch intent before invoking the adapter. A crash may leave
			// intent without a return; that is never proof of execution or retry authority.
			r.Execution = &ExecutionEvidence{}
			if err := transition(dir, j, r); err != nil {
				return false, err
			}
			if taskCtx.Err() == nil && allowed(dir, p) {
				workerStarted := time.Now()
				terminal, err = launch(taskCtx, workerPolicy, *t)
				wall := time.Since(workerStarted).Milliseconds()
				r.Execution = &ExecutionEvidence{WallMS: &wall, ExitCode: terminal.CommandExit}
			} else {
				err = errStopped
			}
		} else {
			err = errStopped
		}
	} else if err == nil {
		err = errStopped
	}
	taskErr := taskCtx.Err()
	now := time.Now()
	active := allowed(dir, p)
	expired := !now.Before(t.Expires) || !now.Before(p.Expires)
	if err != nil || taskErr != nil || ctx.Err() != nil || !active || expired {
		r.State = "UNCERTAIN"
		r.Outcome = "EXECUTION_UNCERTAIN"
		// Observe the durable stop/expiry condition even if the asynchronous
		// watcher has not cancelled the worker context yet.
		cause := taskErr
		if expired {
			cause = context.DeadlineExceeded
		} else if !active || ctx.Err() != nil {
			cause = context.Canceled
		}
		r.Failure = classifyTaskFailure(stage, err, cause, time.Since(started))
		// A denial is useful diagnostic evidence, not proof of no side effects.
		if errors.Is(err, errPermissionDenied) {
			r.Outcome = "PERMISSION_DENIED"
		}
		if e := transition(dir, j, r); e != nil {
			return false, e
		}
		if r.Outcome == "PERMISSION_DENIED" {
			return false, errors.New("permission denied; execution uncertain; owner review required")
		}
		return false, errors.New("execution uncertain; owner review required")
	}
	outcome := "GOAL_CLI_OK"
	if terminal.CommandExit != nil {
		outcome = "COMMAND_EXITED"
	} else if terminal.Candidate != nil {
		outcome = "DEVELOPMENT_NO_CHANGE"
		if terminal.Candidate.SHA != "" {
			outcome = "DEVELOPMENT_READY"
		}
	}
	selection, err := resolveProfile(p, t.Profile)
	if err != nil {
		return false, err
	}
	m := resultMetadata{Version: 3, Repo: p.Repo, TaskID: t.ID, CommentID: t.CommentID,
		Language: p.CollaborationLanguage, Agent: selection.engine(), RequestedModel: selection.Model, RequestedEffort: selection.Effort,
		TaskSHA: t.SHA, Profile: t.Profile, State: "COMPLETED", Outcome: outcome, NumTurns: terminal.Turns,
		ResultSHA: digest([]byte(terminal.Result)), BaseSHA: t.BaseSHA, PolicySHA: j.PolicySHA,
		Branch: t.Branch, ExitCode: terminal.CommandExit, Candidate: terminal.Candidate}
	if publicationTask(p, *t) && terminal.Candidate != nil && terminal.Candidate.SHA != "" {
		r.Advance = &PRAdvance{PR: p.PRPublication.PR, Branch: p.PRPublication.Branch,
			OldSHA: t.BaseSHA, NewSHA: terminal.Candidate.SHA}
		m.Advance = r.Advance
	}
	body, err := m.body(p.Issue, p.PublishText, terminal.Result)
	if err != nil {
		return false, err
	}
	r.State = "READY"
	r.Outcome = outcome
	r.Result = terminal.Result
	r.Body = body
	// Scan the exact outbound body and, if a push is bound to this task, the
	// exact candidate commit delta before ANY remote mutation (push or POST).
	// A block is durable, retains only fixed evidence and is never replayed.
	scanStarted := time.Now()
	if scanErr := scanOutbound(taskCtx, p, *t, r, terminal.Candidate); scanErr != nil {
		r.State, r.Outcome, r.Result, r.Body, r.Advance = "UNCERTAIN", "SECRET_SCAN_BLOCKED", "", "", nil
		r.Failure = classifyTaskFailure("SECRET_SCAN", scanErr, taskCtx.Err(), time.Since(scanStarted))
		if e := transition(dir, j, r); e != nil {
			return false, e
		}
		return false, errors.New("secret scan blocked publication; owner review required")
	}
	if r.Advance != nil {
		started := time.Now()
		if err := beginAdvance(taskCtx, dir, p, j, r, *t, *terminal.Candidate, api); err != nil {
			// Only a durable advance intent is eligible for publication diagnostics.
			if current := j.Records[r.TaskID]; current.State == "ADVANCING" {
				return false, recordFailure(dir, j, r.TaskID, "PR_ADVANCE", err, taskCtx.Err(), time.Since(started))
			}
			return false, err
		}
		r = j.Records[r.TaskID]
	} else if err = transition(dir, j, r); err != nil {
		return false, err
	}
	cancel()
	publicationStarted := time.Now()
	if err := obs.phase(ctx, j, "PUBLISHING", t, ""); err != nil {
		return false, recordFailure(dir, j, r.TaskID, "PUBLISHING_STATUS", err, ctx.Err(), time.Since(publicationStarted))
	}
	if err := publish(ctx, dir, j, p, r, api); err != nil {
		return false, err
	}
	return true, obs.phase(ctx, j, "PUBLISHED", t, "")
}

func run(dir string, wait time.Duration) error {
	return runWithHandshake(dir, wait, nil)
}

func runWithHandshake(dir string, wait time.Duration, handshake *startupHandshake) error {
	return runWithContainerLock(dir, wait, handshake, lockDispatcher)
}

// Production entry points always use lockDispatcher. Tests use a private
// lock directory through this internal seam, without weakening exclusion.
func runWithContainerLock(dir string, wait time.Duration, handshake *startupHandshake, acquireLock func() (*os.File, error)) (runErr error) {
	containerLock, err := acquireLock()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if !allowed(dir, p) {
		return errStopped
	}
	// Keep signal handling active until terminal lifecycle metadata is saved.
	// The launcher may signal the child while aborting failed readiness.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithDeadline(ctx, p.Expires)
	defer cancel()
	stats := &transportStats{}
	finalStatus := "NOT_ATTEMPTED"
	if handshake != nil {
		if err := checkDetachedSession(dir, p, j, wait); err != nil {
			return err
		}
		handshake.startedAt = time.Now().UTC()
		lifecycle := daemonLifecycle{PolicySHA: j.PolicySHA, Phase: "STARTING", StartedAt: handshake.startedAt}
		if err := saveLifecycle(dir, lifecycle); err != nil {
			return err
		}
		// A failed preflight must save its terminal phase before closing
		// readiness: EOF can cause the launcher to signal this process.
		defer handshake.close()
		defer func() {
			lifecycle.Phase = "EXITED"
			if runErr != nil {
				lifecycle.Phase = "HALTED"
			}
			lifecycle.EndedAt = time.Now().UTC()
			lifecycle.Transport = stats.snapshot()
			lifecycle.FinalStatus = finalStatus
			lifecycle.DispatcherResources = dispatcherResources()
			if err := saveLifecycle(dir, lifecycle); err != nil && runErr == nil {
				runErr = err
			}
		}()
	}
	if taskLimitReached(p, j) {
		fmt.Println("TASK_LIMIT_REACHED")
		return nil
	}
	if handshake != nil {
		// EOF on the launcher acknowledgement pipe cancels owned preflight
		// commands even if readiness has not yet been sent.
		handshake.watch(ctx, cancel)
	}
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !allowed(dir, p) {
					cancel()
					return
				}
			}
		}
	}()
	if err = scannerPreflight(ctx, p); err != nil {
		return err
	}
	api := github{p: p, stats: stats}
	if err = api.verify(ctx); err != nil {
		return err
	}
	obs, err := openLiveObserver(ctx, dir, p, j, api)
	if err != nil {
		return err
	}
	if obs != nil {
		stopHeartbeat := obs.heartbeat(ctx)
		defer func() {
			stopHeartbeat()
			if err := obs.finish(j, runErr, taskLimitReached(p, j)); err != nil {
				finalStatus = "FAILED"
				if runErr == nil {
					runErr = err
				}
			} else {
				finalStatus = "CONFIRMED"
			}
		}()
	}
	if !p.LiveStatus {
		finalStatus = "DISABLED"
	}
	if handshake != nil {
		// Live status initialization is part of readiness, not work admission.
		if err := handshake.confirm(ctx); err != nil {
			return err
		}
		if !allowed(dir, p) || ctx.Err() != nil {
			return errStopped
		}
		if err := saveLifecycle(dir, daemonLifecycle{PolicySHA: j.PolicySHA, Phase: "ACTIVE", StartedAt: handshake.startedAt}); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(wait)
	idle, failures := 0, 0
	for {
		if err := obs.healthy(); err != nil {
			return err
		}
		worked, err := runObservedCycle(ctx, dir, p, j, api, execute, obs)
		if errors.Is(err, errPollUnavailable) && wait > 0 && ctx.Err() == nil && time.Now().Before(deadline) {
			failures++
			if failures >= 3 {
				return err
			}
			if err := pausePoll(ctx, deadline, pollDelay(failures-1, rand.IntN(6))); err != nil {
				return err
			}
			if !time.Now().Before(deadline) {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		failures = 0
		if taskLimitReached(p, j) {
			fmt.Println("TASK_LIMIT_REACHED")
			return nil
		}
		if wait == 0 || !time.Now().Before(deadline) {
			if !worked {
				fmt.Println("NO_APPROVED_TASK")
			}
			return nil
		}
		if worked {
			idle = 0
			continue
		}
		if err := pausePoll(ctx, deadline, pollDelay(idle, rand.IntN(6))); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		idle = min(idle+1, 2)
	}
}

func readPolicyFile(path string) (Policy, error) {
	var p Policy
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 65536 {
		return p, errors.New("invalid policy file")
	}
	if err = decodeStrict(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

// Explicit foreground launch using the existing repository-scoped App wrapper.
// The wrapper still performs all credential and repository checks.
func start(dir string, wait time.Duration) error {
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if !allowed(dir, p) {
		return errStopped
	}
	if taskLimitReached(p, j) {
		fmt.Println("TASK_LIMIT_REACHED")
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Chdir(p.Workspace); err != nil {
		return err
	}
	wrapper := "/usr/local/bin/agent-github-auth"
	return syscall.Exec(wrapper, []string{wrapper, "dispatcher", "--", executable,
		"run", "--state", dir, "--wait", wait.String()}, os.Environ())
}

func policyExample(profile string) (Policy, error) {
	p := Policy{Version: 2, Repo: "OWNER/REPO", Issue: 1, Author: 1, Publisher: 2,
		After: 1, Workspace: "/absolute/worktree", Claude: "/absolute/claude",
		ClaudeConfigDir: "/absolute/private-claude-config",
		Expires:         time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Profile: profile, MaxTasks: 1, CollaborationLanguage: "en"}
	switch profile {
	case "goal-readonly":
	case "command":
		p.Profile = ""
		p.Claude, p.ClaudeConfigDir = "", ""
		p.StateStorage = "volatile"
		p.ApprovedHeads = []string{strings.Repeat("0", 40)}
		p.Profiles = map[string]ExecutionProfile{
			"check": {Mode: "command", MaxSeconds: 900, Argv: []string{"/absolute/validation-command"}},
		}
	case "catalog":
		p.Profile = ""
		p.ApprovedBranches = []string{"main"}
		p.MaxTasks = 4
		p.LiveStatus = true
		p.Profiles = map[string]ExecutionProfile{
			"inspect": {Mode: "goal-readonly"},
			"check":   {Mode: "command", MaxSeconds: 900, Argv: []string{"/absolute/validation-command"}},
		}
	case "goal-validation":
		p.MaxSeconds = 900
		p.ValidationCommands = []string{"git status --short"}
	default:
		return p, errors.New("unknown profile")
	}
	// Intentionally expired placeholders: edit before validation or init.
	return p, nil
}

func cli(args []string) error {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Println("agent-dispatcher " + version)
		return nil
	}
	if len(args) == 0 {
		return errors.New("usage: agent-dispatcher policy-example PROFILE | check-policy|init|start|run|status|inspect|stop|reconcile --state ABS")
	}
	if args[0] == "policy-example" {
		if len(args) != 2 {
			return errors.New("usage: agent-dispatcher policy-example goal-readonly|goal-validation|command|catalog")
		}
		p, err := policyExample(args[1])
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(p)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("state", "", "absolute private state directory")
	policy := fs.String("policy", "", "local policy JSON (check-policy or init)")
	wait := fs.Duration("wait", 0, "bounded queue polling window, max 24h (start or run)")
	detach := fs.Bool("detach", false, "explicit detached start of bounded worktree session")
	child := fs.Bool("detached-child", false, "internal startup handshake")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 || *wait < 0 || *wait > 24*time.Hour {
		return errors.New("invalid arguments")
	}
	if (*detach && args[0] != "start") || (*child && args[0] != "run") {
		return errors.New("unexpected lifecycle arguments")
	}
	switch args[0] {
	case "init", "check-policy":
		if *policy == "" || *wait != 0 {
			return errors.New("local policy required")
		}
		p, err := readPolicyFile(*policy)
		if err != nil {
			return err
		}
		if args[0] == "check-policy" {
			if err := checkPolicy(*dir, p); err != nil {
				return err
			}
			if err := scannerPreflight(context.Background(), p); err != nil {
				return err
			}
			fmt.Println("POLICY_VALID")
			return nil
		}
		return initState(*dir, p)
	case "start":
		if *policy != "" {
			return errors.New("policy fixed at initialization")
		}
		if *detach {
			return startDetached(*dir, *wait)
		}
		return start(*dir, *wait)
	case "run":
		if *policy != "" {
			return errors.New("policy fixed at initialization")
		}
		if *child {
			handshake, err := inheritedHandshake()
			if err != nil {
				return err
			}
			defer handshake.close()
			return runWithHandshake(*dir, *wait, handshake)
		}
		return run(*dir, *wait)
	case "reconcile":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		return reconcileOnly(*dir)
	case "stop":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		return stopState(*dir)
	case "inspect":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		p, j, err := loadState(*dir)
		if err != nil {
			return err
		}
		lockStatus := "locked_or_unavailable"
		if lock, err := lockState(*dir); err == nil {
			lockStatus = "idle"
			lock.Close()
		}
		lifecycle, err := readLifecycle(*dir, j.PolicySHA)
		if err != nil {
			return err
		}
		counts := map[string]int{}
		for _, record := range j.Records {
			counts[record.State]++
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"repo": p.Repo, "issue": p.Issue, "workspace": p.Workspace,
			"profile": displayedProfile(p), "expires_at": p.Expires, "publish_text": p.PublishText,
			"policy_sha256": j.PolicySHA, "max_tasks": p.MaxTasks, "records": counts,
			"lock": lockStatus, "policy_active": allowed(*dir, p), "last_detached_lifecycle": lifecycle,
			"container_lock": inspectContainerLock(), "state_storage": declaredStorage(p),
			"state_persistence_verified": false, "execution_evidence": summarizeExecution(j),
			"remaining_worker_processes": nil,
			"pr_publication":             p.PRPublication, "bound_pr": j.BoundPR, "preparation_seconds": p.PreparationSeconds, "task_limit_reached": taskLimitReached(p, j), "approved_heads": p.ApprovedHeads, "approved_branches": p.ApprovedBranches, "profile_names": profileNames(p), "live_status": j.Status, "collaboration_language": effectiveLanguage(p.CollaborationLanguage),
		})
	case "status":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		_, j, err := loadState(*dir)
		if err != nil {
			return err
		}
		// Never dump model text or task content from status.
		for id, r := range j.Records {
			r.Body = ""
			r.Result = ""
			j.Records[id] = r
		}
		return json.NewEncoder(os.Stdout).Encode(j)
	default:
		return errors.New("unknown command")
	}
}

func main() {
	syscall.Umask(0077)
	if err := cli(os.Args[1:]); err != nil {
		// Do not echo remote data or command output.
		fmt.Fprintln(os.Stderr, "DISPATCHER_HALTED:", err)
		os.Exit(1)
	}
}
