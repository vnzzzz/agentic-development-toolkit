package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Timestamps of a file written just now may not distinguish a second write, so
// only state that has been quiet for this long is reused.
const cacheSettle = 2 * time.Second

// Identity of one state file without reading it. The change time also moves on
// a rewrite in place, a mode or owner change and a replacement.
type fileStamp struct {
	present   bool
	dev, ino  uint64
	uid, mode uint32
	size      int64
	mtime     int64
	ctime     int64
}

// The directory itself is included, so an added or removed entry (STOP,
// abandoned.json) changes the stamp even if the known files do not.
type grantStamp struct {
	dir, policy, journal, stop, abandoned fileStamp
}

func stampFile(path string, optional bool) (fileStamp, bool) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return fileStamp{}, optional && errors.Is(err, os.ErrNotExist)
	}
	return fileStamp{present: true, dev: uint64(st.Dev), ino: st.Ino, uid: st.Uid, mode: st.Mode,
		size: st.Size, mtime: st.Mtim.Nano(), ctime: st.Ctim.Nano()}, true
}

func stampGrant(dir string) (grantStamp, bool) {
	var s grantStamp
	for _, f := range []struct {
		to       *fileStamp
		path     string
		optional bool
	}{
		{&s.dir, dir, false},
		{&s.policy, filepath.Join(dir, "policy.json"), false},
		{&s.journal, filepath.Join(dir, "journal.json"), false},
		{&s.stop, filepath.Join(dir, "STOP"), true},
		{&s.abandoned, filepath.Join(dir, "abandoned.json"), true},
	} {
		stamp, ok := stampFile(f.path, f.optional)
		if !ok {
			return grantStamp{}, false
		}
		*f.to = stamp
	}
	return s, true
}

// A change time in the future, as after a clock change, is never settled: such
// a grant is simply verified in full every time.
func (s grantStamp) settledBefore(t time.Time) bool {
	for _, f := range []fileStamp{s.dir, s.policy, s.journal, s.stop, s.abandoned} {
		if f.present && f.ctime >= t.UnixNano() {
			return false
		}
	}
	return true
}

type cachedGrant struct {
	policySHA string
	stamp     grantStamp
	grant     retainedGrant
}

// Verified finished grants of one running Supervisor. It is never persisted and
// grants no authority: only a grant that can no longer execute is kept, and any
// difference on disk sends it back through the full check. A nil cache verifies
// everything, which is what every command other than the Supervisor does.
type grantCache struct {
	settle  time.Duration
	entries map[string]cachedGrant
}

func newGrantCache() *grantCache {
	return &grantCache{settle: cacheSettle, entries: map[string]cachedGrant{}}
}

func (c *grantCache) lookup(entry grantEntry, dir string) (retainedGrant, bool) {
	if c == nil {
		return retainedGrant{}, false
	}
	known, ok := c.entries[entry.ID]
	if !ok {
		return retainedGrant{}, false
	}
	if stamp, ok := stampGrant(dir); !ok || stamp != known.stamp || entry.PolicySHA != known.policySHA {
		delete(c.entries, entry.ID)
		return retainedGrant{}, false
	}
	return known.grant, true
}

// Taken before the files are read, so a change during verification shows up as
// a difference in store.
func (c *grantCache) stamp(dir string) (grantStamp, bool) {
	if c == nil {
		return grantStamp{}, false
	}
	return stampGrant(dir)
}

func (c *grantCache) store(entry grantEntry, before grantStamp, g retainedGrant) {
	if openGrant(g) {
		return
	}
	after, ok := stampGrant(g.Dir)
	if !ok || after != before || !after.settledBefore(time.Now().Add(-c.settle)) {
		return
	}
	c.entries[entry.ID] = cachedGrant{policySHA: entry.PolicySHA, stamp: after, grant: compactGrant(g)}
}

// Forget grants that left the inventory, and everything after an inconsistency.
func (c *grantCache) retain(listed map[string]bool, consistent bool) {
	if c == nil {
		return
	}
	maps.DeleteFunc(c.entries, func(id string, _ cachedGrant) bool { return !consistent || !listed[id] })
}

// What later decisions read from a finished grant: replay identities, resolved
// states, consumption and the route. Results and profiles stay on disk, so
// memory does not grow with their size. The digest of a compact journal is not
// the digest of the retained one; commands that need it read without a cache.
func compactGrant(g retainedGrant) retainedGrant {
	p, j := g.Policy, g.Journal
	small := &Journal{Version: j.Version, PolicySHA: j.PolicySHA, DynamicItems: j.DynamicItems,
		Records: make(map[string]Record, len(j.Records))}
	for id, r := range j.Records {
		small.Records[id] = Record{TaskID: r.TaskID, CommentID: r.CommentID, State: r.State, RemoteID: r.RemoteID}
	}
	if len(j.Rejections) > 0 {
		small.Rejections = make(map[int64]Rejection, len(j.Rejections))
		for id, r := range j.Rejections {
			small.Rejections[id] = Rejection{CommentID: r.CommentID, TaskID: r.TaskID}
		}
	}
	if j.Status != nil {
		small.Status = &StatusBinding{Intent: j.Status.Intent, CommentID: j.Status.CommentID}
	}
	g.Policy = Policy{Version: p.Version, GrantID: p.GrantID, Repo: p.Repo, Workspace: p.Workspace, Issue: p.Issue,
		Author: p.Author, Publisher: p.Publisher, After: p.After, Expires: p.Expires, MaxTasks: p.MaxTasks}
	g.Journal = small
	return g
}
