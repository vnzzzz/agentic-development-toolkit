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

// A nil count is unknown, not zero. Commits are the commits of HEAD that are
// not in the start commit; Behind are the start commits HEAD no longer
// contains. Both are read together, so they are known or unknown together.
type workspaceChanges struct {
	State     string `json:"state"`
	Commits   *int   `json:"commits"`
	Behind    *int   `json:"behind"`
	Staged    *int   `json:"staged"`
	Unstaged  *int   `json:"unstaged"`
	Untracked *int   `json:"untracked"`
	// Paths left unmerged by a conflicting merge, cherry-pick or rebase. They
	// are not also counted as unstaged.
	Unmerged *int `json:"unmerged"`
	// Ignored files are neither counted as changes nor preserved.
	Ignored *int `json:"ignored"`

	head string // terminal only, like the path and the start commit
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
	staged, unstaged, untracked, ignored, unmerged, ok := countPorcelain(status)
	if !ok {
		return unverifiable
	}
	c := workspaceChanges{Staged: &staged, Unstaged: &unstaged, Untracked: &untracked, Ignored: &ignored, Unmerged: &unmerged}
	// Without a usable start commit the relation is unknown, never zero.
	if shaRE.MatchString(base) {
		if out, err := sessionGit(ctx, work, "rev-list", "--left-right", "--count", base+"...HEAD"); err == nil {
			if f := strings.Fields(string(out)); len(f) == 2 {
				behind, err1 := strconv.Atoi(f[0])
				ahead, err2 := strconv.Atoi(f[1])
				if err1 == nil && err2 == nil && behind >= 0 && ahead >= 0 {
					c.Behind, c.Commits = &behind, &ahead
				}
			}
		}
	}
	if head, err := sessionGit(ctx, work, "rev-parse", "HEAD"); err == nil && shaRE.MatchString(strings.TrimSpace(string(head))) {
		c.head = strings.TrimSpace(string(head))
	}
	switch {
	case positive(c.Commits) || positive(c.Behind) || staged > 0 || unstaged > 0 || untracked > 0 || unmerged > 0:
		c.State = workspaceChangesRetained
	case c.Commits != nil && c.Behind != nil:
		c.State = workspaceNoChanges
	default:
		c.State = workspaceUnverifiable
	}
	return c
}

func positive(n *int) bool { return n != nil && *n > 0 }

