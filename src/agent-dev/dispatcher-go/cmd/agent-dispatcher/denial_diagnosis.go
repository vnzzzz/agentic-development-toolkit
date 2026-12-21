package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Fixed states of the retained task worktree. UNVERIFIABLE is never "no
// changes": it means the inspection could not establish what is there.
const (
	workspaceChangesRetained = "CHANGES_RETAINED"
	workspaceNoChanges       = "NO_CHANGES"
	workspaceUnverifiable    = "UNVERIFIABLE"
	workspaceMissing         = "WORKSPACE_MISSING"
)

const inspectionTimeout = 30 * time.Second

// A nil count is unknown, not zero.
type workspaceChanges struct {
	State     string `json:"state"`
	Commits   *int   `json:"commits"`
	Staged    *int   `json:"staged"`
	Unstaged  *int   `json:"unstaged"`
	Untracked *int   `json:"untracked"`
	// Ignored files are neither counted as changes nor preserved.
	Ignored *int `json:"ignored"`
}

type deniedTools struct {
	Recorded bool           `json:"recorded"`
	Total    int            `json:"total,omitempty"`
	Tools    map[string]int `json:"tools,omitempty"`
	Partial  bool           `json:"partial,omitempty"`
}

// Local, read-only view of one PERMISSION_DENIED record. It reports what the
// CLI recorded and what is on disk now; it never infers why a request was
// denied, what ran before it or whether anything was validated. The path and
// start commit are for the terminal only and are never serialized: they derive
// from the state root, grant and task, and JSON status stays free of paths.
type permissionDiagnosis struct {
	TaskID    string           `json:"task_id"`
	Denied    deniedTools      `json:"denied"`
	Workspace workspaceChanges `json:"workspace"`

	worktree string
	base     string
}

func diagnosePermissionDenial(ctx context.Context, g retainedGrant, r Record) *permissionDiagnosis {
	d := &permissionDiagnosis{TaskID: r.TaskID, worktree: filepath.Join(g.Dir, "worktree-"+r.TaskID)}
	if e := r.PermissionDenial; e != nil {
		d.Denied = deniedTools{Recorded: true, Total: e.Total, Tools: maps.Clone(e.Tools), Partial: e.Partial}
		d.base = e.BaseSHA
	}
	d.Workspace = inspectTaskWorktree(ctx, d.worktree, d.base)
	return d
}

// Read-only: Git runs without optional locks (so the index is never
// refreshed on disk), nothing is created, and no ref or file is touched. The
// worktree is trusted only when it is the real, non-symlinked checkout Git
// itself reports; anything else is UNVERIFIABLE, never "no changes".
func inspectTaskWorktree(ctx context.Context, work, base string) workspaceChanges {
	unverifiable := workspaceChanges{State: workspaceUnverifiable}
	info, err := os.Lstat(work)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return workspaceChanges{State: workspaceMissing}
	case err != nil || !info.IsDir():
		return unverifiable
	}
	if real, err := filepath.EvalSymlinks(work); err != nil || real != work {
		return unverifiable
	}
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	top, err := sessionGit(ctx, work, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(string(top)) != work {
		return unverifiable
	}
	status, err := sessionGit(ctx, work, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil {
		return unverifiable
	}
	staged, unstaged, untracked, ignored, ok := countPorcelain(status)
	if !ok {
		return unverifiable
	}
	c := workspaceChanges{Staged: &staged, Unstaged: &unstaged, Untracked: &untracked, Ignored: &ignored}
	// The symmetric difference also counts a HEAD moved away from the start.
	// Without a recorded start commit the commit difference is unknown.
	if shaRE.MatchString(base) {
		if out, err := sessionGit(ctx, work, "rev-list", "--count", base+"...HEAD"); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil && n >= 0 {
				c.Commits = &n
			}
		}
	}
	switch {
	case positive(c.Commits) || staged > 0 || unstaged > 0 || untracked > 0:
		c.State = workspaceChangesRetained
	case c.Commits != nil:
		c.State = workspaceNoChanges
	default:
		c.State = workspaceUnverifiable
	}
	return c
}

func positive(n *int) bool { return n != nil && *n > 0 }

// Counts files per category from `status --porcelain=v1 -z`: a staged and an
// unstaged edit of one file count in both; an unmerged path counts as
// unstaged. A rename or copy record carries its origin as a second field.
func countPorcelain(data []byte) (staged, unstaged, untracked, ignored int, ok bool) {
	fields := strings.Split(string(data), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		if len(f) < 4 || f[2] != ' ' {
			return 0, 0, 0, 0, false
		}
		x, y := f[0], f[1]
		switch {
		case x == '?' && y == '?':
			untracked++
		case x == '!' && y == '!':
			ignored++
		case x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D'):
			unstaged++
		default:
			if x != ' ' {
				staged++
			}
			if y != ' ' {
				unstaged++
			}
			if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
				i++
			}
		}
	}
	return staged, unstaged, untracked, ignored, true
}

