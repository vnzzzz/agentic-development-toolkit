package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type workspaceAsset struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Usage   string `json:"usage"`
	Git     string `json:"git,omitempty"`
	Rebuild string `json:"rebuild"`
	Bytes   *int64 `json:"bytes"`
}

type workspaceReport struct {
	Repo    string           `json:"repo"`
	Lock    string           `json:"lock"`
	Storage string           `json:"declared_state_storage"`
	Assets  []workspaceAsset `json:"assets"`
}

func workspaceMounts(data string) map[string]string {
	mounts := make(map[string]string)
	decode := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\")
	for _, line := range strings.Split(data, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		fields, tail := strings.Fields(before), strings.Fields(after)
		if ok && len(fields) >= 6 && len(tail) > 0 {
			mounts[decode.Replace(fields[4])] = tail[0]
		}
	}
	return mounts
}

func rebuildHint(path string, mounts map[string]string) string {
	for {
		if kind := mounts[path]; kind != "" {
			if kind == "tmpfs" || kind == "ramfs" {
				return "volatile"
			}
			if path == "/" {
				return "at-risk"
			}
			return "verify-remount"
		}
		if path == "/" || path == "." {
			return "unknown"
		}
		path = filepath.Dir(path)
	}
}

// Git supplies registration metadata only. Never open paths from this list.
func workspaceGit(anchor string) (map[string]string, error) {
	data, err := sessionGit(context.Background(), anchor, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, errors.New("cannot list project worktrees")
	}
	trees := make(map[string]string)
	for _, record := range strings.Split(string(data), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok {
			continue
		}
		trees[path] = "registered"
		for _, field := range fields[1:] {
			key, _, _ := strings.Cut(field, " ")
			if key == "locked" || key == "prunable" {
				trees[path] = key
			}
		}
	}
	if trees[anchor] == "" {
		return nil, errors.New("project anchor is not a registered Git worktree")
	}
	return trees, nil
}

func workspaceInventory(root string, mounts map[string]string) (workspaceReport, error) {
	var report workspaceReport
	inv, grants, err := snapshotInventory(root)
	if err != nil {
		return report, err
	}
	anchor := inv.Workspace
	if real, err := filepath.EvalSymlinks(anchor); err != nil || real != anchor || anchor == "/" || anchor == root {
		return report, errors.New("invalid workspace anchor")
	}
	trees, err := workspaceGit(anchor)
	if err != nil {
		return report, err
	}
	report.Repo, report.Lock, report.Storage = inv.Repo, "locked_or_unavailable", "unknown"
	if lock, err := lockState(root); err == nil {
		lock.Close()
		report.Lock = "idle"
	}
	assets := make(map[string]*workspaceAsset)
	add := func(kind, path, usage string) {
		assets[path] = &workspaceAsset{Kind: kind, Path: path, Usage: usage, Rebuild: rebuildHint(path, mounts)}
	}
	add("state", root, "managed")
	add("worktree", anchor, "anchor")
	for _, g := range grants {
		report.Storage = g.Policy.StateStorage
		for id, record := range g.Journal.Records {
			usage := "unresolved"
			if record.State == "PUBLISHED" {
				usage = "retained"
			} else if g.Abandoned {
				usage = "abandoned"
			}
			add("worktree", filepath.Join(g.Dir, "worktree-"+id), usage)
			add("worktree", filepath.Join(g.Dir, "verify-"+id), usage)
			add("stdout", artifactPath(g.Dir, id), usage)
			add("output", filepath.Join(fileArtifactDir(g.Dir, id), "output"), usage)
		}
	}
	for path, asset := range assets {
		if asset.Kind == "worktree" {
			asset.Git = "unregistered"
			if status := trees[path]; status != "" {
				asset.Git = status
				delete(trees, path)
			}
			for _, name := range []string{".cache", ".pytest_cache", ".ruff_cache", ".mypy_cache"} {
				cache := filepath.Join(path, name)
				if assets[cache] == nil && trees[cache] == "" {
					add("cache", cache, "unknown")
				}
			}
		}
	}
	for path, status := range trees {
		if assets[path] != nil {
			return report, errors.New("Git registration overlaps a managed asset")
		}
		add("worktree", path, "registration-only")
		assets[path].Git = status
		assets[path].Rebuild = "unknown"
	}

	// Partition regular-file sizes by the nearest asset. Skip Git metadata,
	// symlinks, other registered checkouts and unexpected mount boundaries.
	for _, base := range []string{anchor, root} {
		dir, err := os.OpenRoot(base)
		if err != nil {
			return report, err
		}
		err = fs.WalkDir(dir.FS(), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			path := filepath.Join(base, name)
			asset := assets[path]
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if name != "." && d.IsDir() && (d.Name() == ".git" || path == root || path == anchor ||
				(asset != nil && asset.Usage == "registration-only") || (mounts[path] != "" && asset == nil)) {
				return fs.SkipDir
			}
			if d.Name() == ".git" || (!d.IsDir() && !d.Type().IsRegular()) {
				return nil
			}
			if asset != nil {
				if d.IsDir() == (asset.Kind == "stdout" || asset.Kind == "output") {
					return errors.New("unexpected workspace asset type")
				}
				asset.Bytes = new(int64)
			}
			if !d.IsDir() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				for parent := filepath.Dir(path); asset == nil; parent = filepath.Dir(parent) {
					asset = assets[parent]
				}
				*asset.Bytes += info.Size()
			}
			return nil
		})
		dir.Close()
		if err != nil {
			return report, err
		}
	}
	for _, asset := range assets {
		if asset.Bytes != nil || asset.Git != "" && asset.Git != "unregistered" {
			report.Assets = append(report.Assets, *asset)
		}
	}
	sort.Slice(report.Assets, func(i, j int) bool { return report.Assets[i].Path < report.Assets[j].Path })
	return report, nil
}

