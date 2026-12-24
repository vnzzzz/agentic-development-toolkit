package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// `recover` is one reviewed local interaction for a single narrow case: one
// grant stopped by a permission denial at EXECUTE, nothing else unresolved and
// no work left in its worktree. Otherwise the Owner runs grant-revoke,
// grant-abandon and supervisor-recover by hand. This file adds no authority
// and no recovery rule. It decides only whether the case is narrow enough to
// offer the existing operations together, and that one decision gates both
// what `summary` offers and what `recover` does.

type recoveryRefusal struct {
	text string
	// Shown with the refusal when the worktree is the reason.
	diag *permissionDiagnosis
	task *retainedGrant
}

func (r *recoveryRefusal) Error() string { return "guided recovery is not offered: " + r.text }

type resumableGrant struct {
	ID      string    `json:"id"`
	Issue   int64     `json:"issue"`
	Left    int       `json:"tasks_left"`
	Max     int       `json:"max_tasks"`
	Expires time.Time `json:"expires_at"`
}

type guidedRecovery struct {
	grant retainedGrant
	diag  *permissionDiagnosis
	// The grant already has its own STOP, for example after an interrupted
	// attempt. Revoking again is idempotent.
	revoked bool
	resume  []resumableGrant
}

// The unresolved task of g, only when it is the grant's single unresolved item
// and a permission denial at EXECUTE. An unresolved status intent, a second
// record, or any other state or failure stage is a different case.
func deniedExecution(g retainedGrant) (Record, bool) {
	if s := g.Journal.Status; s != nil && s.Intent && s.CommentID == 0 {
		return Record{}, false
	}
	var found Record
	open := 0
	for _, r := range g.Journal.Records {
		if r.State != "PUBLISHED" {
			found = r
			open++
		}
	}
	f := found.Failure
	return found, open == 1 && found.State == "UNCERTAIN" && found.Outcome == "PERMISSION_DENIED" &&
		f != nil && f.Stage == "EXECUTE" && f.Reason == "PERMISSION_DENIED"
}

// The only place that decides whether guided recovery applies. `known` is a
// diagnosis the caller already made, reused so one command does not inspect
// the worktree twice.
func guidedRecoveryCheck(ctx context.Context, root string, grants []retainedGrant, known *permissionDiagnosis) (*guidedRecovery, error) {
	if supervisorStopped(root) {
		return nil, &recoveryRefusal{text: "an Owner STOP is set and guided recovery never clears it; review why, then use supervisor-recover deliberately"}
	}
	var open []retainedGrant
	for _, g := range grants {
		if !g.Abandoned && unresolvedGrant(g) {
			open = append(open, g)
		}
	}
	switch len(open) {
	case 0:
		return nil, &recoveryRefusal{text: "no grant has unresolved history, so there is nothing to retire; run summary for the next step"}
	case 1:
	default:
		return nil, &recoveryRefusal{text: "more than one grant has unresolved history; guided recovery handles exactly one"}
	}
	g := open[0]
	r, ok := deniedExecution(g)
	if !ok {
		return nil, &recoveryRefusal{text: "the unresolved task is not a permission denial at EXECUTE"}
	}
	// A STOP that is not a private regular file would only fail the retirement
	// half-way. Leave such state to the Owner.
	stop := filepath.Join(g.Dir, "STOP")
	_, err := os.Lstat(stop)
	revoked := !errors.Is(err, os.ErrNotExist)
	if revoked && privateInfo(stop, 0600, false) != nil {
		return nil, &recoveryRefusal{text: "the grant's STOP file is not a private regular file; review the state directory"}
	}
	// Apply the history rule start-up applies, with only this task retired.
	retired := slices.Clone(grants)
	for k := range retired {
		if retired[k].Policy.GrantID == g.Policy.GrantID {
			retired[k].Abandoned = true
		}
	}
	if _, err := grantHistory(retired, ""); err != nil {
		return nil, &recoveryRefusal{text: "retained history would stay unresolved or inconsistent after retiring this task"}
	}
	d := known
	if d == nil || d.TaskID != r.TaskID {
		d = diagnosePermissionDenial(ctx, g, r)
	}
	// Only a worktree that was inspected and found clean is treated as clean. A
	// missing one cannot show that nothing was left in it, so the Owner checks
	// that by hand, exactly as for an unverifiable one.
	switch d.Workspace.State {
	case workspaceNoChanges:
	case workspaceChangesRetained:
		return nil, &recoveryRefusal{text: "changes remain in the task worktree; preserve them first", diag: d, task: &g}
	case workspaceMissing:
		return nil, &recoveryRefusal{text: "the task worktree is missing, so changes it may have held cannot be ruled out; check it by hand first", diag: d, task: &g}
	default:
		return nil, &recoveryRefusal{text: "the task worktree could not be fully inspected, so it is not treated as unchanged", diag: d, task: &g}
	}
	p := &guidedRecovery{grant: g, diag: d, revoked: revoked}
	for _, o := range grants {
		if o.Policy.GrantID != g.Policy.GrantID && allowed(o.Dir, o.Policy) && !taskLimitReached(o.Policy, o.Journal) {
			p.resume = append(p.resume, resumableGrant{ID: o.Policy.GrantID, Issue: o.Policy.Issue,
				Left: max(0, o.Policy.MaxTasks-len(o.Journal.Records)), Max: o.Policy.MaxTasks, Expires: o.Policy.Expires.UTC()})
		}
	}
	return p, nil
}

