package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const maxGrants = 32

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

// Enrollment and inventory snapshots share a separate lock. The supervisor
// retains its execution lock, so enrollment does not rewrite an active policy.
func readInventory(root string) (grantInventory, []retainedGrant, error) {
	var i grantInventory
	if err := canonicalDir(root); err != nil {
		return i, nil, err
	}
	data, err := readPrivate(filepath.Join(root, "inventory.json"), 65536)
	if err != nil {
		return i, nil, err
	}
	if err := decodeStrict(data, &i); err != nil || i.Version != 1 ||
		!grantIDRE.MatchString(i.Identity) || !repoRE.MatchString(i.Repo) ||
		!filepath.IsAbs(i.Workspace) || filepath.Clean(i.Workspace) != i.Workspace ||
		i.Author < 1 || i.Publisher < 1 || i.Author == i.Publisher ||
		i.Grants == nil || len(i.Grants) > maxGrants {
		return i, nil, errors.New("invalid supervisor inventory")
	}
	seen := map[string]bool{}
	grants := make([]retainedGrant, 0, len(i.Grants))
	for _, entry := range i.Grants {
		if !grantIDRE.MatchString(entry.ID) || seen[entry.ID] {
			return i, nil, errors.New("invalid grant identity")
		}
		seen[entry.ID] = true
		dir := filepath.Join(root, "grant-"+entry.ID)
		p, j, err := loadHistory(dir)
		if err != nil || p.GrantID != entry.ID || !i.matches(p) || j.PolicySHA != entry.PolicySHA {
			return i, nil, errors.New("retained grant missing, invalid or changed")
		}
		g := retainedGrant{Dir: dir, Policy: p, Journal: j}
		g.Abandoned, err = readGrantAbandonment(g)
		if err != nil {
			return i, nil, err
		}
		grants = append(grants, g)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return i, nil, err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "grant-") && !seen[strings.TrimPrefix(entry.Name(), "grant-")] {
			return i, nil, errors.New("unregistered grant state; owner review required")
		}
	}
	return i, grants, nil
}

// For Owner commands that must not fail only because the Supervisor, which
// holds this lock briefly, happened to be reading or issuing.
func lockInventoryWait(root string) (*os.File, error) {
	for attempt := 0; ; attempt++ {
		lock, err := lockNamedState(root, "inventory.lock")
		if !errors.Is(err, errDispatcherLocked) || attempt == 50 {
			return lock, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func snapshotInventory(root string) (grantInventory, []retainedGrant, error) {
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		return grantInventory{}, nil, err
	}
	defer lock.Close()
	return readInventory(root)
}

// Commit the inventory only after the complete grant directory is durable.
// A crash between these writes is detectable as unregistered state.
func saveInventory(root string, i grantInventory) error {
	path := filepath.Join(root, "inventory.json")
	if err := privateInfo(path, 0600, false); err != nil {
		return err
	}
	data, err := json.Marshal(i)
	if err != nil || len(data) > 65536 {
		return errors.New("invalid inventory size")
	}
	return replacePrivate(path, data)
}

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
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(root)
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
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	i, _, err := readInventory(root)
	if err != nil {
		return "", err
	}
	return enrollGrantLocked(root, i, p)
}

// Caller holds inventory.lock throughout validation and enrollment.
func enrollGrantLocked(root string, i grantInventory, p Policy) (string, error) {
	id, err := randomGrantID()
	if err != nil {
		return "", err
	}
	if err := enrollGrantAs(root, i, p, id); err != nil {
		return "", err
	}
	return id, nil
}

// id must be fresh: initState refuses an existing grant directory.
func enrollGrantAs(root string, i grantInventory, p Policy, id string) error {
	if p.GrantID != "" || !i.matches(p) || len(i.Grants) >= maxGrants {
		return errors.New("grant outside supervisor identity or capacity")
	}
	if supervisorStopped(root) {
		return errors.New("supervisor stopped; owner recovery required")
	}
	p.GrantID = id
	dir := filepath.Join(root, "grant-"+id)
	if err := checkPolicy(dir, p); err != nil {
		return err
	}
	if err := initState(dir, p); err != nil {
		return err
	}
	_, j, err := loadHistory(dir)
	if err != nil {
		return err
	}
	i.Grants = append(i.Grants, grantEntry{ID: id, PolicySHA: j.PolicySHA})
	return saveInventory(root, i)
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
