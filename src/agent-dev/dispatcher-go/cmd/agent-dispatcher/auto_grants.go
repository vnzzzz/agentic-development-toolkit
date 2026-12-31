package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	// One approval issues at most this many grants of at most 32 tasks each.
	maxAutoGrants = 32
	maxAutoTasks  = maxAutoGrants * 32
	// Approvals recorded before max_grants existed were given for a root that
	// could retain 32 grants in total. They keep that bound.
	legacyRetainedGrants = 32
	// A full project scope plus the issuance records.
	maxAutoFile = 2 * 65536
	// STOP content of an expired grant whose unused allocation was returned
	// to the budget. Any other STOP is an Owner revocation.
	sealedStop = "BUDGET_SEALED\n"
)

// One Owner approval to issue further finite grants. It lives beside the
// inventory, not in any grant policy, so retained grants stay ordinary grants
// and a version without this file simply stops issuing.
type autoAuthorization struct {
	Version      int       `json:"version"`
	Scope        Policy    `json:"scope"`
	Expires      time.Time `json:"expires_at"`
	TotalTasks   int       `json:"total_tasks"`
	TotalItems   int       `json:"total_work_items,omitempty"`
	GrantTasks   int       `json:"grant_tasks"`
	GrantSeconds int64     `json:"grant_seconds,omitempty"`
	// Absent in an approval given while a root retained at most 32 grants.
	MaxGrants int        `json:"max_grants,omitempty"`
	After     int64      `json:"after_comment_id"`
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
	// Written before enrollment. An allocation exists from that moment.
	Grants []autoGrant `json:"grants"`
}

type autoGrant struct {
	ID      string    `json:"id"`
	Tasks   int       `json:"tasks"`
	Items   int       `json:"work_items,omitempty"`
	Expires time.Time `json:"expires_at"`
	Reason  string    `json:"reason"`
}

// Every unit is exactly one of used (reserved or registered), held by a grant
// that can still spend it, or unissued.
type autoBudget struct {
	Total    int `json:"total"`
	Used     int `json:"used"`
	Held     int `json:"held"`
	Unissued int `json:"unissued"`
}

type autoStatus struct {
	State     string     `json:"state"`
	Issue     int64      `json:"issue"`
	Expires   time.Time  `json:"expires_at"`
	Tasks     autoBudget `json:"tasks"`
	WorkItems autoBudget `json:"work_items"`
	Last      *autoGrant `json:"last_issued,omitempty"`
	// Set only when a grant should be issued now.
	issue string
}

func autoPath(root string) string { return filepath.Join(root, "auto.json") }

