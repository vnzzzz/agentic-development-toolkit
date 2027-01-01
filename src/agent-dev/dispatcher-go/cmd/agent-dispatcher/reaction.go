package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Advisory UI must not consume an unbounded part of a task's deadline.
const reactionBudget = 5 * time.Second

// Reactions are advisory UI only. The journal and verified result remain
// authoritative; no extra durable state, retry or reconciliation is required.
type reactionRemote interface {
	react(context.Context, int64, string) error
}

func (g github) react(ctx context.Context, id int64, content string) error {
	if id <= g.p.After || id <= 0 {
		return errors.New("invalid reaction comment")
	}
	switch content {
	case "eyes", "rocket", "hooray", "confused":
	default:
		return errors.New("invalid reaction content")
	}
	data, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		return err
	}
	var out struct {
		ID      int64  `json:"id"`
		Content string `json:"content"`
		User    struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	if err := g.call(ctx, "api-comment", data, &out, "--method", "POST",
		"repos/"+g.p.Repo+"/issues/comments/"+decimal(id)+"/reactions", "--input", "-"); err != nil {
		return err
	}
	if out.ID <= 0 || out.Content != content || out.User.ID != g.p.Publisher {
		return errors.New("reaction response identity mismatch")
	}
	return nil
}

func notifyTaskReaction(parent context.Context, dir string, p Policy, api remote, id int64, content string) {
	reactor, ok := api.(reactionRemote)
	if !ok || id <= p.After || id <= 0 || parent.Err() != nil || !allowed(dir, p) {
		return
	}
	ctx, cancel := context.WithTimeout(parent, reactionBudget)
	defer cancel()
	if err := reactor.react(ctx, id, content); err != nil {
		// Only a fixed category and known comment ID are logged, never raw output.
		fmt.Printf("REACTION_UNCONFIRMED comment=%d content=%s\n", id, content)
	}
}

func notifyTaskFinished(ctx context.Context, dir string, p Policy, api remote, r Record, runErr error) {
	if r.State == "PUBLISHED" {
		m, err := parseResultMetadata(r.Body)
		if err != nil {
			return
		}
		content := "hooray"
		if (m.ExitCode != nil && *m.ExitCode != 0) || m.Outcome == "DEVELOPMENT_VERIFICATION_FAILED" {
			content = "confused"
		}
		notifyTaskReaction(ctx, dir, p, api, r.CommentID, content)
	} else if runErr != nil {
		notifyTaskReaction(ctx, dir, p, api, r.CommentID, "confused")
	}
}
