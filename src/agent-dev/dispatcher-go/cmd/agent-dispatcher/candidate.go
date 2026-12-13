package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The candidate is local, not a published branch or an acceptance verdict.
// A ref retains the object independently of the dirty task worktree.
type Candidate struct {
	SHA     string `json:"sha,omitempty"`
	Tree    string `json:"tree,omitempty"`
	Ref     string `json:"ref,omitempty"`
	DiffSHA string `json:"diff_sha256,omitempty"`
	Files   int    `json:"changed_files"`
}

func validCandidatePath(path string) bool {
	if path == "" || len(path) > 1024 || filepath.IsAbs(path) ||
		filepath.Clean(path) != path || path == "." || path == ".." || startsOutside(path) ||
		strings.ContainsAny(path, "\x00\r\n\\") {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func validateWritePaths(paths []string) error {
	if len(paths) < 1 || len(paths) > 64 {
		return errors.New("development requires bounded candidate path scope")
	}
	seen := map[string]bool{}
	for _, scope := range paths {
		path := strings.TrimSuffix(scope, "/")
		if !validCandidatePath(path) || strings.ContainsAny(scope, "*?[]") || seen[scope] {
			return errors.New("invalid candidate path scope")
		}
		seen[scope] = true
	}
	return nil
}

func candidatePathAllowed(path string, scopes []string) bool {
	if !validCandidatePath(path) {
		return false
	}
	for _, scope := range scopes {
		if path == scope || (strings.HasSuffix(scope, "/") && strings.HasPrefix(path, scope)) {
			return true
		}
	}
	return false
}

func nulPaths(data []byte) ([]string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, errors.New("invalid Git path output")
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

// Use an alternate index, never the worker's index. The fixed identity is
// explicitly local and does not impersonate the Owner or an App bot.
func candidateGit(ctx context.Context, workspace, index string, args ...string) ([]byte, error) {
	data, code, err := candidateGitExit(ctx, workspace, index, args...)
	if err != nil || code != 0 {
		return nil, errors.New("candidate Git command failed")
	}
	return data, nil
}

func candidateGitExit(ctx context.Context, workspace, index string, args ...string) ([]byte, int, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, -1, err
	}
	env := append(agentEnv(), "GIT_INDEX_FILE="+index, "GIT_LITERAL_PATHSPECS=1",
		"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Dispatcher Candidate", "GIT_AUTHOR_EMAIL=dispatcher@localhost",
		"GIT_COMMITTER_NAME=Dispatcher Candidate", "GIT_COMMITTER_EMAIL=dispatcher@localhost")
	prefix := []string{"--no-optional-locks", "-C", workspace,
		"-c", "core.hooksPath=/dev/null", "-c", "submodule.recurse=false",
		"-c", "core.fsmonitor=false", "-c", "core.splitIndex=false", "-c", "commit.gpgSign=false"}
	return runCommandExit(ctx, 120*time.Second, 16<<20, workspace, env, nil, path, append(prefix, args...)...)
}

// Only regular-file additions, modifications and deletions are exported in
// this initial profile. Inspect every ancestor to reject symlink traversal.
func candidateFileSize(workspace, path string) (int64, error) {
	current := workspace
	parts := strings.Split(path, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil // deletion, checked against the resulting tree
		}
		if err != nil {
			return 0, errors.New("candidate path inspection failed")
		}
		if i < len(parts)-1 {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return 0, errors.New("candidate ancestor is not a directory")
			}
		} else if !info.Mode().IsRegular() || info.Size() > 2<<20 {
			return 0, errors.New("candidate file type or size unsupported")
		} else {
			return info.Size(), nil
		}
	}
	return 0, errors.New("empty candidate path")
}