// Absent means disabled, which is the default.
func readAuto(root string) (*autoAuthorization, error) {
	if _, err := os.Lstat(autoPath(root)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	data, err := readPrivate(autoPath(root), maxAutoFile)
	if err != nil {
		return nil, err
	}
	var a autoAuthorization
	if err := decodeStrict(data, &a); err != nil || a.Version != 1 || a.Expires.IsZero() || a.After < 1 ||
		a.TotalTasks < 1 || a.TotalTasks > maxAutoTasks || a.TotalItems < 0 || a.TotalItems > a.TotalTasks ||
		a.GrantTasks < 1 || a.GrantTasks > 32 || a.GrantSeconds < 0 ||
		a.MaxGrants < 0 || a.MaxGrants > maxAutoGrants || len(a.Grants) > maxAutoGrants ||
		(a.MaxGrants > 0 && len(a.Grants) > a.MaxGrants) ||
		(a.Scope.DynamicWorkItems == nil) != (a.TotalItems == 0) {
		return nil, errors.New("invalid automatic authorization")
	}
	seen := map[string]bool{}
	for _, g := range a.Grants {
		if !grantIDRE.MatchString(g.ID) || seen[g.ID] || g.Tasks < 1 || g.Tasks > 32 || g.Items < 0 || g.Expires.IsZero() || g.Expires.After(a.Expires) {
			return nil, errors.New("invalid automatic authorization")
		}
		seen[g.ID] = true
	}
	return &a, nil
}

func writeAuto(root string, a *autoAuthorization) error {
	data, err := json.Marshal(a)
	if err != nil || len(data) > maxAutoFile {
		return errors.New("invalid automatic authorization size")
	}
	return replacePrivate(autoPath(root), data)
}

func (a *autoAuthorization) policy(entry autoGrant, after int64) Policy {
	p := a.Scope
	p.Expires, p.MaxTasks, p.After = entry.Expires, entry.Tasks, after
	if p.DynamicWorkItems != nil {
		d := *p.DynamicWorkItems
		d.MaxItems = entry.Items
		p.DynamicWorkItems = &d
	}
	return p
}

func (a *autoAuthorization) grantExpiry(now time.Time) time.Time {
	if a.GrantSeconds == 0 {
		return a.Expires
	}
	if until := now.Add(time.Duration(a.GrantSeconds) * time.Second); until.Before(a.Expires) {
		return until.UTC().Truncate(time.Second)
	}
	return a.Expires
}

// A STOP that exists but cannot be read, for example one the Owner created by
// hand with a wider mode, is still a stop and never a budget seal.
func stopContent(dir string) (string, bool) {
	path := filepath.Join(dir, "STOP")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	data, err := readPrivate(path, 64)
	if err != nil {
		return "", true
	}
	return string(data), true
}

// The seal appears only with its complete content, so it is never mistaken for
// a revocation, and linking cannot replace a STOP the Owner already wrote.
func sealGrant(dir string) error {
	f, err := os.CreateTemp(dir, ".seal-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(sealedStop)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Link(f.Name(), filepath.Join(dir, "STOP")); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDir(dir)
}

func (a *autoAuthorization) covers(scope Policy) bool {
	approved, err1 := json.Marshal(a.Scope)
	other, err2 := json.Marshal(scope)
	return err1 == nil && err2 == nil && bytes.Equal(approved, other)
}

// The saved project configuration must still be the approved one. A changed or
// unreadable file pauses issuance rather than guessing intent. Enrollment
// validates the runtime environment separately.
func (a *autoAuthorization) configurationCurrent(root string) bool {
	var c projectConfig
	data, err := readPrivate(projectConfigPath(root), 65536)
	return err == nil && decodeStrict(data, &c) == nil && a.covers(c.Scope)
}

// Why no further grant fits, or "". issued excludes an allocation that is
// recorded but not enrolled yet, since completing it needs no new one.
func (a *autoAuthorization) grantLimit(issued int, grants []retainedGrant, now time.Time) string {
	switch {
	case a.MaxGrants == 0 && len(grants) >= legacyRetainedGrants, a.MaxGrants > 0 && issued >= a.MaxGrants:
		return "APPROVAL_GRANT_LIMIT_REACHED"
	case len(grants) >= maxRetainedGrants:
		return "GRANT_CAPACITY_REACHED"
	case activeGrants(grants, now) >= maxActiveGrants:
		return "ACTIVE_GRANT_LIMIT_REACHED"
	}
	return ""
}

// Read-only decision shared by issuance and status. All consumption comes from
// retained journals; there is no counter that could be reset or double spent.
func evaluateAuto(root string, a *autoAuthorization, grants []retainedGrant, now time.Time) (autoStatus, error) {
	s := autoStatus{Issue: a.Scope.Issue, Expires: a.Expires,
		Tasks: autoBudget{Total: a.TotalTasks}, WorkItems: autoBudget{Total: a.TotalItems}}
	byID := map[string]retainedGrant{}
	for _, g := range grants {
		byID[g.Policy.GrantID] = g
	}
	var pending *autoGrant
	revoked, eligible, latestEligible := false, false, false
	var latest *retainedGrant
	for n, entry := range a.Grants {
		s.Last = &a.Grants[n]
		g, ok := byID[entry.ID]
		if !ok {
			pending = &a.Grants[n]
			s.Tasks.Held += entry.Tasks
			s.WorkItems.Held += entry.Items
			continue
		}
		content, stopped := stopContent(g.Dir)
		revoked = revoked || g.Abandoned || (stopped && content != sealedStop)
		used, items := len(g.Journal.Records), len(g.Journal.DynamicItems)
		s.Tasks.Used += used
		s.WorkItems.Used += items
		live := !stopped && now.Before(g.Policy.Expires) && !taskLimitReached(g.Policy, g.Journal)
		if live {
			s.Tasks.Held += entry.Tasks - used
			s.WorkItems.Held += entry.Items - items
		}
		eligible = eligible || live
		if n == len(a.Grants)-1 {
			latest, latestEligible = &g, live
		}
	}
	s.Tasks.Unissued = max(0, s.Tasks.Total-s.Tasks.Used-s.Tasks.Held)
	s.WorkItems.Unissued = max(0, s.WorkItems.Total-s.WorkItems.Used-s.WorkItems.Held)
	dynamic := a.Scope.DynamicWorkItems != nil
	_, historyErr := grantHistory(grants, "")
	switch {
	case a.StoppedAt != nil:
		s.State = "OWNER_STOPPED"
	case !now.Before(a.Expires):
		s.State = "DEADLINE_REACHED"
	case supervisorStopped(root):
		s.State = "SUPERVISOR_STOPPED"
	case historyErr != nil:
		s.State = "UNRESOLVED_HISTORY"
	case !a.configurationCurrent(root):
		s.State = "CONFIGURATION_CHANGED"
	case revoked:
		s.State = "GRANT_REVOKED"
	}
	if s.State != "" {
		return s, nil
	}
	s.State = "ACTIVE"
	// A grant out of new work-item slots keeps its tasks for existing items;
	// the next one is issued beside it.
	outOfSlots := latestEligible && dynamic && remainingWorkItems(latest.Policy, latest.Journal) == 0
	if pending == nil && latestEligible && !outOfSlots {
		return s, nil
	}
	for _, g := range grants {
		if g.Policy.Issue == a.Scope.Issue && allowed(g.Dir, g.Policy) && !taskLimitReached(g.Policy, g.Journal) &&
			!slices.ContainsFunc(a.Grants, func(e autoGrant) bool { return e.ID == g.Policy.GrantID }) {
			s.State = "MANUAL_GRANT_ACTIVE"
			return s, nil
		}
	}
	issued := len(a.Grants)
	if pending != nil {
		issued--
	}
	blocked := a.grantLimit(issued, grants, now)
	switch {
	case pending != nil:
		if blocked == "" {
			// Already allocated; only the enrollment is missing.
			s.issue = pending.Reason
			return s, nil
		}
	case s.Tasks.Unissued == 0:
		blocked = "TASK_BUDGET_EXHAUSTED"
	case dynamic && s.WorkItems.Unissued == 0:
		blocked = "WORK_ITEM_BUDGET_EXHAUSTED"
	}
	if blocked != "" {
		// Grants already issued may still have work to finish.
		if !eligible {
			s.State = blocked
		}
		return s, nil
	}
	switch {
	case latest == nil:
		s.issue = "INITIAL"
	case outOfSlots:
		s.issue = "WORK_ITEM_SLOTS_USED"
	case !now.Before(latest.Policy.Expires):
		s.issue = "GRANT_EXPIRED"
	default:
		s.issue = "TASK_LIMIT_REACHED"
	}
	return s, nil
}

// The caller holds inventory.lock. Returns the enrolled grant ID, or "".
func issueAutoLocked(root string, now time.Time, cache *grantCache) (string, error) {
	a, err := readAuto(root)
	if err != nil || a == nil {
		return "", err
	}
	i, grants, err := readInventoryWith(root, cache)
	if err != nil {
		return "", err
	}
	enrolled := func(id string) bool {
		return slices.ContainsFunc(grants, func(g retainedGrant) bool { return g.Policy.GrantID == id })
	}
	// An interrupted issuance whose own lifetime passed never granted anything.
	if n := len(a.Grants); n > 0 && !enrolled(a.Grants[n-1].ID) && !now.Before(a.Grants[n-1].Expires) {
		a.Grants = a.Grants[:n-1]
		if err := writeAuto(root, a); err != nil {
			return "", err
		}
	}
	s, err := evaluateAuto(root, a, grants, now)
	if err != nil || s.issue == "" {
		return "", err
	}
	// Retire expired grants durably before reusing what they did not spend,
	// so a clock change cannot make the same allocation spendable twice.
	if err := sealExpired(grants, now); err != nil {
		return "", err
	}
	var entry autoGrant
	n := len(a.Grants)
	resume := n > 0 && !enrolled(a.Grants[n-1].ID)
	if resume {
		// Complete the recorded intent; never allocate it a second time.
		entry = a.Grants[n-1]
	} else {
		id, err := randomGrantID()
		if err != nil {
			return "", err
		}
		entry = autoGrant{ID: id, Tasks: min(a.GrantTasks, s.Tasks.Unissued), Expires: a.grantExpiry(now), Reason: s.issue}
		if d := a.Scope.DynamicWorkItems; d != nil {
			entry.Items = min(d.MaxItems, s.WorkItems.Unissued, entry.Tasks)
		}
	}
	p := a.policy(entry, max(a.After, renewalWatermark(grants, a.Scope.Issue)))
	if _, err := checkEnrollment(root, p, entry.ID); err != nil {
		return "", err
	}
	if !resume {
		a.Grants = append(a.Grants, entry)
		if err := writeAuto(root, a); err != nil {
			return "", err
		}
	}
	return entry.ID, enrollGrantAs(root, i, grants, p, entry.ID, now)
}

// Put a new approval in force by issuing its first grant, on the same path as
// every later one. The caller holds inventory.lock.
//
// Exactly one approval may account for the grant. When the grant certainly does
// not exist, the earlier approval returns, or without one the new approval is
// left stopped. When it exists or may exist, the new approval stays: it has
// recorded the ID, so the grant is counted and only that ID can be completed.
func startAuto(root string, a, previous *autoAuthorization) (string, error) {
	err := writeAuto(root, a)
	if err != nil && !errors.Is(err, errReplaceUnconfirmed) {
		return "", fmt.Errorf("the approval was not saved; nothing was changed: %w", err)
	}
	if err == nil {
		var id string
		if id, err = issueAutoLocked(root, time.Now(), nil); err == nil && id != "" {
			return id, nil
		}
		if err == nil {
			err = errors.New("no first grant could be issued")
		}
	}
	var unconfirmed *unconfirmedEnrollment
	if errors.As(err, &unconfirmed) {
		return "", fmt.Errorf("the new automatic approval stays in force and counts this grant; auto-stop ends further issuance: %w", err)
	}
	restore, outcome := previous, "no grant was issued and the earlier automatic approval was kept"
	if restore == nil {
		now := time.Now().UTC()
		stopped := *a
		stopped.StoppedAt = &now
		restore, outcome = &stopped, "no grant was issued and automatic grants stay off"
	}
	if restoreErr := writeAuto(root, restore); restoreErr != nil {
		return "", errors.Join(err, fmt.Errorf("no grant was issued, but the new automatic approval may still be in force and issue one; check summary, and run auto-stop to prevent it: %w", restoreErr))
	}
	return "", fmt.Errorf("%s: %w", outcome, err)
}

// The Supervisor's issuance step. Contention with a local Owner command only
// defers it to the next pass. While disabled it takes no lock at all.
func replenishGrants(root string, cache *grantCache) (string, error) {
	if _, err := os.Lstat(autoPath(root)); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	lock, err := lockNamedState(root, "inventory.lock")
	if errors.Is(err, errDispatcherLocked) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer lock.Close()
	id, err := issueAutoLocked(root, time.Now(), cache)
	if err != nil && supervisorStopped(root) {
		// A STOP that landed during issuance ends the run cleanly; a
		// recorded intent is completed after recovery.
		return "", nil
	}
	return id, err
}

// Returns the retained grants read under the same lock, so the effect of the
// stop can always be reported once it is recorded.
func stopAuto(root string) ([]retainedGrant, error) {
	lock, err := lockInventoryWait(root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	a, err := readAuto(root)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, errors.New("automatic grants are not enabled; nothing was changed")
	}
	if a.StoppedAt == nil {
		now := time.Now().UTC()
		a.StoppedAt = &now
		if err := writeAuto(root, a); err != nil {
			return nil, err
		}
	}
	_, grants, err := readInventory(root)
	if err != nil {
		return nil, fmt.Errorf("issuance stopped, but issued grants cannot be listed: %w", err)
	}
	return grants, nil
}

// Stopping issuance is local and needs no confirmation: it only narrows.
func autoStopCLI(args []string, out io.Writer) error {
	root := os.Getenv("AGENT_DISPATCHER_STATE_ROOT")
	if root == "" {
		root = defaultSupervisorRoot
	}
	fs := flag.NewFlagSet("auto-stop", flag.ContinueOnError)
	state := fs.String("state", root, "absolute supervisor state directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*state) {
		return errors.New("invalid auto-stop arguments")
	}
	grants, err := stopAuto(*state)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "AUTO_GRANTS_STOPPED; no further grants will be issued")
	if supervisorStopped(*state) {
		fmt.Fprintln(out, "The supervisor STOP is set; the grants below run again after recovery.")
	}
	for _, g := range usableGrants(grants, time.Now()) {
		fmt.Fprintf(out, "Still usable: grant %s on #%d until %s\n", g.Policy.GrantID, g.Policy.Issue, g.Policy.Expires.UTC().Format(time.RFC3339))
		if cmd := summaryCommand([]string{"agent-dispatcher", "grant-revoke", "--state", *state, "--grant", g.Policy.GrantID}, false); cmd != "" {
			fmt.Fprintln(out, "  To end it now:", cmd)
		}
	}
	return nil
}

// Grants that can still spend by their own limits, whether or not the
// supervisor is currently stopped.
func usableGrants(grants []retainedGrant, now time.Time) []retainedGrant {
	var out []retainedGrant
	for _, g := range grants {
		if _, stopped := stopContent(g.Dir); !stopped && now.Before(g.Policy.Expires) && !taskLimitReached(g.Policy, g.Journal) {
			out = append(out, g)
		}
	}
	return out
}

// Approved totals must be reachable within the grants one approval can issue.
// This is a lower bound: expiry and item refills can need more.
func (a *autoAuthorization) minimumGrants() int {
	needed := (a.TotalTasks + a.GrantTasks - 1) / a.GrantTasks
	if d := a.Scope.DynamicWorkItems; d != nil {
		per := min(d.MaxItems, a.GrantTasks)
		needed = max(needed, (a.TotalItems+per-1)/per)
	}
	return needed
}

var autoStateText = map[string]string{
	"ACTIVE":                       "No Owner action needed.",
	"OWNER_STOPPED":                "Stopped by the Owner. Authorize again to resume.",
	"DEADLINE_REACHED":             "The approved deadline passed. Authorize again for more work.",
	"SUPERVISOR_STOPPED":           "Paused by the supervisor STOP. Review it before recovery.",
	"UNRESOLVED_HISTORY":           "Paused: resolve the task history first.",
	"CONFIGURATION_CHANGED":        "Paused: the saved project configuration is not the approved one. Restore it, or authorize again.",
	"GRANT_REVOKED":                "Stopped: an issued grant was revoked or abandoned. Authorize again after review.",
	"MANUAL_GRANT_ACTIVE":          "Waiting for a separately authorized grant on this Issue to end.",
	"TASK_BUDGET_EXHAUSTED":        "The task budget is used up. Authorize again for more work.",
	"WORK_ITEM_BUDGET_EXHAUSTED":   "The new work-item budget is used up. Authorize again for new items.",
	"APPROVAL_GRANT_LIMIT_REACHED": "This approval cannot issue more grants. Authorize again for more work.",
	"ACTIVE_GRANT_LIMIT_REACHED":   "Waiting for one of the 32 active grants to end.",
	"GRANT_CAPACITY_REACHED":       "The grant history of this state root is full; no more can be added to it.",
}

var autoReasonText = map[string]string{
	"INITIAL": "first grant", "WORK_ITEM_SLOTS_USED": "new work-item slots used up",
	"GRANT_EXPIRED": "previous grant expired", "TASK_LIMIT_REACHED": "previous grant reached its task cap",
}
