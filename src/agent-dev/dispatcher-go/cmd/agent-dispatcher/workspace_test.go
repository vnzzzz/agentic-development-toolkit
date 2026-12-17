package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestWorkspaceInventory(t *testing.T) {
	g, head := artifactFixture(t)
	p, j := g.Policy, g.Journal
	root := filepath.Dir(g.Dir)
	ctx := context.Background()
	first := artifactComment(t, p, head, "produce", taskID, 101, "", "")
	api := &fakeRemote{p: p, list: []Comment{first}}
	if worked, err := runCycle(ctx, g.Dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("producer failed", err)
	}
	work := filepath.Join(g.Dir, "worktree-"+taskID)
	cache := filepath.Join(work, ".cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "data"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(cache, "loop")); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "other checkout")
	if _, err := sessionGit(ctx, p.Workspace, "worktree", "add", "--detach", "--lock", "--", external, head); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		files := map[string]string{}
		for _, base := range []string{root, p.Workspace, external} {
			err := filepath.Walk(base, func(path string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				files[path] = info.Mode().String() + info.ModTime().String()
				if info.Mode().IsRegular() {
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					files[path] += digest(data)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return files
	}
	before := snapshot()
	lock, err := lockState(root)
	if err != nil {
		t.Fatal(err)
	}
	mounts := map[string]string{"/": "overlay", root: "ext4", cache: "tmpfs"}
	report, err := workspaceInventory(root, mounts)
	lock.Close()
	if err != nil || report.Lock != "locked_or_unavailable" || report.Storage != "persistent" {
		t.Fatal(report, err)
	}
	items := map[string]workspaceAsset{}
	for _, a := range report.Assets {
		items[a.Path] = a
	}
	stdout := items[artifactPath(g.Dir, taskID)]
	if len(items) != 6 || items[external].Git != "locked" || items[external].Bytes != nil ||
		items[p.Workspace].Rebuild != "at-risk" || items[root].Rebuild != "verify-remount" ||
		items[work].Git != "registered" || items[work].Usage != "retained" || items[work].Bytes == nil ||
		stdout.Kind != "stdout" || stdout.Bytes == nil || *stdout.Bytes != int64(len("private-fixture-bytes")) ||
		items[cache].Rebuild != "volatile" || items[cache].Bytes == nil || *items[cache].Bytes != 3 {
		t.Fatalf("unexpected inventory: %+v", report.Assets)
	}
	var out bytes.Buffer
	if err := workspaceCLI([]string{"--state", root, "--json"}, &out); err != nil ||
		json.Unmarshal(out.Bytes(), &report) != nil || report.Lock != "idle" || strings.Contains(out.String(), "private-fixture-bytes") {
		t.Fatal("unexpected JSON", err)
	}
	out.Reset()
	if err := workspaceCLI([]string{"--state", root, "--plain"}, &out); err != nil ||
		!strings.Contains(out.String(), "git locked") || strings.ContainsAny(out.String(), "\x1b") {
		t.Fatal("unexpected plain output", err)
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("inventory changed workspace or state")
	}
}

func TestWorkspaceMounts(t *testing.T) {
	mounts := workspaceMounts("12 1 8:2 / /my\\040work rw shared:1 - ext4 /dev/vda rw\n")
	if rebuildHint("/my work/repo", mounts) != "verify-remount" || rebuildHint("/my workspace", mounts) != "unknown" {
		t.Fatal(mounts)
	}
}