func buildCandidate(ctx context.Context, p Policy, t Task, scopes []string) (Candidate, error) {
	var out Candidate
	if !sessionMode(p) || !idRE.MatchString(t.ID) || !shaRE.MatchString(t.BaseSHA) ||
		filepath.Base(p.Workspace) != "worktree-"+t.ID || validateWritePaths(scopes) != nil ||
		canonicalDir(filepath.Dir(p.Workspace)) != nil || ctx.Err() != nil {
		return out, errors.New("candidate requires isolated task worktree and local scope")
	}
	head, _, err := workspaceState(ctx, p)
	if err != nil || head != t.BaseSHA {
		return out, errors.New("candidate input identity changed")
	}
	ref, err := sessionGit(ctx, p.Workspace, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(string(ref)) != "HEAD" {
		return out, errors.New("candidate worktree no longer detached")
	}
	// A staged diff alone misses assume-unchanged and skip-worktree flags.
	// Reject nonordinary index entries before inspecting working-tree changes.
	flags, err := sessionGit(ctx, p.Workspace, "-c", "core.fsmonitor=false", "ls-files", "-v", "-z")
	if err != nil {
		return out, err
	}
	names, err := nulPaths(flags)
	if err != nil {
		return out, err
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "H ") {
			return out, errors.New("unsupported worker index flags; review required")
		}
	}
	staged, err := sessionGit(ctx, p.Workspace, "-c", "core.fsmonitor=false", "diff", "--cached", "--ita-visible-in-index", "--name-only", "-z", "--no-renames", t.BaseSHA, "--")
	if err != nil || len(staged) != 0 {
		return out, errors.New("worker changed index; review required")
	}
	changed := map[string]bool{}
	for _, args := range [][]string{
		{"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", t.BaseSHA, "--"},
		{"ls-files", "--others", "--exclude-standard", "-z"},
	} {
		data, err := sessionGit(ctx, p.Workspace, append([]string{"-c", "core.fsmonitor=false", "-c", "core.ignoreStat=false"}, args...)...)
		if err != nil {
			return out, err
		}
		names, err := nulPaths(data)
		if err != nil {
			return out, err
		}
		for _, name := range names {
			if !candidatePathAllowed(name, scopes) {
				return out, errors.New("candidate change outside local scope")
			}
			changed[name] = true
		}
	}
	if len(changed) > 128 {
		return out, errors.New("too many candidate files")
	}
	if len(changed) == 0 {
		return out, nil
	}
	paths := make([]string, 0, len(changed))
	var total int64
	for name := range changed {
		size, err := candidateFileSize(p.Workspace, name)
		if err != nil {
			return out, err
		}
		total += size
		if total > 16<<20 {
			return out, errors.New("candidate file bytes exceed limit")
		}
		paths = append(paths, name)
	}
	sort.Strings(paths)
	temp, err := os.MkdirTemp(filepath.Dir(p.Workspace), ".candidate-index-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(temp)
	index := filepath.Join(temp, "index")
	git := func(args ...string) ([]byte, error) {
		return candidateGit(ctx, p.Workspace, index, args...)
	}
	if _, err := git("read-tree", t.BaseSHA); err != nil {
		return out, err
	}
	if _, err := git(append([]string{"add", "-A", "--"}, paths...)...); err != nil {
		return out, err
	}
	// Verify the actual index delta, not the worker's reported changes.
	raw, err := git("diff", "--cached", "--raw", "--no-abbrev", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", t.BaseSHA, "--")
	if err != nil {
		return out, err
	}
	entries, err := nulPaths(raw)
	if err != nil || len(entries)%2 != 0 || len(entries)/2 != len(paths) {
		return out, errors.New("candidate index does not match observed changes")
	}
	regularMode := func(mode string) bool { return mode == "000000" || mode == "100644" || mode == "100755" }
	var stagedTotal int64
	for i := 0; i < len(entries); i += 2 {
		fields := strings.Fields(strings.TrimPrefix(entries[i], ":"))
		if len(fields) != 5 || !regularMode(fields[0]) || !regularMode(fields[1]) ||
			!changed[entries[i+1]] || !candidatePathAllowed(entries[i+1], scopes) {
			return out, errors.New("unsupported or out-of-scope candidate tree change")
		}
		if fields[1] != "000000" {
			if !shaRE.MatchString(fields[3]) {
				return out, errors.New("invalid staged blob identity")
			}
			kind, err := git("cat-file", "-t", fields[3])
			if err != nil || strings.TrimSpace(string(kind)) != "blob" {
				return out, errors.New("candidate object is not a blob")
			}
			data, err := git("cat-file", "-s", fields[3])
			size, parseErr := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
			if err != nil || parseErr != nil || size < 0 || size > 2<<20 {
				return out, errors.New("staged candidate blob exceeds limit or is unavailable")
			}
			stagedTotal += size
			if stagedTotal > 16<<20 {
				return out, errors.New("staged candidate bytes exceed limit")
			}
		}
		delete(changed, entries[i+1])
	}
	if len(changed) != 0 {
		return out, errors.New("candidate index path mismatch")
	}
	diff, err := git("diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", t.BaseSHA, "--")
	if err != nil || len(diff) == 0 {
		return out, errors.New("candidate diff unavailable")
	}
	tree, err := git("write-tree")
	if err != nil || !shaRE.MatchString(strings.TrimSpace(string(tree))) {
		return out, errors.New("candidate tree unavailable")
	}
	out.Tree = strings.TrimSpace(string(tree))
	commit, err := git("commit-tree", out.Tree, "-p", t.BaseSHA, "-m", "Dispatcher candidate "+t.ID)
	if err != nil || !shaRE.MatchString(strings.TrimSpace(string(commit))) {
		return Candidate{}, errors.New("candidate commit unavailable")
	}
	out.SHA = strings.TrimSpace(string(commit))
	out.Ref = "refs/agent-dispatcher/candidates/" + t.ID
	out.DiffSHA, out.Files = digest(diff), len(paths)
	if ctx.Err() != nil {
		return Candidate{}, ctx.Err()
	}
	// Reject symbolic refs, including dangling ones. --no-deref also
	// prevents a concurrent symbolic ref from redirecting the update.
	// The trusted repository must not have concurrent ref writers in this namespace.
	_, code, err := candidateGitExit(ctx, p.Workspace, index, "symbolic-ref", "-q", out.Ref)
	if err != nil || code != 1 {
		return Candidate{}, errors.New("candidate ref is symbolic or unavailable")
	}
	// No replace, force, branch checkout or push. Retain once by CAS.
	if _, err := git("update-ref", "--no-deref", out.Ref, out.SHA, strings.Repeat("0", 40)); err != nil {
		return Candidate{}, errors.New("candidate ref conflict or unavailable")
	}
	check, err := git("rev-parse", out.Ref, out.Ref+"^", out.Ref+"^{tree}", "HEAD")
	if err != nil || strings.Join(strings.Fields(string(check)), " ") != strings.Join([]string{out.SHA, t.BaseSHA, out.Tree, t.BaseSHA}, " ") {
		return Candidate{}, errors.New("candidate ref readback mismatch")
	}
	return out, nil
}
