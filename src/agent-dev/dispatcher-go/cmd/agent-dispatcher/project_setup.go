package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Configuration is a reusable local template, not a grant. The finite
// authorization fields are populated only by authorize.
type projectConfig struct {
	Version int    `json:"version"`
	Root    string `json:"state"`
	Scope   Policy `json:"scope"`
}

func projectTemplate(root string, p Policy) (projectConfig, error) {
	p.GrantID, p.After, p.MaxTasks, p.Expires = "", 0, 0, time.Time{}
	c := projectConfig{Version: 1, Root: root, Scope: p}
	// Existing PR continuation has a separate explicit authorization
	// contract. Do not turn an old bootstrap/binding into reusable scope.
	if p.PRPublication != nil || p.PRPublications != nil {
		return c, errors.New("existing PR bindings require separate authorization")
	}
	if p.StateStorage != "persistent" || !sessionMode(c.policy(time.Now().Add(time.Hour), 32, 1)) {
		return c, errors.New("bounded persistent project scope required")
	}
	if err := commandArgvGuidance(p); err != nil {
		return c, err
	}
	return c, validatePolicy(c.policy(time.Now().Add(time.Hour), 32, 1), root)
}

func (c projectConfig) policy(expires time.Time, tasks int, after int64) Policy {
	p := c.Scope
	p.Expires, p.MaxTasks, p.After = expires.UTC(), tasks, after
	return p
}

func projectConfigPath(root string) string { return root + ".project.json" }

func readProject(root string) (projectConfig, []byte, error) {
	var c projectConfig
	data, err := readPrivate(projectConfigPath(root), 65536)
	if err != nil {
		return c, nil, err
	}
	if err := decodeStrict(data, &c); err != nil || c.Version != 1 || c.Root != root ||
		c.Scope.GrantID != "" || c.Scope.After != 0 || c.Scope.MaxTasks != 0 || !c.Scope.Expires.IsZero() {
		return c, nil, errors.New("invalid reusable project configuration")
	}
	if _, err := projectTemplate(root, c.Scope); err != nil {
		return c, nil, err
	}
	return c, data, nil
}

// Serialize local setup/authorization without creating a second service or
// lockfile. Legacy grant operations still use inventory.lock.
func lockProject(root string) (*os.File, error) {
	parent := filepath.Dir(root)
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == parent {
		return nil, errors.New("absolute state root required")
	}
	if err := canonicalDir(parent); err != nil {
		return nil, errors.New("state parent must be an owner-private directory (0700)")
	}
	f, err := os.Open(parent)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another project setup or authorization is active")
	}
	return f, nil
}