// Existing read-only Git and tar commands for the Owner to run; the
// Dispatcher never runs them. Included: commits since the start, staged,
// unstaged and untracked files. Excluded: ignored files, .git and nested
// repositories. Nothing here writes to the worktree, its index or any ref.
func (d *permissionDiagnosis) preservationSteps() []string {
	c := d.Workspace
	if c.State != workspaceChangesRetained || strings.ContainsFunc(d.worktree, unicode.IsControl) {
		return nil
	}
	work := shellQuote(d.worktree)
	git := "git --no-optional-locks -C " + work
	label := d.TaskID
	if len(label) > 8 {
		label = label[:8]
	}
	steps := []string{`D=$(mktemp -d "${TMPDIR:-/tmp}/permission-denied-` + label + `.XXXXXX") && echo "$D"`}
	against := "HEAD"
	if shaRE.MatchString(d.base) {
		against = d.base
	}
	// Unknown counts stay in: the shortest safe procedure over-collects.
	if c.Commits == nil || positive(c.Commits) || positive(c.Staged) || positive(c.Unstaged) {
		steps = append(steps, git+" diff --binary --no-ext-diff --no-textconv "+against+` > "$D/tracked.patch"`)
	}
	if positive(c.Untracked) {
		steps = append(steps, git+` ls-files -z --others --exclude-standard | tar -cf "$D/untracked.tar" -C `+work+" --null --no-recursion -T -")
	}
	if positive(c.Commits) && against != "HEAD" {
		steps = append(steps, git+` bundle create "$D/commits.bundle" `+against+"..HEAD")
	}
	return steps
}

func countText(n *int) string {
	if n == nil {
		return "?"
	}
	return strconv.Itoa(*n)
}

func deniedText(d deniedTools) string {
	if !d.Recorded {
		return "tool classes not recorded (older record)"
	}
	var parts []string
	for _, class := range denialClasses {
		if n := d.Tools[class]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", strings.ToLower(class), n))
		}
	}
	text := fmt.Sprintf("%d", d.Total)
	if d.Partial {
		text = "at least " + text
	}
	return text + " — " + strings.Join(parts, " · ")
}

// Normal output stays at a few lines; --details adds the exact counts'
// context, local locations and the preservation commands.
func writePermissionDiagnosis(b *strings.Builder, d *permissionDiagnosis, accent func(string, string) string, details bool) {
	c := d.Workspace
	fmt.Fprintf(b, "  %s %s\n", accent("33", "Denied requests:"), deniedText(d.Denied))
	counts := fmt.Sprintf("commits %s · staged %s · unstaged %s · untracked %s",
		countText(c.Commits), countText(c.Staged), countText(c.Unstaged), countText(c.Untracked))
	switch c.State {
	case workspaceChangesRetained:
		fmt.Fprintf(b, "  %s unverified changes retained — %s\n", accent("33", "Task worktree:"), counts)
		if !details {
			fmt.Fprintln(b, "  Preserve them before any cleanup: rerun summary with --details for read-only steps.")
		}
	case workspaceNoChanges:
		fmt.Fprintf(b, "  %s no changes found — %s\n", accent("1", "Task worktree:"), counts)
	case workspaceMissing:
		fmt.Fprintf(b, "  %s %s\n", accent("33", "Task worktree:"), "missing. Retained changes cannot be inspected or preserved from here.")
		fmt.Fprintln(b, "  Do not recreate it or rerun the task. workspace --details shows its Git registration.")
	default:
		fmt.Fprintf(b, "  %s could not be fully inspected — %s\n", accent("33", "Task worktree:"), counts)
		fmt.Fprintln(b, "  Do not treat it as unchanged. Inspect it yourself before any cleanup (see workspace --details).")
	}
	if !details {
		return
	}
	switch {
	case strings.ContainsFunc(d.worktree, unicode.IsControl):
		fmt.Fprintln(b, "    Worktree      path contains control characters; derive it from the state root")
	default:
		fmt.Fprintf(b, "    Worktree      %s\n", shellQuote(d.worktree))
	}
	if shaRE.MatchString(d.base) {
		fmt.Fprintf(b, "    Start commit  %s\n", d.base)
	} else {
		fmt.Fprintln(b, "    Start commit  not recorded (older record); commits made by the task cannot be told apart")
	}
	if c.Ignored != nil {
		fmt.Fprintf(b, "    Ignored       %d (not counted, not preserved)\n", *c.Ignored)
	}
	steps := d.preservationSteps()
	if len(steps) == 0 {
		if c.State == workspaceChangesRetained {
			fmt.Fprintln(b, "    Preserve      steps unavailable; copy the worktree yourself before any cleanup")
		}
		return
	}
	fmt.Fprintln(b, "    Preserve (read-only on the worktree; run these yourself):")
	for _, step := range steps {
		fmt.Fprintf(b, "      %s %s\n", accent("36", "$"), step)
	}
	b.WriteString("    Included: commits since the start, staged, unstaged and untracked files.\n")
	b.WriteString("    Excluded: ignored files, .git and nested repositories.\n")
	b.WriteString("    The files are unscanned and unverified. Review them before sharing; nothing is retried,\n")
	b.WriteString("    committed or pushed for you, and the worktree, its index and every ref stay as they are.\n")
}
