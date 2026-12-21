package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
	// JSON keeps the inventory structure and values, with or without --details,
	// and carries no decoration or guidance text.
	data, _ := os.ReadFile("/proc/self/mountinfo")
	want, err := workspaceInventory(root, workspaceMounts(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	for _, args := range [][]string{{"--json"}, {"--json", "--details"}, {"--json", "--plain"}} {
		out.Reset()
		if err := workspaceCLI(append([]string{"--state", root}, args...), &out); err != nil ||
			strings.TrimSpace(out.String()) != string(wantJSON) || strings.Contains(out.String(), "Local snapshot") {
			t.Fatalf("unexpected JSON for %v: %v %s", args, err, out.String())
		}
	}
	out.Reset()
	if err := workspaceCLI([]string{"--state", root, "--plain"}, &out); err != nil ||
		!strings.Contains(out.String(), "Registration only  1  ·  size unknown for 1") ||
		!strings.Contains(out.String(), "    git      locked 1\n") || strings.Contains(out.String(), external) ||
		!strings.Contains(out.String(), fmt.Sprintf("%-17s  1  ·  3 B\n", "Caches")) || strings.ContainsAny(out.String(), "\x1b") {
		t.Fatal("unexpected plain output", err, out.String())
	}
	// The real checkout's own Git registration is part of the default view.
	if line := workspaceLine(out.String(), "  Checkout"); !strings.Contains(line, "  ·  git registered  ·  rebuild ") {
		t.Fatalf("checkout line lost its Git status: %q", line)
	}
	out.Reset()
	if err := workspaceCLI([]string{"--state", root, "--plain", "--details"}, &out); err != nil ||
		!strings.Contains(out.String(), "git locked") || !strings.Contains(out.String(), "3 B") ||
		!strings.Contains(out.String(), external) || strings.ContainsAny(out.String(), "\x1b") {
		t.Fatal("unexpected details output", err, out.String())
	}
	out.Reset()
	if err := workspaceCLI([]string{"--help"}, &out); err != nil ||
		!strings.Contains(out.String(), "[--details]") || !strings.Contains(out.String(), "-details") {
		t.Fatal("unexpected help", err, out.String())
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("inventory changed workspace or state")
	}
}

// workspaceSynthetic builds a report with the same classification for any
// size: managed and registration-only counts must be at least 3 each.
func workspaceSynthetic(managed, regOnly int) workspaceReport {
	n := func(v int64) *int64 { return &v }
	r := workspaceReport{Repo: "owner/repo", Lock: "locked_or_unavailable", Storage: "persistent"}
	r.Assets = append(r.Assets,
		workspaceAsset{Kind: "worktree", Path: "/w/repo", Usage: "anchor", Git: "registered", Rebuild: "at-risk", Bytes: n(5 << 20)},
		workspaceAsset{Kind: "state", Path: "/s/sup", Usage: "managed", Rebuild: "verify-remount", Bytes: n(4096)},
		workspaceAsset{Kind: "cache", Path: "/w/repo/.cache", Usage: "unknown", Rebuild: "volatile", Bytes: n(0)})
	usages, gits := []string{"retained", "unresolved", "abandoned"}, []string{"registered", "locked", "prunable"}
	for i := 0; i < managed; i++ {
		dir := fmt.Sprintf("/s/sup/grant-%02d", i)
		var size *int64
		if gits[i%3] != "prunable" {
			size = n(int64(1500 * (i + 1)))
		}
		r.Assets = append(r.Assets,
			workspaceAsset{Kind: "worktree", Path: dir + "/worktree-t", Usage: usages[i%3], Git: gits[i%3], Rebuild: "verify-remount", Bytes: size},
			workspaceAsset{Kind: "stdout", Path: dir + "/stdout-t", Usage: usages[i%3], Rebuild: "verify-remount", Bytes: n(int64(i))},
			workspaceAsset{Kind: "output", Path: dir + "/out-t/output", Usage: usages[i%3], Rebuild: "verify-remount", Bytes: n(0)})
	}
	for i := 0; i < regOnly; i++ {
		r.Assets = append(r.Assets, workspaceAsset{Kind: "worktree", Path: fmt.Sprintf("/x/reg-%02d", i), Usage: "registration-only", Git: gits[i%3], Rebuild: "unknown"})
	}
	return r
}

func TestWorkspaceCompactView(t *testing.T) {
	render := func(r workspaceReport, styled, details bool) string {
		var out bytes.Buffer
		if err := writeWorkspace(&out, r, styled, details); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	few, many := workspaceSynthetic(3, 3), workspaceSynthetic(19, 51)
	fewText, manyText := render(few, false, false), render(many, false, false)
	t.Logf("few:\n%s\nmany:\n%s", fewText, manyText)
	if strings.Count(fewText, "\n") != strings.Count(manyText, "\n") {
		t.Fatalf("compact view grows with asset count:\n%s\n%s", fewText, manyText)
	}
	for _, line := range strings.Split(manyText, "\n") {
		if len([]rune(line)) > 80 {
			t.Fatalf("line exceeds 80 columns: %q", line)
		}
	}
	if !strings.HasPrefix(manyText, "Workspace  owner/repo\n\n  Checkout  5.0 MiB  ·  git registered  ·  rebuild at-risk\n    \"/w/repo\"\n  State     4.0 KiB") ||
		strings.Contains(manyText, "/x/reg-") || strings.Contains(manyText, "grant-") {
		t.Fatalf("checkout and state must lead; aggregated paths stay in --details:\n%s", manyText)
	}

	// Totals must match the per-asset JSON values, summed as integer bytes.
	var decoded workspaceReport
	data, _ := json.Marshal(many)
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	type tally struct {
		count, unknown int
		bytes          int64
	}
	sums := map[string]*tally{}
	for _, a := range decoded.Assets {
		name := workspaceGroupName(a)
		if sums[name] == nil {
			sums[name] = &tally{}
		}
		sums[name].count++
		if a.Bytes == nil {
			sums[name].unknown++
		} else {
			sums[name].bytes += *a.Bytes
		}
	}
	managed := sums["Managed worktrees"]
	if managed.count != 19 || managed.unknown != 6 || sums["Registration only"].count != 51 || sums["Artifacts"].count != 38 {
		t.Fatalf("unexpected synthetic tallies: %+v", sums)
	}
	for _, want := range []string{
		fmt.Sprintf("Managed worktrees  19  ·  %s known · size unknown for 6\n", workspaceBytes(managed.bytes)),
		"    usage    retained 7 · unresolved 6 · abandoned 6\n",
		"    git      registered 7 · locked 6 · prunable 6\n",
		fmt.Sprintf("%-17s  38  ·  %s\n", "Artifacts", workspaceBytes(sums["Artifacts"].bytes)),
		fmt.Sprintf("%-17s  1  ·  0 B\n", "Caches"),
		"Registration only  51  ·  size unknown for 51\n    git      registered 17 · locked 17 · prunable 17\n    rebuild  unknown 51\n",
		"execution lock held or unavailable",
	} {
		if !strings.Contains(manyText, want) {
			t.Fatalf("missing %q in:\n%s", want, manyText)
		}
	}

	// Details lists every path with exact bytes or an explicit unknown.
	details := render(many, false, true)
	for _, a := range decoded.Assets {
		size := "—"
		if a.Bytes != nil {
			size = fmt.Sprintf("%d B", *a.Bytes)
		}
		if !strings.Contains(details, fmt.Sprintf("  %s  %s  ·  ", a.Kind, size)) || !strings.Contains(details, fmt.Sprintf("    %q\n", a.Path)) {
			t.Fatalf("details missing %+v", a)
		}
	}
	if strings.Count(details, "\n    \"") != len(decoded.Assets) {
		t.Fatal("details path count mismatch")
	}

	// Styling only decorates; the plain text is identical once removed.
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	for _, d := range []bool{false, true} {
		styled := render(many, true, d)
		if !strings.Contains(styled, "\x1b[") || ansi.ReplaceAllString(styled, "") != render(many, false, d) {
			t.Fatal("styled output differs from plain beyond escapes")
		}
	}
}

func workspaceLine(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// The checkout row is never folded into a group, so its own Git registration
// (a locked or prunable checkout in particular) must stay visible in the
// default view regardless of how many other paths exist.
func TestWorkspaceCheckoutGitStatus(t *testing.T) {
	for _, status := range []string{"registered", "locked", "prunable"} {
		for _, n := range []int{3, 19} {
			r := workspaceSynthetic(n, n)
			r.Assets[0].Git = status
			var plain, styled bytes.Buffer
			if err := writeWorkspace(&plain, r, false, false); err != nil {
				t.Fatal(err)
			}
			if err := writeWorkspace(&styled, r, true, false); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("  Checkout  5.0 MiB  ·  git %s  ·  rebuild at-risk", status)
			if got := workspaceLine(plain.String(), "  Checkout"); got != want {
				t.Fatalf("%s/%d: checkout line = %q, want %q", status, n, got, want)
			}
			// Only the state row, which has no Git registration, omits it.
			if line := workspaceLine(plain.String(), "  State"); strings.Contains(line, "git ") {
				t.Fatalf("state row must not report Git status: %q", line)
			}
			// registered is routine; locked and prunable are highlighted like the
			// aggregated rows.
			if got, want := strings.Contains(styled.String(), "git \x1b[33m"+status+"\x1b[0m"), status != "registered"; got != want {
				t.Fatalf("%s/%d: highlighted = %v, want %v:\n%s", status, n, got, want, styled.String())
			}
		}
	}
}

func TestWorkspaceBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB",
		1048575: "1.0 MiB", 5 << 20: "5.0 MiB", 3 << 30: "3.0 GiB", 1 << 62: "4.0 EiB"} {
		if got := workspaceBytes(n); got != want {
			t.Fatalf("workspaceBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestWorkspaceMounts(t *testing.T) {
	mounts := workspaceMounts("12 1 8:2 / /my\\040work rw shared:1 - ext4 /dev/vda rw\n")
	if rebuildHint("/my work/repo", mounts) != "verify-remount" || rebuildHint("/my workspace", mounts) != "unknown" {
		t.Fatal(mounts)
	}
}
