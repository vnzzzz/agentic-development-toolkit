package main

import (
	"context"
	"errors"
	"maps"
	"time"
)

func runCycle(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error)) (bool, error) {
	return runObservedCycle(ctx, dir, p, j, api, launch, nil)
}

func runObservedCycle(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error), obs *liveObserver) (bool, error) {
	return runCycleWithHistory(ctx, dir, p, j, api, launch, obs, nil)
}

// Ordinary grant retirement must not turn a canceled pre-reservation read
// into a supervisor-wide transport failure. Integrity and durable-write
// errors are not passed through this helper.
func admissionReadError(ctx context.Context, dir string, p Policy, err error) error {
	if err != nil && p.GrantID != "" && (ctx.Err() != nil || !allowed(dir, p)) {
		return errStopped
	}
	return err
}

func runCycleWithHistory(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error), obs *liveObserver, prior *replayHistory) (worked bool, runErr error) {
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
		if p.GrantID != "" {
			if isGETDeadline(err) {
				return false, admissionReadError(ctx, dir, p, errSupervisorReadUnavailable)
			}
			if !readRetryable(err) {
				return false, admissionReadError(ctx, dir, p, stageFailure("POLL", err, err))
			}
		}
		return false, admissionReadError(ctx, dir, p, stageFailure("POLL", err, errPollUnavailable))
	}
	if err := verifyPublishedHistory(all, j, p); err != nil {
		return false, err
	}
	// A successful list after a transport outage must also contain the
	// existing bound status, not merely the immutable task/result history.
	if p.GrantID != "" && obs != nil {
		if _, err := findStatus(all, p, j.Status, initialStatusSnapshot(p, j)); err != nil {
			return false, err
		}
	}
	pending := pendingCandidates(all, j, p)
	obs.polled(pending)
	// Reconcile every snapshot, but skip Git status/diff on idle polls.
	var head string
	if pending > 0 {
		head, _, err = workspaceState(ctx, p)
		if err != nil {
			return false, admissionReadError(ctx, dir, p, stageFailure("WORKSPACE", err, err))
		}
	}
	if p.GrantID != "" && (ctx.Err() != nil || !allowed(dir, p)) {
		return false, errStopped
	}
	// Selection may encounter an integrity conflict after adding a
	// rejection to memory. Final telemetry must never expose tentative
	// entries when the selection or durable journal write fails.
	retainedRejections := maps.Clone(j.Rejections)
	before := len(retainedRejections)
	tasks, err := selectTasksWithHistory(all, j, p, head, time.Now(), prior)
	if err != nil {
		j.Rejections = retainedRejections
		return false, err
	}
	// Persist rejections before reserving any executable task, even if none remain.
	if len(j.Rejections) != before {
		if err := writeJournal(dir, j); err != nil {
			j.Rejections = retainedRejections
			return false, err
		}
		// Publish a batch of newly rejected instructions before any
		// reservation so a disclosure scan failure cannot create an
		// uncertain reservation for an otherwise valid instruction.
		if len(tasks) != 0 && p.PublishScope {
			if err := obs.phase(ctx, j, "IDLE", nil, ""); err != nil {
				return false, admissionReadError(ctx, dir, p, err)
			}
		}
	}
	waiting := map[string]bool{}
	for i := range tasks {
		t := &tasks[i]
		if waiting[t.Branch] && publicationTask(p, *t) {
			continue
		}
		effective, ready, err := prepareAdmittedTask(ctx, dir, p, j, api, obs, head, t)
		if p.DynamicWorkItems != nil && errors.Is(err, errDynamicStartStale) {
			// prepareAdmittedTask has re-fetched and verified this exact
			// comment. No worker reservation or mutation has occurred.
			if ctx.Err() != nil || !allowed(dir, p) {
				return false, errStopped
			}
			if _, exists := j.Records[t.ID]; exists {
				return false, errors.New("cannot reject reserved dynamic task")
			}
			if _, exists := j.Rejections[t.CommentID]; exists {
				return false, errors.New("cannot replace durable rejection")
			}
			retained := maps.Clone(j.Rejections)
			if j.Rejections == nil {
				j.Rejections = map[int64]Rejection{}
			}
			j.Rejections[t.CommentID] = Rejection{CommentID: t.CommentID, TaskID: t.ID, BodySHA: t.SHA,
				Reason: rejectionReason(err, p.PublishScope)}
			if err := writeJournal(dir, j); err != nil {
				j.Rejections = retained
				return false, err
			}
			if p.PublishScope {
				if err := obs.phase(ctx, j, "IDLE", nil, ""); err != nil {
					return false, admissionReadError(ctx, dir, p, err)
				}
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if !ready {
			if p.PRPublications == nil && p.DynamicWorkItems == nil {
				break
			}
			waiting[t.Branch] = true
			continue
		}
		return runAdmittedTask(ctx, dir, effective, j, api, launch, obs, t)
	}
	return false, admissionReadError(ctx, dir, p, obs.phase(ctx, j, "IDLE", nil, ""))
}

// Publication admission only reads GitHub before any reservation, so a failed
// GET gets the same bounded retry as the queue poll. Everything else blocks.
func admissionFailure(ctx context.Context, dir string, p Policy, err error) error {
	var f *transportFailure
	if errors.As(err, &f) && f.Method == "GET" {
		if p.GrantID != "" && isGETDeadline(err) {
			return admissionReadError(ctx, dir, p, errSupervisorReadUnavailable)
		}
		if readRetryable(err) && ctx.Err() == nil {
			return admissionReadError(ctx, dir, p, stageFailure("ADMISSION", err, errPollUnavailable))
		}
	}
	return stageFailure("ADMISSION", err, err)
}

// A normal PR-creation wait or a confirmed pre-reservation dynamic
// start mismatch permits another candidate. Identity, read and mutation
// errors remain blocking.
func prepareAdmittedTask(ctx context.Context, dir string, p Policy, j *Journal, api remote, obs *liveObserver, head string, t *Task) (Policy, bool, error) {
	if err := obs.healthy(); err != nil {
		return p, false, err
	}
	c, err := api.fetch(ctx, t.CommentID)
	if err != nil {
		if p.GrantID != "" && isGETDeadline(err) {
			return p, false, admissionReadError(ctx, dir, p, errSupervisorReadUnavailable)
		}
		if readRetryable(err) && ctx.Err() == nil {
			return p, false, admissionReadError(ctx, dir, p, stageFailure("TASK_FETCH", err, errPollUnavailable))
		}
		return p, false, admissionReadError(ctx, dir, p, stageFailure("TASK_FETCH", err, err))
	}
	fresh, err := parseTask(c, p, head, time.Now())
	if p.GrantID != "" && errors.Is(err, errStopped) {
		return p, false, errStopped
	}
	if err != nil || fresh != *t {
		return p, false, errors.New("task changed before launch")
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return p, false, errStopped
	}
	// Bootstrap PR discovery is read-only and occurs before reservation.
	// A not-yet-created PR is a normal wait, not an uncertain execution.
	if publicationTask(p, *t) {
		original := p
		var ready bool
		p, ready, err = admitPublication(ctx, dir, p, j, *t, api)
		if err != nil {
			return p, false, admissionFailure(ctx, dir, original, err)
		}
		if original.DynamicWorkItems != nil && original.PublishScope {
			// Registration and PR binding are durable. Scan and disclose
			// their projection before reserving a worker.
			if err := obs.phase(ctx, j, "IDLE", nil, ""); err != nil {
				return p, false, admissionReadError(ctx, dir, original, err)
			}
		}
		if !ready {
			return p, false, nil
		}
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return p, false, errStopped
	}
	if t.ArtifactTaskID != "" {
		data, err := readArtifactInput(dir, p, j, *t)
		if err != nil {
			// A previously published artifact is missing or altered. Do not
			// reserve or launch, and do not silently regenerate it.
			return p, false, err
		}
		t.artifactStdin, t.artifactReady = string(data), true
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return p, false, errStopped
	}
	return p, true, nil
}

func taskDenial(terminal Terminal, t Task) *PermissionDenial {
	if terminal.denial == nil {
		return nil
	}
	evidence := *terminal.denial
	evidence.BaseSHA = t.BaseSHA
	return &evidence
}

// Reservation and all subsequent execution/publication share one scope for
// deadline cancellation, terminal notification and durable failure evidence.
func runAdmittedTask(ctx context.Context, dir string, p Policy, j *Journal, api remote, launch func(context.Context, Policy, Task) (Terminal, error), obs *liveObserver, t *Task) (worked bool, runErr error) {
	r := Record{TaskID: t.ID, CommentID: t.CommentID, TaskSHA: t.SHA, State: "RESERVED"}
	if err := transition(dir, j, r); err != nil {
		return false, err
	}
	taskDeadlineCtx, cancel := context.WithDeadline(ctx, taskDeadline(p, *t))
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
		seconds := preparationBudget(p, *t)
		var cancelBudget context.CancelFunc
		taskCtx, cancelBudget = context.WithTimeout(taskDeadlineCtx, time.Duration(seconds)*time.Second)
		defer cancelBudget()
	}
	err := obs.phase(taskCtx, j, "PREPARING", t, "")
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
		stage = "ARTIFACT_PREPARE"
		err = prepareFileArtifactIO(taskCtx, dir, p, t)
	}
	if err == nil && taskCtx.Err() == nil && allowed(dir, p) {
		stage = "RUNNING_STATUS"
		err = obs.phase(taskCtx, j, "RUNNING", t, "")
	}
	if err == nil && taskCtx.Err() == nil && allowed(dir, p) {
		reactionCtx := taskDeadlineCtx
		if grantLifetimeBudget(p) {
			reactionCtx = taskCtx
		}
		notifyTaskReaction(reactionCtx, dir, p, api, t.CommentID, "rocket")
		if grantLifetimeBudget(p) && taskCtx.Err() == nil {
			var cancelExecution context.CancelFunc
			taskCtx, cancelExecution = executionContext(taskDeadlineCtx, t.Timeout)
			defer cancelExecution()
		} else if !grantLifetimeBudget(p) && p.PreparationSeconds > 0 {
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
		r.PermissionDenial = taskDenial(terminal, *t)
		// A denial is useful diagnostic evidence, not proof of no side effects.
		if errors.Is(err, errPermissionDenied) {
			r.Outcome = "PERMISSION_DENIED"
			var denied *permissionDenialError
			if errors.As(err, &denied) {
				evidence := denied.evidence
				evidence.BaseSHA = t.BaseSHA
				r.PermissionDenial = &evidence
			}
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
		if v := terminal.verification; v != nil && v.State != verifyPassed {
			outcome = "DEVELOPMENT_VERIFICATION_FAILED"
		}
	}
	r.PermissionDenial = taskDenial(terminal, *t)
	// Grant-lifetime mode separates outbound scanning and advance from the
	// worker budget, without extending the absolute authorization deadline.
	if grantLifetimeBudget(p) {
		var cancelOutbound context.CancelFunc
		taskCtx, cancelOutbound = context.WithTimeout(taskDeadlineCtx, outboundBudget)
		defer cancelOutbound()
	}
	selection, err := resolveProfile(p, t.Profile)
	if err != nil {
		return false, err
	}
	m := resultMetadata{Version: 3, Repo: p.Repo, TaskID: t.ID, CommentID: t.CommentID,
		Language: p.CollaborationLanguage, Agent: selection.engine(), RequestedModel: selection.Model, RequestedEffort: selection.Effort,
		TaskSHA: t.SHA, Profile: t.Profile, CommandVariant: t.CommandVariant, State: "COMPLETED", Outcome: outcome, NumTurns: terminal.Turns,
		ResultSHA: digest([]byte(terminal.Result)), BaseSHA: t.BaseSHA, PolicySHA: j.PolicySHA,
		Branch: t.Branch, ExitCode: terminal.CommandExit, Candidate: terminal.Candidate, CommandDiagnostic: terminal.commandDiagnostic,
		Verification: terminal.verification, PermissionDenial: r.PermissionDenial}
	if t.ArtifactTaskID != "" {
		m.ArtifactInput = &artifactReference{TaskID: t.ArtifactTaskID, SHA256: t.ArtifactSHA}
	}
	if artifactOutputLimit(selection) > 0 && terminal.CommandExit != nil && *terminal.CommandExit == 0 {
		artifactStarted := time.Now()
		if selection.FileArtifactMaxBytes > 0 {
			m.FileArtifact, err = retainFileArtifact(taskCtx, dir, p, *t, selection, terminal)
		} else {
			m.StdoutArtifact, err = storeStdoutArtifact(taskCtx, dir, p, *t, selection, terminal)
		}
		if err != nil {
			r.State, r.Outcome = "UNCERTAIN", "EXECUTION_UNCERTAIN"
			r.Failure = classifyTaskFailure("ARTIFACT_STORE", err, taskCtx.Err(), time.Since(artifactStarted))
			if e := transition(dir, j, r); e != nil {
				return false, e
			}
			return false, errors.New("artifact retention failed; owner review required")
		}
	}
	// An unverified candidate stays local; only its result is published.
	if publicationTask(p, *t) && outcome == "DEVELOPMENT_READY" {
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
