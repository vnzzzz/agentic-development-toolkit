package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "\n%s  Issue #%d  |  coordinator %d\n", c.Scope.Repo, c.Scope.Issue, c.Scope.Author)
	fmt.Fprintf(&prompt, "State     %q\nProfiles  %s\n", c.Root, strings.Join(profileNames(c.Scope), ", "))
	word := "save"
	if command == "authorize" {
		word = "authorize"
		fmt.Fprintf(&prompt, "Limit     %d tasks until %s\n", plan["max_tasks"], plan["expires_at"].(time.Time).UTC().Format(time.RFC3339))
		fmt.Fprintf(&prompt, "Only comments after #%d are in scope.\n", plan["after_comment_id"])
	} else if plan["previous"].(*projectConfig) != nil {
		fmt.Fprintln(&prompt, "Replace the saved configuration. Existing grants stay unchanged.")
	} else {
		fmt.Fprintln(&prompt, "Save the configuration only. No tasks will be authorized.")
	}
	fmt.Fprintf(&prompt, "Review the full plan above. Type %q to confirm, or Enter to cancel: ", word)
	if _, err := io.WriteString(out, prompt.String()); err != nil {
		return err
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil || line != word+"\n" {
		return errors.New("cancelled without approval")
	}
	_, err = step(approval)
	return err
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