func workspaceCLI(args []string, out io.Writer) error {
	root := os.Getenv("AGENT_DISPATCHER_STATE_ROOT")
	if root == "" {
		root = defaultSupervisorRoot
	}
	flags := flag.NewFlagSet("workspace", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&root, "state", root, "absolute supervisor state directory")
	asJSON := flags.Bool("json", false, "machine-readable inventory (unchanged by --details)")
	details := flags.Bool("details", false, "list each path with exact bytes and states")
	plain := flags.Bool("plain", false, "disable terminal styling")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(out)
			fmt.Fprintln(out, "Usage: agent-dispatcher workspace [--state ROOT] [--details] [--json] [--plain]")
			flags.PrintDefaults()
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || root == "" {
		return errors.New("invalid workspace arguments")
	}
	data, _ := os.ReadFile("/proc/self/mountinfo")
	report, err := workspaceInventory(root, workspaceMounts(string(data)))
	if err != nil {
		return fmt.Errorf("cannot inventory project; check --state and checkout: %w", err)
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(report)
	}
	return writeWorkspace(out, report, !*plain && summaryTerminal(out), *details)
}

// Display groups, in output order. Checkout and State are shown with their
// location; the remaining groups are aggregated so the line count depends on
// the distinct states present, not on the number of assets.
var workspaceGroupOrder = []string{"Checkout", "State", "Managed worktrees", "Artifacts", "Caches", "Registration only"}

func workspaceGroupName(a workspaceAsset) string {
	switch {
	case a.Kind == "state":
		return "State"
	case a.Kind == "worktree" && a.Usage == "anchor":
		return "Checkout"
	case a.Usage == "registration-only":
		return "Registration only"
	case a.Kind == "worktree":
		return "Managed worktrees"
	case a.Kind == "cache":
		return "Caches"
	default:
		return "Artifacts"
	}
}

// Sum exact integer bytes first; convert to binary units only for display.
func workspaceBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	v, i := float64(n)/1024, 0
	for v >= 1023.95 && i < len(units)-1 {
		v, i = v/1024, i+1
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

var workspaceRank = map[string]int{
	"retained": 1, "unresolved": 2, "abandoned": 3, "managed": 4,
	"registered": 10, "locked": 11, "prunable": 12, "unregistered": 13,
	"verify-remount": 20, "volatile": 21, "at-risk": 22, "unknown": 30,
}

// Values that need attention before relying on or rebuilding a path. They are
// highlighted, never interpreted as safe or unsafe to delete.
var workspaceNotice = map[string]bool{
	"unresolved": true, "abandoned": true, "locked": true, "prunable": true,
	"unregistered": true, "volatile": true, "at-risk": true, "unknown": true,
}

func workspaceCounts(counts map[string]int, accent func(string, string) string) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := workspaceRank[keys[i]], workspaceRank[keys[j]]
		if ri == 0 {
			ri = 100
		}
		if rj == 0 {
			rj = 100
		}
		return ri < rj || ri == rj && keys[i] < keys[j]
	})
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, counts[k])
		if workspaceNotice[k] {
			parts[i] = accent("33", parts[i])
		}
	}
	return strings.Join(parts, " · ")
}

