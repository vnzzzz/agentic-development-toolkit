package main

import (
	"context"
	"errors"
)

var errPermissionDenied = errors.New("CLI reported permission denial")

type Terminal struct {
	commandDiagnostic *commandDiagnostic  `json:"-"`
	Type              string              `json:"type"`
	Subtype           string              `json:"subtype"`
	Error             *bool               `json:"is_error"`
	Turns             int                 `json:"num_turns"`
	Result            string              `json:"result"`
	Denied            []any               `json:"permission_denials"`
	CommandExit       *int                `json:"-"`
	Candidate         *Candidate          `json:"-"`
	artifactStdout    *[]byte             `json:"-"`
	artifactFile      *artifactDescriptor `json:"-"`
}

func execute(ctx context.Context, p Policy, t Task) (Terminal, error) {
	before, signature, err := workspaceState(ctx, p)
	if err != nil || before != t.BaseSHA {
		return Terminal{}, errors.New("workspace changed before launch")
	}
	spec, err := resolveProfile(p, t.Profile)
	if err != nil || !validTaskTimeout(p, spec, t.Timeout) || !validCommandSelection(spec, t.CommandVariant) || !validArtifactSelection(spec, t) {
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
		result, err = executeClaude(ctx, p, t, spec, env)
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