// What the Owner reviewed. Anything that differs when the locks are held,
// including the worktree, the lifecycle or who would resume, voids the
// approval instead of being approved after the fact.
func (p *guidedRecovery) binding(i grantInventory, lifecycle *daemonLifecycle) (string, error) {
	journal, err := grantJournalDigest(p.grant)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		Identity  string
		Grant     string
		Journal   string
		Revoked   bool
		Workspace workspaceChanges
		Head      string
		Base      string
		Lifecycle *daemonLifecycle
		Resume    []resumableGrant
	}{i.Identity, p.grant.Policy.GrantID, journal, p.revoked, p.diag.Workspace, p.diag.Workspace.head, p.diag.base, lifecycle, p.resume})
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

func writeRecoveryTarget(b *strings.Builder, repo string, g retainedGrant, diag *permissionDiagnosis) {
	plain := func(_, text string) string { return text }
	fmt.Fprintf(b, "Dispatcher recovery  %s\n\n", repo)
	fmt.Fprintf(b, "  Target     grant %s · Issue #%d\n", g.Policy.GrantID, g.Policy.Issue)
	fmt.Fprintf(b, "  Task       %s · permission denied at EXECUTE\n", diag.TaskID)
	writePermissionDiagnosis(b, diag, plain, false)
}

func writeRecoveryPreview(b *strings.Builder, repo string, p *guidedRecovery) {
	g := p.grant
	writeRecoveryTarget(b, repo, g, p.diag)
	b.WriteString("  Effects    unknown: the task is retired as unknown and never rerun\n")
	b.WriteString("  Kept       journal, task identities and worktree; no authorization is added\n")
	if left := max(0, g.Policy.MaxTasks-len(g.Journal.Records)); left > 0 {
		fmt.Fprintf(b, "  Forfeits   %s of this grant (it is revoked for good)\n", plural(left, "unused task"))
	} else {
		b.WriteString("  Forfeits   nothing: no unused task is left (the grant is revoked for good)\n")
	}
	if len(p.resume) == 0 {
		b.WriteString("  Resumes    nothing: no other grant is authorized, so the supervisor is not started\n")
	}
	for k, o := range p.resume {
		label := ""
		if k == 0 {
			label = "Resumes"
		}
		fmt.Fprintf(b, "  %-10s Issue #%d · grant %s\n", label, o.Issue, o.ID)
		fmt.Fprintf(b, "  %-10s %d/%d tasks left · expires %s\n", "", o.Left, o.Max, o.Expires.Format("2006-01-02 15:04:05 UTC"))
	}
	b.WriteString("\nThis will, in order:\n")
	steps := []string{"revoke the grant", "retire its task as unknown", "recover the supervisor (an Owner STOP is never cleared)"}
	if len(p.resume) > 0 {
		steps = append(steps, "start the supervisor for the "+plural(len(p.resume), "grant")+" above")
	}
	for k, s := range steps {
		fmt.Fprintf(b, "  %d. %s\n", k+1, s)
	}
}

// A refusal explains itself and changes nothing. When the worktree is the
// reason, the same diagnosis summary shows is printed first.
func writeRecoveryRefusal(out io.Writer, repo string, err error) error {
	var refusal *recoveryRefusal
	if errors.As(err, &refusal) && refusal.diag != nil {
		var b strings.Builder
		writeRecoveryTarget(&b, repo, *refusal.task, refusal.diag)
		b.WriteString("\nGuided recovery stops here, before anything changes. The manual steps stay available\n")
		b.WriteString("(grant-revoke, grant-abandon, supervisor-recover); see docs/dispatcher-lifecycle.md.\n")
		if _, werr := io.WriteString(out, b.String()); werr != nil {
			return werr
		}
	}
	return fmt.Errorf("%w; nothing was changed", err)
}

