package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var errPermissionDenied = errors.New("CLI reported permission denial")

type Terminal struct {
	Type        string     `json:"type"`
	Subtype     string     `json:"subtype"`
	Error       *bool      `json:"is_error"`
	Turns       int        `json:"num_turns"`
	Result      string     `json:"result"`
	Denied      []any      `json:"permission_denials"`
	CommandExit *int       `json:"-"`
	Candidate   *Candidate `json:"-"`
}

func execute(ctx context.Context, p Policy, t Task) (Terminal, error) {
	before, signature, err := workspaceState(ctx, p)
	if err != nil || before != t.BaseSHA {
		return Terminal{}, errors.New("workspace changed before launch")
	}
	spec, err := resolveProfile(p, t.Profile)
	if err != nil || t.Timeout < 1 || t.Timeout > spec.seconds() {
		return Terminal{}, errors.New("task outside local profile")
	}
	env, err := profileEnv(p.Workspace, spec.SourcePath)
	if err != nil {
		return Terminal{}, err
	}
	var result Terminal
	if spec.Mode == "command" {
		result, err = executeCommand(ctx, p, t, spec, env)
	} else if spec.Agent == "codex" {
		result, err = executeCodex(ctx, p, t, spec, env)
	} else {
		worker := spec.legacy(p)
		t.Profile = spec.Mode
		var args []string
		if spec.Mode == "goal-development" {
			scope, e := json.Marshal(spec.WritePaths)
			if e != nil {
				return Terminal{}, e
			}
			t.Prompt = "Local candidate path scope: " + string(scope) + "\n\n" + t.Prompt
		}
		args, err = claudeArgs(worker, t)
		if err == nil {
			var data []byte
			data, err = runCommand(ctx, time.Duration(t.Timeout)*time.Second, 16<<20, p.Workspace, claudeEnv(env, p.ClaudeConfigDir), nil, p.Claude, args...)
			if err == nil {
				err = verifyClaudeInit(data, claudeToolList(args))
			}
			if err == nil {
				result, err = parseTerminal(data)
			}
		}
	}
	if err != nil {
		return Terminal{}, err
	}
	after, signatureAfter, err := workspaceState(ctx, p)
	if err != nil || before != after {
		return Terminal{}, errors.New("workspace drift")
	}
	if spec.Mode == "goal-development" {
		candidate, err := buildCandidate(ctx, p, t, spec.WritePaths)
		if err != nil {
			return Terminal{}, err
		}
		result.Candidate = &candidate
	} else if signature != signatureAfter {
		return Terminal{}, errors.New("workspace drift")
	}
	return result, nil
}
