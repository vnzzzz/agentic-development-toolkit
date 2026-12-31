package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// Grants that may still execute at the same time. Finished grants stay as
	// history and do not count.
	maxActiveGrants = 32
	// The inventory file bounds history. An entry takes 125 bytes, so this
	// many always fit, with room for any repository and workspace path.
	maxInventoryBytes = 1 << 20
	maxRetainedGrants = 8000
	maxPolicyBytes    = 65536
)

// How long a command waits for another local holder of a state lock.
var stateLockWait = 5 * time.Second

var grantIDRE = regexp.MustCompile("^[0-9a-f]{32}$")

type grantEntry struct {
	ID        string `json:"id"`
	PolicySHA string `json:"policy_sha256"`
}

type grantInventory struct {
	Version   int          `json:"version"`
	Identity  string       `json:"identity"`
	Repo      string       `json:"repo"`
	Workspace string       `json:"workspace"`
	Author    int64        `json:"author_id"`
	Publisher int64        `json:"publisher_id"`
	Grants    []grantEntry `json:"grants"`
}

type retainedGrant struct {
	Dir       string
	Policy    Policy
	Journal   *Journal
	Abandoned bool
}

func randomGrantID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}

func (i grantInventory) matches(p Policy) bool {
	return p.Repo == i.Repo && p.Workspace == i.Workspace && p.Author == i.Author && p.Publisher == i.Publisher
}

func grantDir(root, id string) string { return filepath.Join(root, "grant-"+id) }

// A grant under construction. The name can never pass the execution gate, and
// a leftover that the inventory does not list never granted anything.
func enrollmentDir(root, id string) string { return filepath.Join(root, "enroll-"+id) }

// The inventory file alone, without the state of any grant.
func readInventoryIndex(root string) (grantInventory, error) {
	var i grantInventory
	if err := canonicalDir(root); err != nil {
		return i, err
	}
	data, err := readPrivate(filepath.Join(root, "inventory.json"), maxInventoryBytes)
	if err != nil {
		return i, err
	}
	if err := decodeStrict(data, &i); err != nil || i.Version != 1 ||
		!grantIDRE.MatchString(i.Identity) || !repoRE.MatchString(i.Repo) ||
		!filepath.IsAbs(i.Workspace) || filepath.Clean(i.Workspace) != i.Workspace ||
		i.Author < 1 || i.Publisher < 1 || i.Author == i.Publisher ||
		i.Grants == nil || len(i.Grants) > maxRetainedGrants {
		return i, errors.New("invalid supervisor inventory")
	}
	seen := make(map[string]bool, len(i.Grants))
	for _, entry := range i.Grants {
		if !grantIDRE.MatchString(entry.ID) || seen[entry.ID] {
			return i, errors.New("invalid grant identity")
		}
		seen[entry.ID] = true
	}
	return i, nil
}

// Why retained state cannot be trusted. Any issue blocks execution and
// enrollment; status still reports the grants that are intact.
type inventoryIssue struct {
	Reason  string `json:"reason"`
	GrantID string `json:"grant_id,omitempty"`
}

const (
	issueGrantInvalid       = "GRANT_MISSING_OR_INVALID"
	issueAbandonmentInvalid = "ABANDONMENT_INVALID"
	issueUnregistered       = "UNREGISTERED_GRANT_STATE"
	issueLocked             = "INVENTORY_LOCK_UNAVAILABLE"
	issueAutoInvalid        = "AUTOMATIC_AUTHORIZATION_INVALID"
	issueLifecycleInvalid   = "LIFECYCLE_INVALID"
)

var inventoryIssueText = map[string]string{
	issueGrantInvalid:       "retained grant missing, invalid or changed",
	issueAbandonmentInvalid: "invalid abandonment evidence",
	issueUnregistered:       "unregistered grant state; owner review required",
	issueLocked:             "inventory lock held by another local process or unavailable",
	issueAutoInvalid:        "invalid automatic authorization",
	issueLifecycleInvalid:   "invalid supervisor lifecycle",
}

