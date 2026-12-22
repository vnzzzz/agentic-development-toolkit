package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The confirmation applies only to the exact local preview. The second
// step must check that same digest against current state before any write.
func runProjectSteps(command string, in io.Reader, out io.Writer, step func(string) (map[string]any, error)) error {
	plan, err := step("")
	if err != nil || plan == nil {
		return err
	}
	approval, ok := plan["approval_sha256"].(string)
	if !ok || approval == "" {
		return errors.New("missing project approval digest")
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(plan); err != nil {
		return err
	}
	c := plan["configuration"].(projectConfig)
	commands, err := commandReview(c.Scope)
	if err != nil {
		return err
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "\n%s  Issue #%d  |  coordinator %d\n", c.Scope.Repo, c.Scope.Issue, c.Scope.Author)
	fmt.Fprintf(&prompt, "State     %q\nProfiles  %s\n", c.Root, strings.Join(profileNames(c.Scope), ", "))
	prompt.WriteString(commands)
	question, legacy := "Save this configuration?", "save"
	if command == "authorize" {
		tasks, ok := plan["max_tasks"].(int)
		until, ok2 := plan["expires_at"].(time.Time)
		if !ok || !ok2 {
			return errors.New("missing authorization limit")
		}
		until = until.UTC()
		question, legacy = fmt.Sprintf("Authorize up to %s on #%d until %s UTC?", plural(tasks, "task"), c.Scope.Issue, until.Format("2006-01-02 15:04:05")), "authorize"
		fmt.Fprintf(&prompt, "Limit     %d tasks until %s\n", tasks, until.Format(time.RFC3339))
		fmt.Fprintf(&prompt, "Only comments after #%d are in scope.\n", plan["after_comment_id"])
		fmt.Fprintln(&prompt, "Adds a separate grant. Existing grants keep their policy and journal.")
	} else {
		if plan["previous"].(*projectConfig) != nil {
			fmt.Fprintln(&prompt, "Replace the saved configuration. Existing grants stay unchanged.")
		} else {
			fmt.Fprintln(&prompt, "Save the configuration only. No tasks will be authorized.")
		}
		if id, _ := plan["issue_grant"].(string); id != "" {
			fmt.Fprintf(&prompt, "Issue #%d already has eligible grant %s; authorize refuses until it expires, reaches its cap or is revoked.\n", c.Scope.Issue, id)
		}
	}
	fmt.Fprintf(&prompt, "\n%s [y/N] ", question)
	if _, err := io.WriteString(out, prompt.String()); err != nil {
		return err
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	// The same answer as `recover`. The word typed before y/N existed still
	// approves its own operation, never the other one.
	if err != nil || !(affirmative(line) || line == legacy+"\n") {
		return errors.New("cancelled without approval")
	}
	_, err = step(approval)
	return err
}

type reviewedCommand struct {
	Profile, Variant string
	Argv             []string
	Slots            bool
}

// Resolve every runnable selection with the worker's own resolver. With named
// variants the base argv alone is not runnable, so it is not listed.
func reviewedCommands(p Policy) ([]reviewedCommand, error) {
	var out []reviewedCommand
	for _, name := range profileNames(p) {
		s, ok := p.Profiles[name]
		if !ok || s.Mode != "command" {
			continue
		}
		variants := commandVariantNames(s)
		if len(variants) == 0 {
			variants = []string{""}
		}
		for _, v := range variants {
			argv, err := selectedCommandArgv(s, v)
			if err != nil {
				return nil, fmt.Errorf("profile %q: %w", name, err)
			}
			out = append(out, reviewedCommand{Profile: name, Variant: v, Argv: argv, Slots: usesFileArtifact(s)})
		}
	}
	return out, nil
}

// Show argv as a JSON array: one element per argument, never a shell string.
// The digest is the same argv_sha256 a result reports for that selection.
func commandReview(p Policy) (string, error) {
	commands, err := reviewedCommands(p)
	if err != nil || len(commands) == 0 {
		return "", err
	}
	var b strings.Builder
	b.WriteString("Commands  run directly, no shell; each JSON element is one argument.\n")
	b.WriteString("          A variant name only selects its argv; the name itself is not passed.\n")
	for _, c := range commands {
		data, err := json.Marshal(c.Argv)
		if err != nil {
			return "", err
		}
		label := fmt.Sprintf("%q", c.Profile)
		if c.Variant != "" {
			label += fmt.Sprintf(" variant %q", c.Variant)
		}
		fmt.Fprintf(&b, "  %s\n    exec %q\n    argv %s\n", label, c.Argv[0], data)
		if c.Slots {
			b.WriteString("    artifact slots are replaced by per-task paths before execution\n")
		} else {
			fmt.Fprintf(&b, "    argv_sha256 %s\n", digest(data))
		}
	}
	if p.LiveStatus && p.PublishScope {
		fmt.Fprintf(&b, "Public    Issue #%d status lists profile names, modes, limits and variant names.\n", p.Issue)
	} else {
		b.WriteString("Public    no scope summary is published.\n")
	}
	b.WriteString("          Executables and argv stay local; results show only argv_sha256.\n")
	return b.String(), nil
}

// Explain common direct-command mistakes before the generic policy error.
// These are the same conditions validateCatalog enforces; nothing new is
// accepted.
func commandArgvGuidance(p Policy) error {
	for _, name := range profileNames(p) {
		s, ok := p.Profiles[name]
		if !ok || s.Mode != "command" || len(s.Argv) == 0 {
			continue
		}
		exe := s.Argv[0]
		fix := "pass the absolute executable as the first --command-arg and each argument as its own --command-arg, for example --command-arg=/usr/bin/make --command-arg=validate"
		if !filepath.IsAbs(exe) || filepath.Clean(exe) != exe {
			return fmt.Errorf("profile %q: executable %q must be an absolute clean path: %s", name, exe, fix)
		}
		info, err := os.Stat(exe)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			if strings.ContainsAny(exe, " \t\n") {
				return fmt.Errorf("profile %q: executable %q is not a file; argv is not parsed by a shell: %s", name, exe, fix)
			}
			return fmt.Errorf("profile %q: %q is not an executable file here; use the absolute path printed by `command -v NAME`", name, exe)
		}
	}
	return nil
}

func projectNext(command, root string) {
	args := []string{"agent-dispatcher", command, "--state", root}
	if command == "authorize" {
		args = append(args, "--interactive", "--expires-at", "RFC3339", "--max-tasks", "N")
	}
	if next := summaryCommand(args, false); next != "" {
		fmt.Println("Next:", next)
	}
}