// The one approving answer of every interactive confirmation (`recover`,
// `setup`, `authorize`): y or yes in any case. Enter, EOF, n and anything
// else decline.
func affirmative(line string) bool {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

type recoverEnv struct {
	in            io.Reader
	out           io.Writer
	lockContainer func() (*os.File, error)
	start         func(root string) error
	// Fails a named step before it runs. Production leaves it nil.
	beforeStep func(step string) error
}

func runGuidedRecovery(root string, env recoverEnv) error {
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return fmt.Errorf("cannot read supervisor state; check --state and project setup: %w", err)
	}
	lifecycle, err := readLifecycle(root, i.Identity)
	if err != nil {
		return err
	}
	// Unlocked and read-only: nothing is held while the Owner reviews.
	lock, err := lockState(root)
	if err != nil {
		return writeRecoveryRefusal(env.out, i.Repo, &recoveryRefusal{text: "the supervisor is running or another recovery holds the state root"})
	}
	lock.Close()
	plan, err := guidedRecoveryCheck(context.Background(), root, grants, nil)
	if err != nil {
		return writeRecoveryRefusal(env.out, i.Repo, err)
	}
	approved, err := plan.binding(i, lifecycle)
	if err != nil {
		return err
	}
	var b strings.Builder
	writeRecoveryPreview(&b, i.Repo, plan)
	b.WriteString("\nProceed? [y/N] ")
	if _, err := io.WriteString(env.out, b.String()); err != nil {
		return err
	}
	line, err := bufio.NewReader(env.in).ReadString('\n')
	if err != nil || !affirmative(line) {
		fmt.Fprintln(env.out)
		return errors.New("cancelled without approval; nothing was changed")
	}
	return applyGuidedRecovery(root, approved, env)
}

type recoveryStepError struct {
	step string
	err  error
}

func (e *recoveryStepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *recoveryStepError) Unwrap() error { return e.err }

// Runs immediately before each step that changes state: revoke, retire,
// recover and start. The Owner STOP is a lock-free latch the Owner may set at
// any time, and the review above ran before the steps did, so a STOP set after
// it must stop the steps that have not run yet. Each step reads the latch again
// here; none clears it. A STOP set while a step is running lets that step end,
// and the next one does not begin. `beforeStep` is the test seam for a change
// that happens between the review and a step, so the latch is read after it.
func beforeChange(root, step string, env recoverEnv) error {
	if env.beforeStep != nil {
		if err := env.beforeStep(step); err != nil {
			return err
		}
	}
	if supervisorStopped(root) {
		return errOwnerStop
	}
	return nil
}

// Revoke, retire and recover run under one hold of the container, root and
// grant locks, after the review is checked again against the locked state.
// Each step is the existing operation. They are never run as separate commands:
// a stop the Owner sets between them would otherwise be cleared by recovery.
func retireUnderLocks(root, approved string, env recoverEnv) (*guidedRecovery, []string, error) {
	containerLock, err := env.lockContainer()
	if err != nil {
		return nil, nil, err
	}
	defer containerLock.Close()
	rootLock, err := lockState(root)
	if err != nil {
		return nil, nil, err
	}
	defer rootLock.Close()
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return nil, nil, err
	}
	lifecycle, err := readLifecycle(root, i.Identity)
	if err != nil {
		return nil, nil, err
	}
	plan, err := guidedRecoveryCheck(context.Background(), root, grants, nil)
	if err != nil {
		return nil, nil, err
	}
	if current, err := plan.binding(i, lifecycle); err != nil || current != approved {
		return nil, nil, errors.New("the state changed after the review; run recover again")
	}
	grantLock, err := lockState(plan.grant.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer grantLock.Close()
	sha, err := grantJournalDigest(plan.grant)
	if err != nil {
		return nil, nil, err
	}
	var done []string
	for _, s := range []struct {
		name string
		run  func() error
	}{
		{"revoke", func() error { return stopState(plan.grant.Dir) }},
		{"retire", func() error { return abandonLocked(plan.grant, sha) }},
		{"recover", func() error { return recoverSupervisorLocked(root, recoverGuided) }},
	} {
		err := beforeChange(root, s.name, env)
		if err == nil {
			err = s.run()
		}
		if err != nil {
			return plan, done, &recoveryStepError{s.name, err}
		}
		done = append(done, s.name)
	}
	return plan, done, nil
}

var recoveryStepText = map[string]string{
	"revoke":  "revoked the grant",
	"retire":  "retired its task as unknown",
	"recover": "recovered the supervisor",
	"start":   "requested the supervisor start",
}

func recoveryDoneText(done []string) string {
	words := make([]string, len(done))
	for k, s := range done {
		words[k] = recoveryStepText[s]
	}
	return strings.Join(words, "; ")
}

