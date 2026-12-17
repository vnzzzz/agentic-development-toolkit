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
	asJSON := flags.Bool("json", false, "machine-readable inventory")
	plain := flags.Bool("plain", false, "disable terminal styling")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(out, "Usage: agent-dispatcher workspace [--state ROOT] [--json] [--plain]")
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
	style := !*plain && summaryTerminal(out)
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s  ·  lock %s  ·  state declared %s\n", summaryAccent(style, "1", "Workspace"), report.Repo, report.Lock, report.Storage)
	for _, a := range report.Assets {
		size, usage := "—", a.Usage
		if a.Bytes != nil {
			size = fmt.Sprintf("%d B", *a.Bytes)
		}
		if a.Git != "" {
			usage += " · git " + a.Git
		}
		fmt.Fprintf(&b, "\n%s  %s  ·  %s  ·  %s\n  %q\n", summaryAccent(style, "36", a.Kind), size, usage, a.Rebuild, a.Path)
	}
	b.WriteString("\nExclusive file bytes, excluding .git. Verify mounts and Git metadata before rebuild.\n")
	_, err = io.WriteString(out, b.String())
	return err
}
