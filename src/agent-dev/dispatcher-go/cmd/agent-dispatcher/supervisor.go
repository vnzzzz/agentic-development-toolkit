package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func supervisorStopped(root string) bool {
	_, err := os.Lstat(filepath.Join(root, "STOP"))
	return !errors.Is(err, os.ErrNotExist)
}

func supervisorIdentity(i grantInventory) error {
	if os.Getenv("AGENT_GITHUB_PROFILE") != "dispatcher" ||
		os.Getenv("AGENT_GITHUB_REPOSITORY") != i.Repo ||
		os.Getenv("AGENT_GITHUB_BOT_ID") != decimal(i.Publisher) ||
		!strings.HasSuffix(os.Getenv("AGENT_GITHUB_BOT_LOGIN"), "[bot]") {
		return errors.New("dedicated App session required")
	}
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"} {
		if os.Getenv(k) != "" {
			return errors.New("ambient token denied")
		}
	}
	return nil
}

func supervisorReady(root string, i grantInventory, grants []retainedGrant) error {
	if len(grants) == 0 || supervisorStopped(root) {
		return errors.New("supervisor not initialized or stopped")
	}
	if _, err := grantHistory(grants, ""); err != nil {
		return err
	}
	lifecycle, err := readLifecycle(root, i.Identity)
	if err != nil {
		return err
	}
	if lifecycle != nil && lifecycle.Phase != "EXITED" {
		return errors.New("previous supervisor lifecycle not clean; owner recovery required")
	}
	return nil
}

func startSupervisor(root string, detach bool) error {
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return err
	}
	lock, err := lockState(root)
	if errors.Is(err, errDispatcherLocked) {
		lifecycle, readErr := readLifecycle(root, i.Identity)
		if readErr == nil && lifecycle != nil && lifecycle.Phase == "ACTIVE" && !supervisorStopped(root) {
			fmt.Println("SUPERVISOR_ALREADY_LOCKED; inspect status; no new process started")
			return nil
		}
	}
	if err != nil {
		return err
	}
	if err := supervisorReady(root, i, grants); err != nil {
		lock.Close()
		return err
	}
	lock.Close()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	wrapper := "/usr/local/bin/agent-github-auth"
	args := []string{"dispatcher", "--", executable, "supervisor-run", "--state", root}
	// authorize already runs within the dedicated App session. Avoid
	// wrapping it again and accumulating inherited Git configuration.
	if os.Getenv("AGENT_GITHUB_PROFILE") != "" {
		if err := supervisorIdentity(i); err != nil {
			return err
		}
		wrapper = executable
		args = []string{"supervisor-run", "--state", root}
	}
	if detach {
		cmd := exec.Command(wrapper, append(args, "--detached-child")...)
		cmd.Dir = i.Workspace
		if err := launchDetached(cmd, startupLimit); err != nil {
			return err
		}
		fmt.Println("SUPERVISOR_START_ACCEPTED; inspect grants for readiness")
		return nil
	}
	if err := os.Chdir(i.Workspace); err != nil {
		return err
	}
	return syscall.Exec(wrapper, append([]string{wrapper}, args...), os.Environ())
}