// What the Owner can run next, by the step that failed. Each command is an
// existing one; none is run for the Owner.
func recoveryNextStep(root, failed string, stopped bool) string {
	cmd := func(argv ...string) string {
		return summaryCommand(append([]string{"agent-dispatcher"}, argv...), false)
	}
	if stopped {
		// `recover` refuses while the STOP is set, so what is left goes by the
		// existing commands. Only supervisor-recover clears the STOP, and only
		// when the Owner runs it after reviewing why it was set.
		review := "review why the Owner STOP was set; it was not cleared and recover refuses while it is set. "
		clears := cmd("supervisor-recover", "--state", root, "--detach") + " clears the Owner STOP, so run it only after that review"
		switch failed {
		case "revoke":
			return review + "Continue by hand: grant-revoke, grant-abandon, then supervisor-recover (summary --json lists the grant and journal digest)"
		case "retire":
			return review + "The grant is already revoked; continue by hand: grant-abandon, then supervisor-recover (summary --json lists the grant and journal digest)"
		case "recover":
			return review + "The task is already retired; " + clears
		default:
			return review + "The recovery is done and supervisor-start is refused while the STOP is set; " + clears
		}
	}
	switch failed {
	case "revoke":
		return "run recover again: " + cmd("recover", "--state", root)
	case "retire":
		return "run recover again; it accepts a grant that is already revoked: " + cmd("recover", "--state", root)
	case "recover":
		return "review summary, then " + cmd("supervisor-recover", "--state", root, "--detach") +
			" (explicit recovery also clears an Owner STOP)"
	default:
		return cmd("supervisor-start", "--state", root, "--detach")
	}
}

func applyGuidedRecovery(root, approved string, env recoverEnv) error {
	plan, done, err := retireUnderLocks(root, approved, env)
	// A STOP seen after the start was requested is not one that kept it from
	// running, so the report must tell the two apart.
	startRequested := false
	if err == nil && len(plan.resume) > 0 {
		err = beforeChange(root, "start", env)
		if err == nil {
			startRequested = true
			err = env.start(root)
		}
		if err == nil {
			done = append(done, "start")
		} else {
			err = &recoveryStepError{"start", err}
		}
	}
	var failed *recoveryStepError
	switch {
	case errors.As(err, &failed):
		var b strings.Builder
		b.WriteString("\nRecovery stopped part-way. Nothing was undone and nothing was retried.\n")
		if len(done) == 0 {
			b.WriteString("  Done       nothing\n")
		} else {
			fmt.Fprintf(&b, "  Done       %s\n", recoveryDoneText(done))
		}
		fmt.Fprintf(&b, "  Failed     %s\n", failed.Error())
		// With a STOP set the start command would be refused, whether or not the
		// STOP is why the requested start failed.
		stopped := errors.Is(failed.err, errOwnerStop) || (startRequested && supervisorStopped(root))
		switch {
		case stopped && startRequested:
			b.WriteString("  Kept       the Owner STOP; it was not cleared. The start was requested; its success is not confirmed\n")
		case stopped:
			b.WriteString("  Kept       the Owner STOP; it was not cleared, and this step and the ones after it did not run\n")
		}
		fmt.Fprintf(&b, "  Next       %s\n", recoveryNextStep(root, failed.step, stopped))
		if _, werr := io.WriteString(env.out, b.String()); werr != nil {
			return werr
		}
		return fmt.Errorf("recovery incomplete: %s failed", failed.step)
	case err != nil:
		return fmt.Errorf("%w; nothing was changed", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nDone         %s.\n", recoveryDoneText(done))
	if len(plan.resume) == 0 {
		b.WriteString("Not started  no other grant is authorized. Authorize or renew one when more work is needed.\n")
	}
	fmt.Fprintf(&b, "Next         %s\n", summaryCommand([]string{"agent-dispatcher", "summary", "--state", root}, false))
	_, err = io.WriteString(env.out, b.String())
	return err
}

func recoverCLI(args []string) error {
	root := os.Getenv("AGENT_DISPATCHER_STATE_ROOT")
	if root == "" {
		root = defaultSupervisorRoot
	}
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	state := fs.String("state", root, "absolute supervisor state directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fmt.Println("Usage: agent-dispatcher recover [--state ROOT]")
			fs.PrintDefaults()
			return nil
		}
		return err
	}
	if *state == "" || fs.NArg() != 0 {
		return errors.New("invalid recover arguments")
	}
	// The approval is the Owner's own answer at a terminal, never piped input.
	if !dispatcherTTY(os.Stdin) || !dispatcherTTY(os.Stdout) {
		return errors.New("recover needs terminal input and output so that the Owner answers it; run it from a terminal, or use the manual steps in docs/dispatcher-lifecycle.md")
	}
	return runGuidedRecovery(*state, recoverEnv{in: os.Stdin, out: os.Stdout, lockContainer: lockDispatcher,
		start: func(root string) error { return startSupervisor(root, true) }})
}