func (e inventoryIssue) Error() string {
	if e.GrantID == "" {
		return inventoryIssueText[e.Reason]
	}
	return inventoryIssueText[e.Reason] + ": grant " + e.GrantID
}

func verifyGrant(i grantInventory, entry grantEntry, dir string) (retainedGrant, string) {
	p, j, err := loadHistory(dir)
	if err != nil || p.GrantID != entry.ID || !i.matches(p) || j.PolicySHA != entry.PolicySHA {
		return retainedGrant{}, issueGrantInvalid
	}
	g := retainedGrant{Dir: dir, Policy: p, Journal: j}
	if g.Abandoned, err = readGrantAbandonment(g); err != nil {
		return retainedGrant{}, issueAbandonmentInvalid
	}
	return g, ""
}

// Enrollment and inventory snapshots share a separate lock. The supervisor
// retains its execution lock, so enrollment does not rewrite an active policy.
// Without that lock this only observes: it completes no enrollment, and one in
// progress can appear as an issue.
func scanInventory(root string, cache *grantCache, locked bool) (grantInventory, []retainedGrant, []inventoryIssue, error) {
	i, err := readInventoryIndex(root)
	if err != nil {
		return i, nil, nil, err
	}
	var issues []inventoryIssue
	listed := make(map[string]bool, len(i.Grants))
	grants := make([]retainedGrant, 0, len(i.Grants))
	for _, entry := range i.Grants {
		listed[entry.ID] = true
		dir := grantDir(root, entry.ID)
		if g, ok := cache.lookup(entry, dir); ok && i.matches(g.Policy) {
			grants = append(grants, g)
			continue
		}
		if locked {
			// A failure leaves the grant missing, which is reported below.
			_ = completeEnrollment(root, entry)
		}
		before, stamped := cache.stamp(dir)
		g, reason := verifyGrant(i, entry, dir)
		if reason != "" {
			issues = append(issues, inventoryIssue{Reason: reason, GrantID: entry.ID})
			continue
		}
		if stamped {
			cache.store(entry, before, g)
		}
		grants = append(grants, g)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return i, nil, nil, err
	}
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), "grant-")
		if !ok || listed[id] {
			continue
		}
		if !grantIDRE.MatchString(id) {
			id = "" // never repeat an arbitrary file name
		}
		issues = append(issues, inventoryIssue{Reason: issueUnregistered, GrantID: id})
	}
	cache.retain(listed, len(issues) == 0)
	return i, grants, issues, nil
}

// Execution and enrollment need every retained grant intact.
func requireIntact(i grantInventory, grants []retainedGrant, issues []inventoryIssue, err error) (grantInventory, []retainedGrant, error) {
	if err != nil {
		return i, nil, err
	}
	if len(issues) > 0 {
		return i, nil, issues[0]
	}
	return i, grants, nil
}

// The caller holds inventory.lock.
func readInventory(root string) (grantInventory, []retainedGrant, error) {
	return readInventoryWith(root, nil)
}

func readInventoryWith(root string, cache *grantCache) (grantInventory, []retainedGrant, error) {
	return requireIntact(scanInventory(root, cache, true))
}