// Cancellation of a grant does not cancel the supervisor. Both the root
// and grant latches are also checked synchronously at mutation boundaries.
func watchGate(ctx context.Context, cancel context.CancelFunc, open func() bool) {
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			if !open() {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

type activeGrant struct {
	ctx           context.Context
	cancel        context.CancelFunc
	api           github
	observer      *liveObserver
	stopHeartbeat func()
	journal       *Journal
}

func (g *activeGrant) close(err error, complete bool) error {
	g.cancel()
	if g.stopHeartbeat != nil {
		g.stopHeartbeat()
	}
	return g.observer.finish(g.journal, err, complete)
}

type supervisorCycle func(context.Context, retainedGrant, *replayHistory) (bool, error)

// Issue a due automatic grant, else run one pass. Issuance is local, counts as
// work so the next iteration reloads the inventory, and does nothing unless the
// Owner enabled it.
func supervisorStep(ctx context.Context, root string, cache *grantCache, grants []retainedGrant, next *int, cycle supervisorCycle) (bool, bool, error) {
	if ctx.Err() == nil {
		issued, err := replenishGrants(root, cache)
		if err != nil {
			return false, false, stageReason("INVENTORY", "FAILED", err)
		}
		if issued != "" {
			return true, true, nil
		}
	}
	return supervisorPass(ctx, grants, next, cycle)
}

// A pass may examine several authorized routes, but only one task can be
// reserved/executed. Reload the inventory before the next task; no stale
// per-grant replay cache is authority.
func supervisorPass(ctx context.Context, grants []retainedGrant, next *int, cycle supervisorCycle) (bool, bool, error) {
	if _, err := grantHistory(grants, ""); err != nil {
		return false, false, stageReason("HISTORY", "BLOCKED", err)
	}
	active := false
	for n := 0; n < len(grants); n++ {
		k := (*next + n) % len(grants)
		g := grants[k]
		if ctx.Err() != nil {
			return false, active, errStopped
		}
		if !allowed(g.Dir, g.Policy) || taskLimitReached(g.Policy, g.Journal) {
			continue
		}
		active = true
		prior, err := grantHistory(grants, g.Policy.GrantID)
		if err != nil {
			return false, active, stageReason("HISTORY", "BLOCKED", err)
		}
		worked, err := cycle(ctx, g, prior)
		if err != nil {
			if errors.Is(err, errStopped) && !allowed(g.Dir, g.Policy) {
				// A pre-reservation expiry/revocation is ordinary retirement.
				// An uncertain effect or status intent still blocks all routes.
				if _, historyErr := grantHistory(grants, ""); historyErr != nil {
					return false, active, stageReason("HISTORY", "BLOCKED", historyErr)
				}
				continue
			}
			return false, active, err
		}
		if worked {
			*next = (k + 1) % len(grants)
			return true, active, nil
		}
	}
	return false, active, nil
}

// The Supervisor's inventory read before each pass. It never waits for the
// lock: the caller retries, so STOP is noticed between attempts. A grant seen
// expired is sealed here, which also makes it reusable from the cache.
func pollInventory(root string, cache *grantCache, now time.Time) (grantInventory, []retainedGrant, error) {
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		return grantInventory{}, nil, err
	}
	defer lock.Close()
	i, grants, err := readInventoryWith(root, cache)
	if err == nil {
		err = sealExpired(grants, now)
	}
	return i, grants, err
}

// The closing history check. Another command keeping the inventory lock must
// not turn a clean stop into a halt; the caller's root lock already excludes
// every other writer of journals, so reading without the lock is sound.
func finalInventory(root string, cache *grantCache) (grantInventory, []retainedGrant, error) {
	i, grants, err := snapshotInventoryWith(root, cache)
	if errors.Is(err, errDispatcherLocked) {
		return requireIntact(scanInventory(root, cache, false))
	}
	return i, grants, err
}

func runSupervisor(root string, handshake *startupHandshake) (runErr error) {
	containerLock, err := lockDispatcher()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	// Starts empty, so every start verifies all retained grants in full.
	cache := newGrantCache()
	i, grants, err := snapshotInventoryWith(root, cache)
	if err != nil {
		return err
	}
	if err := supervisorReady(root, i, grants); err != nil {
		return err
	}
	if err := supervisorIdentity(i); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchGate(ctx, cancel, func() bool { return !supervisorStopped(root) })
	stats := &transportStats{}
	lifecycle := daemonLifecycle{PolicySHA: i.Identity, Phase: "STARTING", StartedAt: time.Now().UTC()}
	if err := saveLifecycle(root, lifecycle); err != nil {
		return err
	}
	if handshake != nil {
		defer handshake.close()
		handshake.watch(ctx, cancel)
	}
	defer func() {
		// Runs after grant shutdown: a final status failure becomes the
		// cause only when the run had not already failed.
		finishLifecycle(&lifecycle, runErr, stats, time.Now().UTC())
		if err := saveLifecycle(root, lifecycle); err != nil && runErr == nil {
			runErr = err
		}
	}()
	if handshake != nil {
		if err := handshake.confirm(ctx); err != nil {
			return stageFailure("STARTUP", err, err)
		}
	}
	if ctx.Err() != nil || supervisorStopped(root) {
		return stageReason("STARTUP", "STOPPED", errStopped)
	}
	lifecycle.Phase = "ACTIVE"
	if err := saveLifecycle(root, lifecycle); err != nil {
		return stageReason("LIFECYCLE_WRITE", "FAILED", err)
	}

	running := map[string]*activeGrant{}
	defer func() {
		for _, g := range running {
			if err := g.close(runErr, taskLimitReached(g.api.p, g.journal)); errors.Is(err, errFinalStatusReadUnavailable) {
				lifecycle.FinalStatus = "FAILED"
			} else if err != nil && runErr == nil {
				runErr = stageFailure("STATUS_WRITE", err, err)
			}
		}
	}()
	cycle := func(_ context.Context, g retainedGrant, prior *replayHistory) (bool, error) {
		// An inspecting command may probe this lock for a moment.
		lock, err := lockStateWait(ctx, g.Dir, "lock")
		if ctx.Err() != nil {
			if err == nil {
				lock.Close()
			}
			return false, errStopped
		}
		if err != nil {
			return false, stageReason("INVENTORY", "FAILED", err)
		}
		defer lock.Close()
		if !allowed(g.Dir, g.Policy) || ctx.Err() != nil {
			return false, errStopped
		}
		if err := validatePolicyEnvironment(g.Policy); err != nil {
			return false, stageReason("GRANT_ACTIVATION", "FAILED", err)
		}
		r := running[g.Policy.GrantID]
		if r == nil {
			grantCtx, grantCancel := context.WithDeadline(ctx, g.Policy.Expires)
			watchGate(grantCtx, grantCancel, func() bool { return allowed(g.Dir, g.Policy) })
			r = &activeGrant{ctx: grantCtx, cancel: grantCancel, api: github{p: g.Policy, stats: stats, dir: g.Dir}, journal: g.Journal}
			// Keep the existing runtime, scanner and scoped App gates at
			// activation of each new grant, not in the idle supervisor.
			retire := func(err error) (bool, error) {
				grantCancel()
				if !allowed(g.Dir, g.Policy) {
					return false, errStopped
				}
				return false, stageFailure("GRANT_ACTIVATION", err, err)
			}
			if err := scannerPreflight(grantCtx, g.Policy); err != nil {
				return retire(err)
			}
			if err := r.api.verify(grantCtx); err != nil {
				if isGETDeadline(err) {
					return retire(errSupervisorReadUnavailable)
				}
				return retire(err)
			}
			r.observer, err = openLiveObserver(grantCtx, g.Dir, g.Policy, g.Journal, r.api)
			if err != nil {
				return retire(err)
			}
			if r.observer != nil {
				r.stopHeartbeat = r.observer.heartbeat(grantCtx)
			}
			running[g.Policy.GrantID] = r
		}
		r.journal = g.Journal
		if r.ctx.Err() != nil || !allowed(g.Dir, g.Policy) {
			return false, errStopped
		}
		if err := r.observer.recoverIdleRead(r.ctx); err != nil {
			return false, admissionReadError(r.ctx, g.Dir, g.Policy, err)
		}
		if err := r.observer.healthy(); err != nil {
			return false, err
		}
		worked, err := runCycleWithHistory(r.ctx, g.Dir, g.Policy, g.Journal, r.api, execute, r.observer, prior)
		if err != nil && unresolvedGrant(g) {
			// The durable record holds the task failure stage and reason.
			err = stageReason("TASK", "UNRESOLVED", err)
		}
		// Keeps any more specific stage already attached.
		err = stageFailure("CYCLE", err, err)
		return worked, err
	}
	next, idle, failures := 0, 0, 0
	readFailures := 0
	for ctx.Err() == nil {
		current, grants, err := pollInventory(root, cache, time.Now())
		if errors.Is(err, errDispatcherLocked) {
			// A local command is reading or enrolling. This is not a failure
			// however long it lasts, but nothing is admitted from a previous
			// snapshot; status reports a lock that stays held.
			if err := waitForRead(ctx, time.Second); err != nil {
				break
			}
			continue
		}
		if err != nil {
			// Do not admit anything from a previous snapshot on failure.
			failures++
			if failures >= 3 {
				// The shared counter may include earlier poll failures;
				// the cause is the local failure that ended the run.
				return stageReason("INVENTORY", "FAILED", err)
			}
			if err := waitForRead(ctx, time.Second); err != nil {
				break
			}
			continue
		}
		if current.Identity != i.Identity || current.Repo != i.Repo || current.Workspace != i.Workspace ||
			current.Author != i.Author || current.Publisher != i.Publisher {
			return stageReason("IDENTITY", "CHANGED", errors.New("supervisor identity changed"))
		}
		if _, err := grantHistory(grants, ""); err != nil {
			return stageReason("HISTORY", "BLOCKED", err)
		}
		for _, g := range grants {
			r := running[g.Policy.GrantID]
			if r != nil && (!allowed(g.Dir, g.Policy) || taskLimitReached(g.Policy, g.Journal)) {
				r.journal = g.Journal
				delete(running, g.Policy.GrantID)
				if err := r.close(errStopped, taskLimitReached(g.Policy, g.Journal)); errors.Is(err, errFinalStatusReadUnavailable) {
					lifecycle.FinalStatus = "FAILED"
					if err := saveLifecycle(root, lifecycle); err != nil {
						return stageReason("LIFECYCLE_WRITE", "FAILED", err)
					}
				} else if err != nil {
					return stageFailure("STATUS_WRITE", err, err)
				}
			}
		}
		worked, active, err := supervisorStep(ctx, root, cache, grants, &next, cycle)
		if errors.Is(err, errStopped) && ctx.Err() != nil {
			break
		}
		if errors.Is(err, errSupervisorReadUnavailable) && ctx.Err() == nil {
			// The error is emitted only before reservation or before a
			// status mutation of an idle or published task. Re-read durable
			// history on every attempt, never
			// retry work or reuse a previous remote queue snapshot.
			if _, err := grantHistory(grants, ""); err != nil {
				return stageReason("HISTORY", "BLOCKED", err)
			}
			readFailures++
			delay := supervisorReadDelay(readFailures, rand.IntN(6))
			lifecycle.ReadRecovery = &readRecoveryEvidence{
				ConsecutiveTimeouts: readFailures,
				RetryAfter:          time.Now().UTC().Add(delay),
			}
			if err := saveLifecycle(root, lifecycle); err != nil {
				return stageReason("LIFECYCLE_WRITE", "FAILED", err)
			}
			if err := waitForRead(ctx, delay); err != nil {
				break
			}
			continue
		}
		if errors.Is(err, errPollUnavailable) && ctx.Err() == nil {
			failures++
			if failures >= 3 {
				return err
			}
			if err := waitForRead(ctx, pollDelay(failures-1, rand.IntN(6))); err != nil {
				break
			}
			continue
		}
		if err != nil {
			return err
		}
		failures, readFailures = 0, 0
		if lifecycle.ReadRecovery != nil {
			lifecycle.ReadRecovery = nil
			if err := saveLifecycle(root, lifecycle); err != nil {
				return stageReason("LIFECYCLE_WRITE", "FAILED", err)
			}
		}
		if worked {
			idle = 0
			continue
		}
		delay := 5 * time.Second // local enrollment check; no remote call without an active grant
		if active {
			delay = pollDelay(idle, rand.IntN(6))
			idle = min(idle+1, 2)
		}
		if err := waitForRead(ctx, delay); err != nil {
			break
		}
	}
	_, grants, err = finalInventory(root, cache)
	if err != nil {
		return stageReason("INVENTORY", "FAILED", err)
	}
	_, err = grantHistory(grants, "")
	return stageReason("HISTORY", "BLOCKED", err)
}

func supervisorStatus(root string) error {
	report, err := supervisorStatusSnapshot(root)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(report)
}

// Share one read-only snapshot between legacy JSON and the human summary.
// Damaged state is reported beside what is intact: the Owner needs the status
// most when something is wrong. Everything that acts on state stays strict.
func supervisorStatusSnapshot(root string) (map[string]any, error) {
	i, grants, issues, err := inspectInventory(root)
	if err != nil {
		return nil, err
	}
	lifecycle, err := readLifecycle(root, i.Identity)
	if err != nil {
		lifecycle = nil
		issues = append(issues, inventoryIssue{Reason: issueLifecycleInvalid})
	}
	_, blocked := grantHistory(grants, "")
	rows := make([]map[string]any, 0, len(grants))
	stopped := supervisorStopped(root)
	eligible := 0
	for _, g := range grants {
		p, j := g.Policy, g.Journal
		journalSHA, err := grantJournalDigest(g)
		if err != nil {
			return nil, err
		}
		gateOpen := allowed(g.Dir, p) && !taskLimitReached(p, j)
		if gateOpen {
			eligible++
		}
		rows = append(rows, map[string]any{
			"grant_id": p.GrantID, "issue": p.Issue, "policy_sha256": j.PolicySHA,
			"expires_at": p.Expires, "authorization_gate_open": gateOpen,
			"authorization_state": grantAuthorizationState(g, stopped, time.Now()),
			"remaining_tasks":     max(0, p.MaxTasks-len(j.Records)),
			"publish_scope":       p.PublishScope,
			"abandoned_unknown":   g.Abandoned, "journal_sha256": journalSHA,
			"max_tasks": p.MaxTasks, "reserved": len(j.Records), "profile_names": profileNames(p),
			"pr_publications":       p.PRPublications,
			"dynamic_work_items":    p.DynamicWorkItems,
			"dynamic_namespace":     dynamicNamespace(p),
			"dynamic_items":         j.DynamicItems,
			"remaining_work_items":  remainingWorkItems(p, j),
			"bound_prs":             j.BoundPRs,
			"command_variant_names": catalogVariantNames(p),
			"approved_heads":        p.ApprovedHeads, "approved_branches": p.ApprovedBranches,
			"after_comment_id": p.After, "live_status": j.Status, "execution_evidence": summarizeExecution(j),
		})
	}
	lockStatus := "locked_or_unavailable"
	if lock, err := lockState(root); err == nil {
		lockStatus = "idle"
		lock.Close()
	}
	var automatic *autoStatus
	issuable := 0
	now := time.Now()
	if a, err := readAuto(root); err != nil {
		issues = append(issues, inventoryIssue{Reason: issueAutoInvalid})
	} else if a != nil && len(issues) == 0 {
		// Budgets are only meaningful over the complete history.
		s, err := evaluateAuto(root, a, grants, now)
		if err != nil {
			return nil, err
		}
		automatic = &s
		// A root without any grant cannot start; the Owner authorizes again.
		if s.issue != "" && lockStatus == "idle" && len(grants) > 0 {
			issuable = 1 // starting the supervisor issues it
		}
	}
	inUse := activeGrants(grants, now)
	enrollable := enrollableGrants(inUse, len(i.Grants))
	action := supervisorNextAction(lifecycle, lockStatus, stopped, blocked != nil, eligible+issuable, enrollable)
	if len(issues) > 0 {
		action = issueNextAction(issues)
	}
	advice, err := supervisorRecoveryAdvice(root, grants, action, lockStatus)
	if err != nil {
		return nil, err
	}
	report := map[string]any{
		"repo": i.Repo, "identity": i.Identity, "grants": rows, "lifecycle": lifecycle,
		"grant_capacity": maxActiveGrants, "grant_slots_remaining": grantSlotsLeft(inUse), "enrollable_grants": enrollable,
		"active_grants": inUse, "retained_grants": len(i.Grants), "retained_grant_capacity": maxRetainedGrants,
		"lock": lockStatus, "stopped": stopped, "admission_blocked_by_history": blocked != nil,
		"eligible_grants": eligible, "next_action": action, "recovery_advice": advice, "halt_review": supervisorHaltReview(lifecycle),
		"state_persistence_verified": false, "remaining_worker_processes": nil,
	}
	if automatic != nil {
		report["automatic_grants"] = automatic
	}
	if len(issues) > 0 {
		report["state_issues"] = issues
	}
	return report, nil
}

// The inventory lock is held until STOP is durable, so no grant is issued
// between the revocation and the latch that stops further issuance. Revoking
// only narrows authority, so damage to any grant, or to the inventory file
// itself, does not prevent it.
func revokeGrant(root, id string) error {
	if !grantIDRE.MatchString(id) {
		return errors.New("unknown grant")
	}
	lock, err := lockInventoryWait(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if i, err := readInventoryIndex(root); err == nil {
		k := slices.IndexFunc(i.Grants, func(e grantEntry) bool { return e.ID == id })
		if k < 0 {
			return errors.New("unknown grant")
		}
		if err := completeEnrollment(root, i.Grants[k]); err != nil {
			return err
		}
	}
	return stopState(grantDir(root, id))
}

// Owner recovery is local and explicit. It never clears grant revocation,
// unresolved records or replay history; preserve the old lifecycle first.
func recoverSupervisor(root string) error {
	return recoverSupervisorMode(root, false, lockDispatcher)
}

// Automatic recovery is limited to an opted-in startup with resolved history.
// Both the container and root locks must be held before classifying stale state.
func recoverSupervisorMode(root string, automatic bool, lockContainer func() (*os.File, error)) error {
	containerLock, err := lockContainer()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if automatic {
		return recoverSupervisorLocked(root, recoverAutomatic)
	}
	return recoverSupervisorLocked(root, recoverExplicit)
}

type recoveryMode int

const (
	recoverExplicit  recoveryMode = iota // Owner command; also clears the Owner STOP
	recoverAutomatic                     // stale ACTIVE only; never clears a STOP
	recoverGuided                        // reviewed `recover`; refuses under a STOP and never clears one
)

// What guided recovery reports when it finds the Owner STOP set before a step.
var errOwnerStop = errors.New("owner STOP is set; guided recovery never clears it")

// The caller holds the container and root locks.
func recoverSupervisorLocked(root string, mode recoveryMode) error {
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return err
	}
	if _, err := grantHistory(grants, ""); err != nil {
		return err
	}
	old, err := readLifecycle(root, i.Identity)
	if err != nil {
		return err
	}
	if mode == recoverAutomatic && (len(grants) == 0 || supervisorStopped(root) || old == nil || old.Phase != "ACTIVE") {
		return errors.New("automatic recovery requires stale ACTIVE, retained grants and no owner STOP")
	}
	if mode == recoverGuided && supervisorStopped(root) {
		return errOwnerStop
	}
	id, err := randomGrantID()
	if err != nil {
		return err
	}
	audit := map[string]any{"previous": old, "stopped": supervisorStopped(root), "recovered_at": time.Now().UTC(), "automatic": mode == recoverAutomatic}
	if mode == recoverGuided {
		audit["guided"] = true
	}
	data, err := json.Marshal(audit)
	if err != nil {
		return err
	}
	if err := writeNew(filepath.Join(root, "recovery-"+id+".json"), data); err != nil {
		return err
	}
	if old != nil {
		// The halt cause stays in the recovery audit written above.
		old.Phase, old.EndedAt = "EXITED", time.Now().UTC()
		old.ReadRecovery, old.HaltCause = nil, nil
		if err := saveLifecycle(root, *old); err != nil {
			return err
		}
	}
	if mode != recoverExplicit {
		// Never remove an owner STOP, even if it appeared during recovery.
		return nil
	}
	path := filepath.Join(root, "STOP")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err := privateInfo(path, 0600, false); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return syncDir(root)
	}
	return nil
}

