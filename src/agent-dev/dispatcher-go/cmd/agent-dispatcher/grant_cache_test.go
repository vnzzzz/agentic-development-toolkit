package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Later than the granularity of file timestamps.
func settleFiles() { time.Sleep(20 * time.Millisecond) }

func readCached(t *testing.T, root string, cache *grantCache) ([]retainedGrant, error) {
	t.Helper()
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	_, grants, err := readInventoryWith(root, cache)
	return grants, err
}

// Every decision over history is the same with and without the cache.
func TestGrantCacheDecisionsMatchFullVerification(t *testing.T) {
	f := newAutoFixture(t, true)
	cache := &grantCache{entries: map[string]cachedGrant{}}
	compare := func(when string, cached int) {
		t.Helper()
		settleFiles()
		for range 2 { // the first read may still fill the cache
			if _, err := readCached(t, f.root, cache); err != nil {
				t.Fatal(when, err)
			}
		}
		if len(cache.entries) != cached {
			t.Fatalf("%s: %d grants cached, want %d", when, len(cache.entries), cached)
		}
		fast, err := readCached(t, f.root, cache)
		if err != nil {
			t.Fatal(when, err)
		}
		full := f.grants()
		a, err := readAuto(f.root)
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range []time.Time{time.Now(), a.Expires.Add(time.Second)} {
			want, err1 := evaluateAuto(f.root, a, full, at)
			got, err2 := evaluateAuto(f.root, a, fast, at)
			if err1 != nil || err2 != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: budget %+v, want %+v (%v %v)", when, got, want, err2, err1)
			}
			if activeGrants(fast, at) != activeGrants(full, at) {
				t.Fatal(when, "active slots differ")
			}
		}
		for _, current := range []string{"", full[len(full)-1].Policy.GrantID} {
			want, err1 := grantHistory(full, current)
			got, err2 := grantHistory(fast, current)
			if (err1 == nil) != (err2 == nil) || !reflect.DeepEqual(got, want) {
				t.Fatal(when, "replay history differs", err1, err2)
			}
		}
		if renewalWatermark(fast, f.p.Issue) != renewalWatermark(full, f.p.Issue) {
			t.Fatal(when, "comment lower bound differs")
		}
	}

	first := f.authorize(deadline(), 4, autoLimits{TotalTasks: 12, TotalItems: 6})
	compare("active grant", 0)
	f.consume(first, 4, 3)
	compare("finished grant", 1)
	for _, r := range cache.entries[first].grant.Journal.Records {
		if r.Body != "" || r.TaskID == "" || r.RemoteID == 0 {
			t.Fatalf("not compact, or without replay identity: %+v", r)
		}
	}
	second, err := replenishGrants(f.root, cache)
	if err != nil || second == "" {
		t.Fatal("issuance from the cache", second, err)
	}
	compare("reissued", 1)

	// An abandoned grant is finished history as well.
	g := f.grant(second)
	if err := transition(g.Dir, g.Journal, Record{TaskID: taskID, CommentID: 9001, TaskSHA: digest([]byte("task")), State: "UNCERTAIN", Outcome: "EXECUTION_UNCERTAIN"}); err != nil {
		t.Fatal(err)
	}
	compare("unresolved", 1)
	if err := revokeGrant(f.root, second); err != nil {
		t.Fatal(err)
	}
	compare("revoked but unresolved", 1)
	if err := abandonLocked(f.grant(second), mustDigest(t, f.grant(second))); err != nil {
		t.Fatal(err)
	}
	compare("abandoned", 2)
}