// Another local command holding a state lock for a moment is ordinary. Name
// the lock when it stays held, since that is what the Owner has to look at.
func lockStateWait(ctx context.Context, dir, name string) (*os.File, error) {
	deadline := time.Now().Add(stateLockWait)
	for {
		lock, err := lockNamedState(dir, name)
		if !errors.Is(err, errDispatcherLocked) {
			return lock, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%s stayed held by another local process for %s (supervisor-stop does not need it): %w", name, stateLockWait, err)
		}
		if err := waitForRead(ctx, 100*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

func lockInventoryWait(root string) (*os.File, error) {
	return lockStateWait(context.Background(), root, "inventory.lock")
}

func snapshotInventory(root string) (grantInventory, []retainedGrant, error) {
	return snapshotInventoryWith(root, nil)
}

func snapshotInventoryWith(root string, cache *grantCache) (grantInventory, []retainedGrant, error) {
	lock, err := lockInventoryWait(root)
	if err != nil {
		return grantInventory{}, nil, err
	}
	defer lock.Close()
	return readInventoryWith(root, cache)
}

// For status only: report what can be read when some state is damaged or the
// lock stays held. An unreadable inventory file is still an error.
func inspectInventory(root string) (grantInventory, []retainedGrant, []inventoryIssue, error) {
	lock, lockErr := lockInventoryWait(root)
	if lockErr == nil {
		defer lock.Close()
	}
	i, grants, issues, err := scanInventory(root, nil, lockErr == nil)
	if lockErr != nil {
		issues = append([]inventoryIssue{{Reason: issueLocked}}, issues...)
	}
	return i, grants, issues, err
}

// Whether g still takes one of the active slots. Expiry alone does not free a
// slot, because an earlier clock would make the grant usable again: it has to
// be sealed first. Unresolved work keeps its slot until the Owner resolves it.
func openGrant(g retainedGrant) bool {
	if g.Abandoned {
		return false
	}
	if unresolvedGrant(g) {
		return true
	}
	if taskLimitReached(g.Policy, g.Journal) {
		return false
	}
	_, err := os.Lstat(filepath.Join(g.Dir, "STOP"))
	return err != nil
}

// Slots taken once the grants already expired at now are sealed.
func activeGrants(grants []retainedGrant, now time.Time) int {
	n := 0
	for _, g := range grants {
		if openGrant(g) && (now.Before(g.Policy.Expires) || unresolvedGrant(g)) {
			n++
		}
	}
	return n
}

// Free active slots. History does not change this number.
func grantSlotsLeft(active int) int { return max(0, maxActiveGrants-active) }

// Grants that can still be added now: free slots, bounded by what the history
// can still take.
func enrollableGrants(active, retained int) int {
	return max(0, min(grantSlotsLeft(active), maxRetainedGrants-retained))
}

// Checked before anything is written for a new grant.
func enrollmentCapacity(grants []retainedGrant, now time.Time) error {
	if len(grants) >= maxRetainedGrants {
		return fmt.Errorf("grant history is full: %d grants are retained; nothing was changed", len(grants))
	}
	if n := activeGrants(grants, now); n >= maxActiveGrants {
		return fmt.Errorf("grant capacity reached: %d of %d active slots are in use; wait for a grant to end or revoke one; nothing was changed", n, maxActiveGrants)
	}
	return nil
}

// Make expiry permanent, so no later clock change revives a grant whose slot
// or budget was given to another one. Unresolved work is left to the Owner.
func sealExpired(grants []retainedGrant, now time.Time) error {
	for _, g := range grants {
		if now.Before(g.Policy.Expires) || unresolvedGrant(g) || !openGrant(g) {
			continue
		}
		if err := sealGrant(g.Dir); err != nil {
			return err
		}
	}
	return nil
}

func saveInventory(root string, i grantInventory) error {
	path := filepath.Join(root, "inventory.json")
	if err := privateInfo(path, 0600, false); err != nil {
		return err
	}
	data, err := json.Marshal(i)
	if err != nil || len(data) > maxInventoryBytes {
		return errors.New("invalid inventory size")
	}
	return replacePrivate(path, data)
}

// Variables only so that tests can fail one step of a state change.
var (
	renameState  = os.Rename
	syncStateDir = syncDir
)

// The replacement was attempted, so the new content may be in place. Any other
// error of replacePrivate means the old content is untouched.
var errReplaceUnconfirmed = errors.New("state replacement not confirmed")

// Atomically create or replace an owner-private state file.
func replacePrivate(path string, data []byte) error {
	root := filepath.Dir(path)
	f, err := os.CreateTemp(root, ".inventory-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	err = renameState(f.Name(), path)
	if err == nil {
		err = syncStateDir(root)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errReplaceUnconfirmed, err)
	}
	return nil
}

func initSupervisor(root string, p Policy) (string, error) {
	if err := createSupervisor(root, p); err != nil {
		return "", err
	}
	return enrollGrant(root, p)
}

// An empty supervisor root bound to the identity of its first grant.
func createSupervisor(root string, p Policy) error {
	if p.GrantID != "" || !sessionMode(p) || p.StateStorage != "persistent" {
		return errors.New("explicit bounded persistent grant required")
	}
	if err := checkPolicy(root, p); err != nil {
		return err
	}
	id, err := randomGrantID()
	if err != nil {
		return err
	}
	i := grantInventory{Version: 1, Identity: id, Repo: p.Repo, Workspace: p.Workspace,
		Author: p.Author, Publisher: p.Publisher, Grants: []grantEntry{}}
	data, err := json.Marshal(i)
	if err != nil {
		return err
	}
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(root)); err != nil {
		return err
	}
	for _, name := range []string{"lock", "inventory.lock"} {
		if err := writeNew(filepath.Join(root, name), nil); err != nil {
			return err
		}
	}
	if err := writeNew(filepath.Join(root, "inventory.json"), data); err != nil {
		return err
	}
	return nil
}

func enrollGrant(root string, p Policy) (string, error) {
	lock, err := lockInventoryWait(root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	i, grants, err := readInventory(root)
	if err != nil {
		return "", err
	}
	return enrollGrantLocked(root, i, grants, p)
}

// Caller holds inventory.lock throughout validation and enrollment.
func enrollGrantLocked(root string, i grantInventory, grants []retainedGrant, p Policy) (string, error) {
	id, err := randomGrantID()
	if err != nil {
		return "", err
	}
	if err := enrollGrantAs(root, i, grants, p, id, time.Now()); err != nil {
		return "", err
	}
	return id, nil
}

// The policy as it would be stored for id, refused before any write if it
// could not be enrolled or read back.
func checkEnrollment(root string, p Policy, id string) (Policy, error) {
	p.GrantID = id
	if err := checkPolicy(grantDir(root, id), p); err != nil {
		return p, err
	}
	if data, err := json.Marshal(p); err != nil || len(data) > maxPolicyBytes {
		return p, errors.New("grant policy exceeds the retained policy size")
	}
	return p, nil
}

// An enrollment that failed at or after its commit: the grant exists, or may
// exist. Every other enrollment error means that it does not.
type unconfirmedEnrollment struct {
	ID         string
	Registered bool // false when the inventory could not be read back
	Err        error
}

func (e *unconfirmedEnrollment) Error() string {
	state := "may be registered"
	if e.Registered {
		state = "is registered and can become usable"
	}
	return fmt.Sprintf("enrollment not confirmed: grant %s %s; check summary before repeating it: %v", e.ID, state, e.Err)
}

func (e *unconfirmedEnrollment) Unwrap() error { return e.Err }

// Classify a failed inventory write. The caller still holds inventory.lock, so
// an inventory that reads back without the grant proves it was not enrolled.
func uncommittedEnrollment(root, id string, cause error) error {
	if errors.Is(cause, errReplaceUnconfirmed) {
		i, err := readInventoryIndex(root)
		registered := err == nil && slices.ContainsFunc(i.Grants, func(e grantEntry) bool { return e.ID == id })
		if err != nil || registered {
			return &unconfirmedEnrollment{ID: id, Registered: registered, Err: cause}
		}
	}
	return fmt.Errorf("grant not enrolled: %w", cause)
}

// The inventory write is the commit. Until then the new grant exists only in
// its enrollment directory, which grants nothing and is ignored; afterwards any
// reader holding the lock can finish the rename. An interruption therefore
// leaves either no grant or a complete one, never unregistered state.
func enrollGrantAs(root string, i grantInventory, grants []retainedGrant, p Policy, id string, now time.Time) error {
	if p.GrantID != "" || !i.matches(p) {
		return errors.New("grant outside supervisor identity")
	}
	if supervisorStopped(root) {
		return errors.New("supervisor stopped; owner recovery required")
	}
	if err := enrollmentCapacity(grants, now); err != nil {
		return err
	}
	p, err := checkEnrollment(root, p, id)
	if err != nil {
		return err
	}
	if err := sealExpired(grants, now); err != nil {
		return err
	}
	staging := enrollmentDir(root, id)
	if slices.ContainsFunc(i.Grants, func(e grantEntry) bool { return e.ID == id }) {
		return errors.New("grant already enrolled")
	}
	// Only an interrupted attempt for this same, never enrolled ID can be here.
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := initState(staging, p); err != nil {
		return err
	}
	_, j, err := loadHistory(staging)
	if err != nil {
		return err
	}
	entry := grantEntry{ID: id, PolicySHA: j.PolicySHA}
	i.Grants = append(slices.Clone(i.Grants), entry)
	if err := saveInventory(root, i); err != nil {
		return uncommittedEnrollment(root, id, err)
	}
	if err := completeEnrollment(root, entry); err != nil {
		return &unconfirmedEnrollment{ID: id, Registered: true, Err: err}
	}
	return nil
}

// Finish a committed enrollment. Does nothing once the grant has its name.
// The caller holds inventory.lock.
func completeEnrollment(root string, entry grantEntry) error {
	dir := grantDir(root, entry.ID)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	staging := enrollmentDir(root, entry.ID)
	if _, j, err := loadHistory(staging); err != nil || j.PolicySHA != entry.PolicySHA {
		return errors.New("committed grant state missing or changed")
	}
	// The grant can run once it has its name. An earlier failure may have left
	// the inventory entry visible but not durable, so make sure of it first.
	if err := syncStateDir(root); err != nil {
		return err
	}
	if err := renameState(staging, dir); err != nil {
		return err
	}
	return syncStateDir(root)
}

// Reconstruct replay protection from retained journals, not an expendable
// cache. Unknown execution/publication blocks admission across all grants.
func grantHistory(grants []retainedGrant, current string) (*replayHistory, error) {
	allTasks := map[string]bool{}
	allComments := map[int64]bool{}
	prior := &replayHistory{tasks: map[string]bool{}, comments: map[int64]bool{}}
	for _, g := range grants {
		add := func(id string, comment int64) error {
			if (id != "" && allTasks[id]) || allComments[comment] {
				return errors.New("duplicate retained grant identity")
			}
			if id != "" {
				allTasks[id] = true
			}
			allComments[comment] = true
			if g.Policy.GrantID != current {
				if id != "" {
					prior.tasks[id] = true
				}
				prior.comments[comment] = true
			}
			return nil
		}
		if b := g.Journal.Status; b != nil {
			if !g.Abandoned && b.Intent && b.CommentID == 0 {
				return nil, errors.New("unresolved live status creation; owner review required")
			}
			if b.CommentID > 0 {
				if err := add("", b.CommentID); err != nil {
					return nil, err
				}
			}
		}
		for _, r := range g.Journal.Records {
			if r.State != "PUBLISHED" && !g.Abandoned {
				return nil, errors.New("unresolved grant execution; owner review required")
			}
			if err := add(r.TaskID, r.CommentID); err != nil {
				return nil, err
			}
			if r.RemoteID > 0 {
				if err := add("", r.RemoteID); err != nil {
					return nil, err
				}
			}
		}
		for _, r := range g.Journal.Rejections {
			if err := add(r.TaskID, r.CommentID); err != nil {
				return nil, err
			}
		}
	}
	return prior, nil
}