func projectSetup(root string, p Policy, approve string) (map[string]any, error) {
	lock, err := lockProject(root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	c, err := projectTemplate(root, p)
	if err != nil {
		return nil, err
	}
	// Advisory only: authorize repeats the same check under the inventory lock.
	var issueGrant string
	if _, err := os.Lstat(root); err == nil {
		i, grants, err := snapshotInventory(root)
		if err != nil || !i.matches(p) {
			return nil, errors.New("existing supervisor identity or state mismatch")
		}
		if _, err := grantHistory(grants, ""); err != nil {
			return nil, err
		}
		issueGrant = eligibleIssueGrant(grants, p.Issue)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var previous *projectConfig
	var priorSHA string
	old, raw, err := readProject(root)
	if err == nil {
		previous, priorSHA = &old, digest(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	data, err := json.Marshal(c)
	if err != nil || len(data) > 65536 {
		return nil, errors.New("invalid project configuration size")
	}
	approval := digest(append([]byte("project-setup:"+priorSHA+":"), data...))
	plan := map[string]any{"previous": previous, "configuration": c, "approval_sha256": approval}
	if issueGrant != "" {
		plan["issue_grant"] = issueGrant
	}
	if a, err := readAuto(root); err != nil {
		return nil, err
	} else if a != nil && a.StoppedAt == nil && time.Now().Before(a.Expires) {
		plan["pauses_automatic_grants"] = !a.covers(c.Scope)
	}
	if approve == "" {
		return plan, nil
	}
	if approve != approval {
		return nil, errors.New("setup approval changed; preview again")
	}
	path := projectConfigPath(root)
	if previous == nil {
		return plan, writeNew(path, data)
	}
	f, err := os.CreateTemp(filepath.Dir(root), ".project-")
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return nil, err
	}
	return plan, syncDir(filepath.Dir(root))
}

// Owner-approved totals for automatic issuance. With them, expiry is the
// absolute deadline and the task cap is per grant.
type autoLimits struct {
	TotalTasks    int
	TotalItems    int
	GrantDuration time.Duration
}

func authorizeProject(root string, expires time.Time, tasks int, approve string, preflight func(Policy) (int64, error)) (map[string]any, string, error) {
	return authorizeProjectWith(root, expires, tasks, nil, approve, preflight)
}

// A per-grant default that leaves budget for each further set of work items.
func defaultGrantTasks(totalTasks, totalItems, itemsPerGrant int) int {
	rounds := 1
	if itemsPerGrant > 0 {
		rounds = max(1, (totalItems+itemsPerGrant-1)/itemsPerGrant)
	}
	return max(1, min(32, (totalTasks+rounds-1)/rounds))
}

func newAutoAuthorization(c projectConfig, expires time.Time, tasks int, l autoLimits) (*autoAuthorization, error) {
	a := &autoAuthorization{Version: 1, Scope: c.Scope, Expires: expires.UTC().Truncate(time.Second),
		TotalTasks: l.TotalTasks, TotalItems: l.TotalItems, GrantTasks: tasks,
		GrantSeconds: int64(l.GrantDuration / time.Second), MaxGrants: maxAutoGrants, Grants: []autoGrant{}}
	if !c.Scope.LiveStatus {
		return nil, errors.New("automatic grants require live status so the new grant ID is visible")
	}
	if l.TotalTasks < 1 || l.TotalTasks > maxAutoTasks || tasks < 0 || tasks > 32 {
		return nil, fmt.Errorf("--total-tasks must be 1–%d and --max-tasks per grant 1–32", maxAutoTasks)
	}
	perItems := 0
	if d := c.Scope.DynamicWorkItems; d != nil {
		perItems = d.MaxItems
		if l.TotalItems < 1 || l.TotalItems > l.TotalTasks {
			return nil, errors.New("--total-items must be 1 to --total-tasks for new work items")
		}
	} else if l.TotalItems != 0 {
		return nil, errors.New("this configuration has no new work items; omit --total-items")
	}
	if a.GrantTasks == 0 {
		a.GrantTasks = defaultGrantTasks(l.TotalTasks, l.TotalItems, perItems)
	}
	if l.GrantDuration != 0 && l.GrantDuration < time.Minute {
		return nil, errors.New("--grant-duration must be at least 1m")
	}
	return a, nil
}

func authorizeProjectWith(root string, expires time.Time, tasks int, limits *autoLimits, approve string, preflight func(Policy) (int64, error)) (map[string]any, string, error) {
	lock, err := lockProject(root)
	if err != nil {
		return nil, "", err
	}
	defer lock.Close()
	c, raw, err := readProject(root)
	if err != nil {
		return nil, "", err
	}
	var automatic *autoAuthorization
	if limits != nil {
		if automatic, err = newAutoAuthorization(c, expires, tasks, *limits); err != nil {
			return nil, "", err
		}
		expires, tasks = automatic.Expires, min(automatic.GrantTasks, automatic.TotalTasks)
	}
	if tasks < 1 || tasks > 32 || !time.Now().Before(expires) {
		return nil, "", errors.New("explicit future expiry and 1–32 tasks required")
	}
	// Remote checks can take seconds or minutes. Do not hold the
	// supervisor's inventory lock while checking the scanner or GitHub.
	p := c.policy(expires, tasks, 1)
	if automatic != nil {
		first := autoGrant{Tasks: tasks, Expires: automatic.Expires}
		if d := c.Scope.DynamicWorkItems; d != nil {
			first.Items = min(d.MaxItems, automatic.TotalItems, tasks)
		}
		p = automatic.policy(first, 1)
	}
	if err := validatePolicy(p, root); err != nil {
		return nil, "", err
	}
	after, err := preflight(p)
	if err != nil {
		return nil, "", err
	}
	if !time.Now().Before(expires) {
		return nil, "", errors.New("authorization expired during preflight; preview again")
	}

	// Read the current inventory after preflight, and retain its lock
	// only for the local authorization decision and enrollment.
	var i grantInventory
	var grants []retainedGrant
	exists := false
	if _, err := os.Lstat(root); err == nil {
		exists = true
		il, err := lockInventoryWait(root)
		if err != nil {
			return nil, "", err
		}
		defer il.Close()
		i, grants, err = readInventory(root)
		if err != nil {
			return nil, "", fmt.Errorf("supervisor state prevents authorization; nothing was changed: %w", err)
		}
		if !i.matches(c.Scope) || supervisorStopped(root) {
			return nil, "", errors.New("supervisor identity or STOP prevents authorization")
		}
		if err := enrollmentCapacity(grants, time.Now()); err != nil {
			return nil, "", err
		}
		if _, err := grantHistory(grants, ""); err != nil {
			return nil, "", err
		}
		if id := eligibleIssueGrant(grants, c.Scope.Issue); id != "" {
			return nil, "", issueGrantRefusal(c.Scope.Issue, id, root)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	p.After = max(p.After, after, renewalWatermark(grants, c.Scope.Issue))
	var previous *autoAuthorization
	if exists {
		if previous, err = readAuto(root); err != nil {
			return nil, "", err
		}
	}
	if automatic != nil {
		automatic.After = p.After
		room := min(automatic.MaxGrants, maxRetainedGrants-len(grants))
		if needed := automatic.minimumGrants(); needed > room {
			return nil, "", fmt.Errorf("these totals need at least %d grants but this approval can issue only %d; raise --max-tasks or lower the totals", needed, room)
		}
		if d := automatic.GrantSeconds; d > 0 {
			// Expiry alone must not use up the grants of this approval.
			if needed := int64(time.Until(automatic.Expires)/time.Second)/d + 1; needed > int64(room) {
				return nil, "", fmt.Errorf("--grant-duration needs up to %d grants but this approval can issue only %d; lengthen it", needed, room)
			}
		}
	}
	// Bind preview to configuration, finite policy and existing inventory.
	// A first-grant approval cannot be replayed after enrollment.
	bound := []any{digest(raw), i, p}
	if automatic != nil {
		bound = append(bound, automatic, previous)
	}
	binding, err := json.Marshal(bound)
	if err != nil {
		return nil, "", err
	}
	approval := digest(binding)
	plan := map[string]any{"configuration": c, "expires_at": p.Expires, "max_tasks": tasks,
		"after_comment_id": p.After, "grant_slots_remaining": grantSlotsLeft(grants, time.Now()),
		"retained_grants": len(grants), "approval_sha256": approval}
	active := previous != nil && previous.StoppedAt == nil && time.Now().Before(previous.Expires)
	if automatic != nil {
		plan["automatic_grants"] = automatic
		var older []string
		for _, g := range usableGrants(grants, time.Now()) {
			older = append(older, g.Policy.GrantID)
		}
		if older != nil {
			plan["other_usable_grants"] = older
		}
		if active {
			plan["replaces_automatic_grants_issue"] = previous.Scope.Issue
		}
	} else if active {
		plan["outside_automatic_budget"] = true
	}
	if approve == "" {
		return plan, "", nil
	}
	if approve != approval {
		return nil, "", errors.New("authorization preview changed; preview again")
	}
	var id string
	switch {
	case automatic != nil:
		if !exists {
			if err := createSupervisor(root, p); err != nil {
				return nil, "", err
			}
			il, err := lockInventoryWait(root)
			if err != nil {
				return nil, "", err
			}
			defer il.Close()
		}
		if err := writeAuto(root, automatic); err != nil {
			return nil, "", err
		}
		// The first grant takes the same path as every later one.
		if id, err = issueAutoLocked(root, time.Now(), nil); err == nil && id == "" {
			err = errors.New("no first grant could be issued")
		}
		if err != nil {
			// A failed command leaves the earlier approval as it was, and
			// never authority that issues later.
			restore := previous
			if restore == nil {
				now := time.Now().UTC()
				automatic.StoppedAt = &now
				restore = automatic
			}
			return nil, "", errors.Join(err, writeAuto(root, restore))
		}
	case exists:
		id, err = enrollGrantLocked(root, i, grants, p)
	default:
		id, err = initSupervisor(root, p)
	}
	return plan, id, err
}

// One eligible grant per coordination Issue through project authorization.
// Retired history on the Issue only raises the comment lower bound.
func eligibleIssueGrant(grants []retainedGrant, issue int64) string {
	for _, g := range grants {
		if g.Policy.Issue == issue && allowed(g.Dir, g.Policy) && !taskLimitReached(g.Policy, g.Journal) {
			return g.Policy.GrantID
		}
	}
	return ""
}

// Explain the refusal only; the eligibility check above decides it. Revoking
// is one manual option for the Owner, never an action taken here. The state
// root is quoted as a shell argument; a root that cannot be shown safely is
// omitted, keeping the Issue, grant ID and options needed to decide.
func issueGrantRefusal(issue int64, id, root string) error {
	revoke := "revoke it manually with agent-dispatcher grant-revoke --grant " + id +
		" and this state root (command not shown: the state root contains control characters), then preview again"
	if cmd := summaryCommand([]string{"agent-dispatcher", "grant-revoke", "--state", root, "--grant", id}, false); cmd != "" {
		revoke = "revoke it manually, then preview again: " + cmd
	}
	return fmt.Errorf("route already has an eligible grant: Issue #%d has %s; nothing was changed. "+
		"Options: wait for its expiry or task cap; for another Issue, run setup with that --issue first; "+
		"or, if you choose to end this grant, %s", issue, id, revoke)
}

func projectPreflight(p Policy) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := scannerPreflight(ctx, p); err != nil {
		return 0, err
	}
	g := github{p: p}
	if err := g.verify(ctx); err != nil {
		return 0, err
	}
	comments, err := g.comments(ctx)
	if err != nil {
		return 0, err
	}
	after := int64(1)
	for _, c := range comments {
		after = max(after, c.ID)
	}
	return after, nil
}

func projectIdentity() (string, string, int64, error) {
	repo := os.Getenv("AGENT_GITHUB_REPOSITORY")
	publisher, err := strconv.ParseInt(os.Getenv("AGENT_GITHUB_BOT_ID"), 10, 64)
	if err != nil || !repoRE.MatchString(repo) || publisher < 1 ||
		supervisorIdentity(grantInventory{Repo: repo, Publisher: publisher}) != nil {
		return "", "", 0, errors.New("dedicated Dispatcher App authentication required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/local/lib/agent-dev/real-bin/git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", "", 0, errors.New("run from the consumer Git checkout")
	}
	return repo, strings.TrimSpace(string(out)), publisher, nil
}

func projectCLI(command string, args []string) error {
	return runProjectSteps(command, os.Stdin, os.Stdout, func(approval string) (map[string]any, error) {
		return projectStep(command, args, approval)
	})
}

// Only an interactive preview returns a plan. Re-enter the same checks after
// the prompt so no lock is held while the owner reviews the proposed scope.
func projectStep(command string, args []string, confirmation string) (map[string]any, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	interactive := fs.Bool("interactive", false, "review and confirm in a terminal without repeating the command")
	root := fs.String("state", defaultSupervisorRoot, "supervisor root directly below dedicated state mount")
	approve := fs.String("approve", "", "approval_sha256 from local preview")
	var source, base, home, language, expiry *string
	var issue, author *int64
	var maxItems, tasks, totalTasks, totalItems *int
	var grantDuration *time.Duration
	var scope *bool
	var paths, argv []string
	if command == "setup" {
		source = fs.String("from-grant", "", "explicit retained grant to import")
		base = fs.String("base", "", "approved base branch")
		home = fs.String("claude-home", "", "dedicated private Claude configuration")
		language = fs.String("language", "en", "collaboration language (en or ja)")
		issue = fs.Int64("issue", 0, "coordination Issue number")
		author = fs.Int64("author", 0, "authorized coordinator actor ID")
		maxItems = fs.Int("max-items", 0, "dynamic development item cap (1–8)")
		scope = fs.Bool("publish-scope", false, "explicitly disclose safe coordination scope")
		fs.Func("write-path", "approved development path; repeat for each", func(v string) error { paths = append(paths, v); return nil })
		fs.Func("command-arg", "literal fixed validation argv; repeat, executable first", func(v string) error { argv = append(argv, v); return nil })
	} else {
		expiry = fs.String("expires-at", "", "explicit RFC3339 expiry; the absolute deadline with --total-tasks")
		tasks = fs.Int("max-tasks", 0, "explicit task cap (1–32); optional per-grant cap with --total-tasks")
		totalTasks = fs.Int("total-tasks", 0, "enable automatic grants with this cumulative task budget")
		totalItems = fs.Int("total-items", 0, "cumulative new work-item budget for automatic grants")
		grantDuration = fs.Duration("grant-duration", 0, "optional lifetime of each automatic grant, e.g. 24h (default: until the deadline)")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil
		}
		return nil, err
	}
	if *interactive {
		explicitState, explicitApproval := false, false
		fs.Visit(func(f *flag.Flag) {
			explicitState = explicitState || f.Name == "state"
			explicitApproval = explicitApproval || f.Name == "approve"
		})
		if explicitApproval {
			return nil, errors.New("choose either --interactive or --approve")
		}
		if !dispatcherTTY(os.Stdin) || !dispatcherTTY(os.Stdout) {
			return nil, errors.New("--interactive requires terminal input and output; omit it for a preview and use --approve separately")
		}
		if !explicitState && os.Getenv("AGENT_DISPATCHER_STATE_ROOT") != "" {
			*root = os.Getenv("AGENT_DISPATCHER_STATE_ROOT")
		}
		*approve = confirmation
		if command == "setup" && *source == "" {
			if *issue < 1 || *author < 1 || *base == "" {
				return nil, errors.New("provide --issue NUMBER --author ACTOR_ID --base BRANCH, or import with --from-grant ID")
			}
			if *home == "" && len(argv) == 0 {
				return nil, errors.New("choose --claude-home DIR or provide a fixed check with --command-arg=/absolute/executable and one --command-arg per argument")
			}
		}
		if command == "authorize" {
			until, err := time.Parse(time.RFC3339, *expiry)
			if err != nil || !time.Now().Before(until) || (*totalTasks == 0 && (*tasks < 1 || *tasks > 32)) {
				return nil, errors.New("provide a future --expires-at RFC3339 and --max-tasks 1–32")
			}
		}
	}
	if fs.NArg() != 0 || *root == "/" || !filepath.IsAbs(*root) || filepath.Clean(*root) != *root {
		return nil, errors.New("invalid project arguments")
	}
	parent := filepath.Dir(*root)
	if err := canonicalDir(parent); err != nil {
		return nil, errors.New("provision the dedicated state mount with owner mode 0700 first")
	}
	if err := exec.Command("/usr/bin/findmnt", "--mountpoint", parent, "--noheadings").Run(); err != nil {
		return nil, errors.New("state parent is not a mount point; configure a dedicated persistent volume")
	}
	// Use the existing authenticated wrapper, never a separate credential path.
	if os.Getenv("AGENT_GITHUB_PROFILE") == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, err
		}
		wrapper := "/usr/local/bin/agent-github-auth"
		return nil, syscall.Exec(wrapper, append([]string{wrapper, "dispatcher", "--", executable, command}, args...), os.Environ())
	}
	repo, workspace, publisher, err := projectIdentity()
	if err != nil {
		return nil, err
	}
	check := func(p Policy) (int64, error) {
		if p.Repo != repo || p.Workspace != workspace || p.Publisher != publisher {
			return 0, errors.New("checkout or App differs from configured project")
		}
		return projectPreflight(p)
	}
	preview := func(plan map[string]any) (map[string]any, error) {
		if *interactive {
			return plan, nil
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return nil, encoder.Encode(plan)
	}
	if command == "authorize" {
		expires, err := time.Parse(time.RFC3339, *expiry)
		if err != nil {
			return nil, errors.New("explicit RFC3339 expiry required")
		}
		var limits *autoLimits
		if *totalTasks != 0 {
			limits = &autoLimits{TotalTasks: *totalTasks, TotalItems: *totalItems, GrantDuration: *grantDuration}
		} else if *totalItems != 0 || *grantDuration != 0 {
			return nil, errors.New("--total-items and --grant-duration require --total-tasks")
		}
		plan, id, err := authorizeProjectWith(*root, expires, *tasks, limits, *approve, check)
		if err != nil {
			return nil, err
		}
		if id != "" {
			fmt.Println("GRANT_ID=" + id)
			autoStartIfEnabled(*root)
			if *interactive {
				projectNext("summary", *root)
			}
			return nil, nil
		}
		return preview(plan)
	}
	var p Policy
	if *source != "" {
		conflicting := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name != "state" && f.Name != "approve" && f.Name != "from-grant" && f.Name != "interactive" {
				conflicting = true
			}
		})
		if conflicting {
			return nil, errors.New("import cannot be combined with new scope options")
		}
		_, grants, err := snapshotInventory(*root)
		if err != nil {
			return nil, err
		}
		for _, g := range grants {
			if g.Policy.GrantID == *source && !g.Abandoned {
				p = g.Policy
				break
			}
		}
		if p.GrantID == "" {
			return nil, errors.New("select a known, non-abandoned source grant")
		}
	} else {
		p = Policy{Version: 2, Repo: repo, Workspace: workspace, Publisher: publisher,
			Issue: *issue, Author: *author, ApprovedBranches: []string{*base},
			StateStorage: "persistent", ExecutionBudget: "grant", CollaborationLanguage: *language,
			LiveStatus: true, PublishScope: *scope, Profiles: map[string]ExecutionProfile{}}
		if *home != "" {
			claude, err := exec.LookPath("claude")
			if err != nil {
				return nil, errors.New("Claude executable unavailable")
			}
			p.Claude, p.ClaudeConfigDir = claude, *home
			p.Profiles["inspect"] = ExecutionProfile{Mode: "goal-readonly"}
		}
		if len(paths) != 0 {
			if *home == "" || *maxItems < 1 {
				return nil, errors.New("development requires a dedicated Claude home and explicit work-item cap")
			}
			p.Profiles["develop"] = ExecutionProfile{Mode: "goal-development", WritePaths: paths}
			p.DynamicWorkItems = &DynamicWorkItems{Base: *base, Profiles: []string{"develop"}, MaxItems: *maxItems}
		} else if *maxItems != 0 {
			return nil, errors.New("work-item cap requires explicit write paths")
		}
		if len(argv) != 0 {
			p.Profiles["check"] = ExecutionProfile{Mode: "command", Argv: argv}
		}
	}
	c, err := projectTemplate(*root, p)
	if err != nil {
		return nil, err
	}
	if _, err := check(c.policy(time.Now().Add(time.Hour), 32, 1)); err != nil {
		return nil, err
	}
	plan, err := projectSetup(*root, p, *approve)
	if err != nil {
		return nil, err
	}
	if *approve != "" {
		fmt.Println("PROJECT_CONFIGURED; authorize separately")
		if *interactive {
			projectNext("authorize", *root)
		}
		return nil, nil
	}
	return preview(plan)
}