func TestGrantCacheDetectsEveryChange(t *testing.T) {
	policy := func(dir string) string { return filepath.Join(dir, "policy.json") }
	for name, tc := range map[string]struct {
		change func(root, dir string) error
		broken bool
	}{
		"policy mode":     {func(_, dir string) error { return os.Chmod(policy(dir), 0644) }, true},
		"directory mode":  {func(_, dir string) error { return os.Chmod(dir, 0755) }, true},
		"directory moved": {func(root, dir string) error { return os.Rename(dir, filepath.Join(root, "moved")) }, true},
		"journal link": {func(_, dir string) error {
			path := filepath.Join(dir, "journal.json")
			if err := os.Rename(path, path+".real"); err != nil {
				return err
			}
			return os.Symlink(path+".real", path)
		}, true},
		"rewrite in place with the old modification time": {func(_, dir string) error {
			info, err := os.Stat(policy(dir))
			if err != nil {
				return err
			}
			data, err := os.ReadFile(policy(dir))
			if err != nil {
				return err
			}
			data[len(data)/2] ^= 1
			if err := os.WriteFile(policy(dir), data, 0600); err != nil {
				return err
			}
			return os.Chtimes(policy(dir), info.ModTime(), info.ModTime())
		}, true},
		"abandonment": {func(_, dir string) error {
			return writeNew(filepath.Join(dir, "abandoned.json"), []byte("{}"))
		}, true},
		"inventory digest": {func(root, _ string) error {
			i, err := readInventoryIndex(root)
			if err != nil {
				return err
			}
			i.Grants[0].PolicySHA = strings.Repeat("0", 64)
			return saveInventory(root, i)
		}, true},
		"unregistered grant": {func(root, _ string) error {
			return os.Mkdir(grantDir(root, strings.Repeat("d", 32)), 0700)
		}, true},
		"same content replaced": {func(_, dir string) error {
			data, err := os.ReadFile(policy(dir))
			if err != nil {
				return err
			}
			return replacePrivate(policy(dir), data)
		}, false},
		"STOP removed": {func(_, dir string) error { return os.Remove(filepath.Join(dir, "STOP")) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			root, _, id, _ := grantFixture(t)
			if err := revokeGrant(root, id); err != nil {
				t.Fatal(err)
			}
			settleFiles()
			cache := &grantCache{entries: map[string]cachedGrant{}}
			if _, err := readCached(t, root, cache); err != nil || len(cache.entries) != 1 {
				t.Fatal("fixture not cached", len(cache.entries), err)
			}
			settleFiles()
			dir := grantDir(root, id)
			if err := tc.change(root, dir); err != nil {
				t.Fatal(err)
			}
			got, gotErr := readCached(t, root, cache)
			want, wantErr := readCached(t, root, nil)
			if (gotErr != nil) != tc.broken || !reflect.DeepEqual(gotErr, wantErr) {
				t.Fatalf("cached: %v, full: %v", gotErr, wantErr)
			}
			if tc.broken {
				if len(cache.entries) != 0 {
					t.Fatal("cache kept after an inconsistency")
				}
				return
			}
			// The changed grant was read in full again, not taken from memory.
			if !reflect.DeepEqual(got, want) || openGrant(got[0]) != openGrant(want[0]) {
				t.Fatal("stale grant returned")
			}
			if openGrant(got[0]) && len(cache.entries) != 0 {
				t.Fatal("grant that can run again kept in the cache")
			}
		})
	}
}

func TestGrantCacheWaitsForQuietState(t *testing.T) {
	root, _, id, _ := grantFixture(t)
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	cache := newGrantCache()
	cache.settle = time.Hour
	if _, err := readCached(t, root, cache); err != nil || len(cache.entries) != 0 {
		t.Fatal("state written just now was cached", err)
	}
	if newGrantCache().settle != cacheSettle || cacheSettle < time.Second {
		t.Fatal("Supervisor cache does not wait")
	}
}

// Opt-in measurement, not a pass/fail limit:
// AGENT_DISPATCHER_SCALE=1 go test -run TestGrantHistoryScale -v ./cmd/agent-dispatcher
func TestGrantHistoryScale(t *testing.T) {
	if os.Getenv("AGENT_DISPATCHER_SCALE") == "" {
		t.Skip("set AGENT_DISPATCHER_SCALE=1 to measure")
	}
	root, p, id, _ := grantFixture(t)
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	retained := 1
	for _, n := range []int{32, 128, 512, 1024} {
		seedGrants(t, root, p, n-retained, true)
		retained = n
		settleFiles()
		cache := &grantCache{entries: map[string]cachedGrant{}}
		measure := func(c *grantCache) time.Duration {
			start := time.Now()
			if grants, err := readCached(t, root, c); err != nil || len(grants) != n {
				t.Fatal(len(grants), err)
			}
			return time.Since(start)
		}
		full, fill := measure(nil), measure(cache)
		if len(cache.entries) != n {
			t.Fatal("not cached", len(cache.entries))
		}
		reuse := measure(cache)
		var out bytes.Buffer
		start := time.Now()
		if err := summaryCLI([]string{"--state", root}, &out); err != nil {
			t.Fatal(err)
		}
		t.Logf("%4d grants: full %v, filling the cache %v, reused %v, summary %v", n, full, fill, reuse, time.Since(start))
	}
}
