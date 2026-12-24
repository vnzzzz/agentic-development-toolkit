package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

func readPolicyFile(path string) (Policy, error) {
	var p Policy
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 65536 {
		return p, errors.New("invalid policy file")
	}
	if err = decodeStrict(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

// Explicit foreground launch using the existing repository-scoped App wrapper.
// The wrapper still performs all credential and repository checks.
func start(dir string, wait time.Duration) error {
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if !allowed(dir, p) {
		return errStopped
	}
	if taskLimitReached(p, j) {
		fmt.Println("TASK_LIMIT_REACHED")
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Chdir(p.Workspace); err != nil {
		return err
	}
	wrapper := "/usr/local/bin/agent-github-auth"
	return syscall.Exec(wrapper, []string{wrapper, "dispatcher", "--", executable,
		"run", "--state", dir, "--wait", wait.String()}, os.Environ())
}

func policyExample(profile string) (Policy, error) {
	p := Policy{Version: 2, Repo: "OWNER/REPO", Issue: 1, Author: 1, Publisher: 2,
		After: 1, Workspace: "/absolute/worktree", Claude: "/absolute/claude",
		ClaudeConfigDir: "/absolute/private-claude-config",
		Expires:         time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Profile: profile, MaxTasks: 1, CollaborationLanguage: "en"}
	switch profile {
	case "goal-readonly":
	case "command":
		p.Profile = ""
		p.Claude, p.ClaudeConfigDir = "", ""
		p.StateStorage = "volatile"
		p.ApprovedHeads = []string{strings.Repeat("0", 40)}
		p.Profiles = map[string]ExecutionProfile{
			"check": {Mode: "command", MaxSeconds: 900, Argv: []string{"/absolute/validation-command"}},
		}
	case "catalog", "supervisor":
		p.Profile = ""
		p.ApprovedBranches = []string{"main"}
		p.MaxTasks = 4
		p.LiveStatus = true
		p.Profiles = map[string]ExecutionProfile{
			"inspect": {Mode: "goal-readonly"},
			"check":   {Mode: "command", MaxSeconds: 900, Argv: []string{"/absolute/validation-command"}},
		}
		if profile == "supervisor" {
			p.StateStorage, p.ExecutionBudget = "persistent", "grant"
		}
	case "goal-validation":
		p.MaxSeconds = 900
		p.ValidationCommands = []string{"git status --short"}
	default:
		return p, errors.New("unknown profile")
	}
	// Intentionally expired placeholders: edit before validation or init.
	return p, nil
}

func cli(args []string) error {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Println("agent-dispatcher " + version)
		return nil
	}
	if len(args) == 0 {
		return errors.New("usage: agent-dispatcher summary|workspace [--state ABS] [--details] [--json] [--plain] | recover [--state ABS] | setup|authorize --help | auto-stop [--state ABS] | policy-example PROFILE | grant-renew --help | check-policy|init|start|run|status|inspect|stop|reconcile|supervisor-status --state ABS")
	}
	if args[0] == "workspace" {
		return workspaceCLI(args[1:], os.Stdout)
	}
	if args[0] == "summary" {
		return summaryCLI(args[1:], os.Stdout)
	}
	if args[0] == "recover" {
		return recoverCLI(args[1:])
	}
	if args[0] == "supervisor-autostart" && len(args) == 1 {
		autoStartIfEnabled("")
		return nil
	}
	if args[0] == "auto-stop" {
		return autoStopCLI(args[1:], os.Stdout)
	}
	if args[0] == "setup" || args[0] == "authorize" {
		return projectCLI(args[0], args[1:])
	}
	if args[0] == "grant-renew" {
		return grantRenewCLI(args[1:])
	}
	if args[0] == "policy-example" {
		if len(args) != 2 {
			return errors.New("usage: agent-dispatcher policy-example goal-readonly|goal-validation|command|catalog|supervisor")
		}
		p, err := policyExample(args[1])
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(p)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("state", "", "absolute private state directory")
	policy := fs.String("policy", "", "local policy JSON (check-policy or init)")
	grant := fs.String("grant", "", "managed grant identity")
	journalSHA := fs.String("journal-sha256", "", "expected journal digest for owner abandonment")
	wait := fs.Duration("wait", 0, "bounded queue polling window, max 24h (start or run)")
	detach := fs.Bool("detach", false, "detached startup (including after explicit supervisor recovery)")
	child := fs.Bool("detached-child", false, "internal startup handshake")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 || *wait < 0 || *wait > 24*time.Hour {
		return errors.New("invalid arguments")
	}
	if strings.HasPrefix(args[0], "supervisor-") || strings.HasPrefix(args[0], "grant-") {
		return supervisorCLI(args[0], *dir, *policy, *grant, *journalSHA, *wait, *detach, *child)
	}
	if *grant != "" || *journalSHA != "" {
		return errors.New("unexpected grant identity")
	}
	if (*detach && args[0] != "start") || (*child && args[0] != "run") {
		return errors.New("unexpected lifecycle arguments")
	}
	switch args[0] {
	case "init", "check-policy":
		if *policy == "" || *wait != 0 {
			return errors.New("local policy required")
		}
		p, err := readPolicyFile(*policy)
		if err != nil {
			return err
		}
		if p.GrantID != "" {
			return errors.New("grant identity is assigned by local enrollment")
		}
		if args[0] == "check-policy" {
			if err := checkPolicy(*dir, p); err != nil {
				return err
			}
			if err := scannerPreflight(context.Background(), p); err != nil {
				return err
			}
			fmt.Println("POLICY_VALID")
			return nil
		}
		return initState(*dir, p)
	case "start":
		if *policy != "" {
			return errors.New("policy fixed at initialization")
		}
		if *detach {
			return startDetached(*dir, *wait)
		}
		return start(*dir, *wait)
	case "run":
		if *policy != "" {
			return errors.New("policy fixed at initialization")
		}
		if *child {
			handshake, err := inheritedHandshake()
			if err != nil {
				return err
			}
			defer handshake.close()
			return runWithHandshake(*dir, *wait, handshake)
		}
		return run(*dir, *wait)
	case "reconcile":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		return reconcileOnly(*dir)
	case "stop":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		return stopState(*dir)
	case "inspect":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		p, j, err := loadState(*dir)
		if err != nil {
			return err
		}
		lockStatus := "locked_or_unavailable"
		if lock, err := lockState(*dir); err == nil {
			lockStatus = "idle"
			lock.Close()
		}
		lifecycle, err := readLifecycle(*dir, j.PolicySHA)
		if err != nil {
			return err
		}
		counts := map[string]int{}
		for _, record := range j.Records {
			counts[record.State]++
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"repo": p.Repo, "issue": p.Issue, "workspace": p.Workspace,
			"profile": displayedProfile(p), "expires_at": p.Expires, "publish_text": p.PublishText,
			"policy_sha256": j.PolicySHA, "max_tasks": p.MaxTasks, "records": counts,
			"lock": lockStatus, "policy_active": allowed(*dir, p), "last_detached_lifecycle": lifecycle,
			"container_lock": inspectContainerLock(), "state_storage": declaredStorage(p),
			"state_persistence_verified": false, "execution_evidence": summarizeExecution(j),
			"remaining_worker_processes": nil,
			"pr_publication":             p.PRPublication, "pr_publications": p.PRPublications, "bound_pr": j.BoundPR, "bound_prs": j.BoundPRs, "preparation_seconds": p.PreparationSeconds, "task_limit_reached": taskLimitReached(p, j), "approved_heads": p.ApprovedHeads, "approved_branches": p.ApprovedBranches, "profile_names": profileNames(p), "live_status": j.Status, "collaboration_language": effectiveLanguage(p.CollaborationLanguage),
		})
	case "status":
		if *policy != "" || *wait != 0 {
			return errors.New("unexpected parameters")
		}
		_, j, err := loadHistory(*dir)
		if err != nil {
			return err
		}
		// Never dump model text or task content from status.
		for id, r := range j.Records {
			r.Body = ""
			r.Result = ""
			j.Records[id] = r
		}
		return json.NewEncoder(os.Stdout).Encode(j)
	default:
		return errors.New("unknown command")
	}
}