func writeWorkspace(out io.Writer, report workspaceReport, styled, details bool) error {
	var b strings.Builder
	accent := func(code, text string) string { return summaryAccent(styled, code, text) }
	notice := func(text string) string {
		if workspaceNotice[text] {
			return accent("33", text)
		}
		return text
	}
	fmt.Fprintf(&b, "%s  %s\n", accent("1", "Workspace"), report.Repo)
	lock := "idle"
	if report.Lock != "idle" {
		lock = "held or unavailable"
	}

	if details {
		for _, a := range report.Assets {
			size, usage := "—", a.Usage
			if a.Bytes != nil {
				size = fmt.Sprintf("%d B", *a.Bytes)
			}
			if a.Git != "" {
				usage += " · git " + notice(a.Git)
			}
			fmt.Fprintf(&b, "\n  %s  %s  ·  %s  ·  %s\n    %q\n", accent("36", a.Kind), size, usage, notice(a.Rebuild), a.Path)
		}
		fmt.Fprintf(&b, "\n%s  |  execution lock %s  |  state declared %s\n", accent("2", "Local snapshot only"), lock, report.Storage)
		b.WriteString("  Exact file bytes excluding .git; — means not measured.\n")
	} else {
		type group struct {
			count, unknown      int
			bytes               int64
			usage, git, rebuild map[string]int
			assets              []workspaceAsset
		}
		groups := map[string]*group{}
		for _, a := range report.Assets {
			name := workspaceGroupName(a)
			g := groups[name]
			if g == nil {
				g = &group{usage: map[string]int{}, git: map[string]int{}, rebuild: map[string]int{}}
				groups[name] = g
			}
			g.count++
			g.assets = append(g.assets, a)
			if a.Bytes == nil {
				g.unknown++
			} else {
				g.bytes += *a.Bytes
			}
			g.usage[a.Usage]++
			if a.Git != "" {
				g.git[a.Git]++
			}
			g.rebuild[a.Rebuild]++
		}
		sizeText := func(g *group) string {
			switch {
			case g.unknown == 0:
				return workspaceBytes(g.bytes)
			case g.unknown == g.count:
				return fmt.Sprintf("size unknown for %d", g.unknown)
			default:
				return fmt.Sprintf("%s known · size unknown for %d", workspaceBytes(g.bytes), g.unknown)
			}
		}
		b.WriteString("\n")
		for _, name := range workspaceGroupOrder[:2] {
			g := groups[name]
			if g == nil {
				continue
			}
			for _, a := range g.assets {
				size := "size unknown"
				if a.Bytes != nil {
					size = workspaceBytes(*a.Bytes)
				}
				// These two rows are not aggregated, so the row's own Git
				// registration (for example locked) must stay visible here.
				git, extra := "", ""
				if a.Git != "" {
					git = "  ·  git " + notice(a.Git)
				}
				if name == "State" {
					extra = "  ·  declared " + report.Storage
				}
				fmt.Fprintf(&b, "  %s  %s%s  ·  rebuild %s%s\n    %q\n", accent("1", fmt.Sprintf("%-8s", name)), size, git, notice(a.Rebuild), extra, a.Path)
			}
		}
		first := true
		for _, name := range workspaceGroupOrder[2:] {
			g := groups[name]
			if g == nil {
				continue
			}
			if first {
				b.WriteString("\n")
				first = false
			}
			fmt.Fprintf(&b, "  %s  %d  ·  %s\n", accent("1", fmt.Sprintf("%-17s", name)), g.count, sizeText(g))
			if name != "Registration only" {
				fmt.Fprintf(&b, "    usage    %s\n", workspaceCounts(g.usage, accent))
			}
			if len(g.git) > 0 {
				fmt.Fprintf(&b, "    git      %s\n", workspaceCounts(g.git, accent))
			}
			fmt.Fprintf(&b, "    rebuild  %s\n", workspaceCounts(g.rebuild, accent))
		}
		fmt.Fprintf(&b, "\n%s  |  execution lock %s  |  see --details\n", accent("2", "Local snapshot only"), lock)
		b.WriteString("  File bytes excluding .git, summed per group.\n")
	}
	b.WriteString("  The execution lock is momentary; git locked protects a registration.\n")
	b.WriteString("  Neither marks a path safe to delete. Verify mounts and Git before rebuild.\n")
	_, err := io.WriteString(out, b.String())
	return err
}