func supervisorCLI(command, root, policy, grant, journalSHA string, wait time.Duration, detach, child bool) error {
	if wait != 0 || (detach && command != "supervisor-start" && command != "supervisor-recover") || (child && command != "supervisor-run") {
		return errors.New("unexpected supervisor arguments")
	}
	if command == "grant-abandon" {
		if policy != "" || !grantIDRE.MatchString(grant) || len(journalSHA) != 64 {
			return errors.New("grant identity and expected journal digest required")
		}
		return abandonGrant(root, grant, journalSHA)
	}
	if journalSHA != "" {
		return errors.New("unexpected journal digest")
	}
	switch command {
	case "supervisor-reconcile", "supervisor-publish":
		if policy != "" || !grantIDRE.MatchString(grant) {
			return errors.New("grant identity required")
		}
		if err := supervisorAppSession(root, command, []string{"--state", root, "--grant", grant}); err != nil {
			return err
		}
		return recoverGrantPublication(root, grant, command == "supervisor-publish")
	case "supervisor-init", "grant-add":
		if policy == "" || grant != "" {
			return errors.New("local policy required")
		}
		p, err := readPolicyFile(policy)
		if err != nil {
			return err
		}
		var id string
		if command == "supervisor-init" {
			id, err = initSupervisor(root, p)
		} else {
			id, err = enrollGrant(root, p)
		}
		if err == nil {
			fmt.Println("GRANT_ID=" + id)
		}
		return err
	case "grant-revoke":
		if policy != "" || !grantIDRE.MatchString(grant) {
			return errors.New("grant identity required")
		}
		return revokeGrant(root, grant)
	}
	if policy != "" || grant != "" {
		return errors.New("unexpected supervisor parameters")
	}
	switch command {
	case "supervisor-start":
		return startSupervisor(root, detach)
	case "supervisor-run":
		if child {
			h, err := inheritedHandshake()
			if err != nil {
				return err
			}
			defer h.close()
			return runSupervisor(root, h)
		}
		return runSupervisor(root, nil)
	case "supervisor-status":
		return supervisorStatus(root)
	case "supervisor-stop":
		return stopState(root)
	case "supervisor-recover":
		// Explicit local recovery is the Owner decision. --detach also
		// requests the ordinary authenticated startup; neither action
		// can abandon or replay unresolved work.
		if err := recoverSupervisor(root); err != nil {
			return err
		}
		if detach {
			fmt.Println("SUPERVISOR_RECOVERED; starting")
			return startSupervisor(root, true)
		}
		return nil
	}
	return errors.New("unknown supervisor command")
}