// Counts files per category from `status --porcelain=v1 -z`: a staged and an
// unstaged edit of one file count in both. An unmerged path (DD, AU, UD, UA,
// DU, AA, UU) has no single staged or unstaged state and counts only as
// unmerged. A rename or copy record carries its origin as a second field.
func countPorcelain(data []byte) (staged, unstaged, untracked, ignored, unmerged int, ok bool) {
	fields := strings.Split(string(data), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		if len(f) < 4 || f[2] != ' ' {
			return 0, 0, 0, 0, 0, false
		}
		x, y := f[0], f[1]
		switch {
		case x == '?' && y == '?':
			untracked++
		case x == '!' && y == '!':
			ignored++
		case x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D'):
			unmerged++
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
	return staged, unstaged, untracked, ignored, unmerged, true
}

// What the Owner runs to keep unverified work, and what it cannot keep.
type preservationPlan struct {
	steps  []string // one && chain, one command per line
	writes []string // artifacts the chain writes
	limits []string // what the chain cannot preserve for this worktree
	// restore lists how to rebuild the preserved state in a clean checkout of
	// the start commit, or of HEAD when no start commit is usable.
	restore []string
	onto    string
}

// A patch must not depend on the Owner's Git configuration. Settings such as
// diff.noprefix, diff.mnemonicPrefix, color.diff=always, diff.renames,
// diff.external or diff.context=0 would otherwise produce a patch that
// `git apply` cannot restore: no a/ and b/ prefixes, terminal escapes, copy
// records, external output or zero-context hunks. Each explicit option
// overrides its setting.
const patchOptions = "--binary --no-ext-diff --no-textconv --no-color --no-renames --src-prefix=a/ --dst-prefix=b/ --unified=3"

func count(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// Existing read-only Git and tar commands for the Owner to run; the
// Dispatcher never runs them. They keep the index and the worktree as separate
// layers, so a file staged with one content and edited back in the worktree is
// not lost, and bundle only commits that HEAD has and the start commit lacks.
// Nothing here writes to the worktree, its index or any ref.
//
// The commands form a single && chain so that a pasted sequence stops at the
// first failure (including mktemp) and reports success only at the end. A
// pipeline would report the status of its last command alone, and a failed
// `git ls-files | tar` would still leave an empty archive and exit 0.
func (d *permissionDiagnosis) preservation() preservationPlan {
	c := d.Workspace
	var plan preservationPlan
	// An unmerged index has no staged content to diff: `git diff --cached`
	// reports the paths as unmerged and `git apply --index` could not restore
	// them. No partial procedure is offered; the Owner inspects it by hand.
	if c.State != workspaceChangesRetained || positive(c.Unmerged) || strings.ContainsFunc(d.worktree, unicode.IsControl) {
		return plan
	}
	work := shellQuote(d.worktree)
	git := "git --no-optional-locks -C " + work
	label := d.TaskID
	if len(label) > 8 {
		label = label[:8]
	}
	// Compare with the start commit only when this repository could relate it
	// to HEAD; otherwise the staged layer is relative to HEAD and commits made
	// by the task cannot be told apart.
	related := c.Commits != nil && c.Behind != nil
	against, from := "HEAD", "HEAD"
	if related {
		against, from = d.base, "start commit"
	}
	ahead, behind := count(c.Commits), count(c.Behind)
	steps := []string{`D=$(mktemp -d "${TMPDIR:-/tmp}/permission-denied-` + label + `.XXXXXX")`}
	if positive(c.Staged) || ahead > 0 || behind > 0 {
		steps = append(steps, git+" diff --cached "+patchOptions+" "+against+` > "$D/index.patch"`)
		what := "staged changes"
		if related {
			what = "committed and staged state"
		}
		plan.writes = append(plan.writes, fmt.Sprintf("index.patch  %s → index (%s)", from, what))
		plan.restore = append(plan.restore, "git apply --index index.patch")
	}
	if positive(c.Unstaged) {
		steps = append(steps, git+" diff "+patchOptions+` > "$D/worktree.patch"`)
		plan.writes = append(plan.writes, "worktree.patch  index → worktree (unstaged changes)")
		plan.restore = append(plan.restore, "git apply worktree.patch")
	}
	if positive(c.Untracked) {
		steps = append(steps,
			git+` ls-files -z --others --exclude-standard > "$D/untracked.list"`,
			`tar -cf "$D/untracked.tar" -C `+work+` --null --no-recursion -T "$D/untracked.list"`)
		plan.writes = append(plan.writes, "untracked.list, untracked.tar  untracked files that are not ignored")
		plan.restore = append(plan.restore, "tar -xf untracked.tar")
	}
	if ahead > 0 {
		steps = append(steps, git+` bundle create "$D/commits.bundle" `+d.base+"..HEAD")
		plan.writes = append(plan.writes, fmt.Sprintf("commits.bundle  %s of HEAD that the start commit lacks", plural(ahead, "commit")))
	}
	switch {
	case !related:
		plan.limits = append(plan.limits, "The start commit is unavailable: commits made by the task cannot be told apart or bundled.")
	case ahead == 0 && behind > 0:
		plan.limits = append(plan.limits, fmt.Sprintf("HEAD lacks %s and has no commit of its own: there is nothing to bundle.", plural(behind, "start commit")))
	case behind > 0:
		plan.limits = append(plan.limits, fmt.Sprintf("HEAD lacks %s: the bundle holds only the %s of HEAD itself.", plural(behind, "start commit"), plural(ahead, "commit")))
	}
	if len(steps) == 1 {
		return preservationPlan{}
	}
	steps = append(steps, `echo "preserved in $D"`)
	for i := range steps[:len(steps)-1] {
		steps[i] += " &&"
	}
	plan.steps, plan.onto = steps, from
	return plan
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
	if positive(c.Behind) {
		counts += " · HEAD lacks " + plural(*c.Behind, "start commit")
	}
	if positive(c.Unmerged) {
		counts += " · unmerged " + countText(c.Unmerged)
	}
	switch c.State {
	case workspaceChangesRetained:
		fmt.Fprintf(b, "  %s unverified changes retained — %s\n", accent("33", "Task worktree:"), counts)
		switch {
		case positive(c.Unmerged):
			fmt.Fprintln(b, "  The index has unmerged paths (a merge or cherry-pick conflict): manual review required.")
			fmt.Fprintln(b, "  No preservation steps are offered. Inspect and copy the worktree yourself before any cleanup.")
		case !details:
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
	switch {
	case !shaRE.MatchString(d.base):
		fmt.Fprintln(b, "    Start commit  not recorded (older record); commits made by the task cannot be told apart")
	case c.Commits == nil:
		fmt.Fprintf(b, "    Start commit  %s (could not be compared with HEAD)\n", d.base)
	default:
		fmt.Fprintf(b, "    Start commit  %s\n", d.base)
	}
	if c.head != "" {
		fmt.Fprintf(b, "    HEAD          %s\n", c.head)
	}
	if c.Ignored != nil {
		fmt.Fprintf(b, "    Ignored       %d (not counted, not preserved)\n", *c.Ignored)
	}
	plan := d.preservation()
	if len(plan.steps) == 0 {
		switch {
		case positive(c.Unmerged):
			fmt.Fprintf(b, "    Preserve      not offered: %s. A conflict cannot be restored from a patch.\n", plural(*c.Unmerged, "unmerged path"))
			fmt.Fprintln(b, "                  Nothing here resolves it; inspect and copy the worktree yourself.")
		case c.State == workspaceChangesRetained:
			fmt.Fprintln(b, "    Preserve      steps unavailable; copy the worktree yourself before any cleanup")
		}
		return
	}
	fmt.Fprintln(b, "    Preserve (read-only on the worktree; run this yourself, it stops at the first failure):")
	for i, step := range plan.steps {
		if i == 0 {
			fmt.Fprintf(b, "      %s %s\n", accent("36", "$"), step)
		} else {
			fmt.Fprintf(b, "        %s\n", step)
		}
	}
	writeLabelled(b, "Writes", plan.writes)
	writeLabelled(b, "Not kept", append([]string{"ignored files, .git and nested repositories."}, plan.limits...))
	if len(plan.restore) > 0 {
		skip := ""
		if strings.HasPrefix(plan.restore[0], "git apply") {
			skip = " (skip a zero-size patch)"
		}
		fmt.Fprintf(b, "    Restore       in a clean checkout of the %s%s: %s\n", plan.onto, skip, strings.Join(plan.restore, "; "))
	}
	b.WriteString("    The files are unscanned and unverified. Review them before sharing; nothing is retried,\n")
	b.WriteString("    committed or pushed for you, and the worktree, its index and every ref stay as they are.\n")
}

func writeLabelled(b *strings.Builder, label string, lines []string) {
	for i, line := range lines {
		if i == 0 {
			fmt.Fprintf(b, "    %-13s %s\n", label, line)
		} else {
			fmt.Fprintf(b, "    %-13s %s\n", "", line)
		}
	}
}
