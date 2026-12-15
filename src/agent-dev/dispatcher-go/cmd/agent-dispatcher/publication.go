package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var errResultAbsent = errors.New("result not observed; no repost")
var errResultConflict = errors.New("result or task identity conflict")

// The pending task and previous immutable results must still match their
// original transport identities. Never publish against an edited task.
func publicationSnapshot(all []Comment, j *Journal, p Policy, r Record) (int64, error) {
	if err := verifyPublishedHistory(all, j, p); err != nil {
		return 0, errResultConflict
	}
	seen := false
	for _, c := range all {
		if c.ID != r.CommentID {
			continue
		}
		if seen || c.User.ID != p.Author || c.IssueURL != issueURL(p) || c.Created == "" ||
			c.Created != c.Updated || digest([]byte(c.Body)) != r.TaskSHA {
			return 0, errResultConflict
		}
		seen = true
	}
	if !seen {
		return 0, errResultConflict
	}
	found, err := matchResult(all, r, p)
	if err != nil {
		return 0, errResultConflict
	}
	return found, nil
}

// Bounded GET-only reconciliation tolerates delayed visibility and transient
// reads. Never repeat POST, even when all reads report no matching comment.
func confirmPublication(ctx context.Context, j *Journal, p Policy, r Record, api remote, expected int64) (int64, error) {
	var lastErr error
	for i := 0; i < 3; i++ {
		if i != 0 {
			if err := waitForRead(ctx, time.Duration(i)*time.Second); err != nil {
				return 0, err
			}
		}
		all, err := api.comments(ctx)
		if err != nil {
			if !readRetryable(err) || ctx.Err() != nil {
				return 0, err
			}
			lastErr = err
			continue
		}
		lastErr = nil
		found, err := publicationSnapshot(all, j, p, r)
		if err != nil {
			return 0, err
		}
		if found != 0 {
			if expected != 0 && found != expected {
				return 0, errResultConflict
			}
			return found, nil
		}
	}
	if lastErr != nil {
		return 0, lastErr
	}
	return 0, errResultAbsent
}

func recordFailure(dir string, j *Journal, id, stage string, err, contextErr error, elapsed time.Duration) error {
	r, ok := j.Records[id]
	if !ok || r.State == "PUBLISHED" {
		return err
	}
	r.Failure = classifyTaskFailure(stage, err, contextErr, elapsed)
	if e := transition(dir, j, r); e != nil {
		return e
	}
	return err
}

func publish(parent context.Context, dir string, j *Journal, p Policy, r Record, api remote) error {
	ctx, cancel := context.WithTimeout(parent, resultPublicationBudget)
	defer cancel()
	start := time.Now()
	fail := func(stage string, err error) error {
		return recordFailure(dir, j, r.TaskID, stage, err, ctx.Err(), time.Since(start))
	}
	if err := verifyCommandDiagnostic(p, j, r); err != nil {
		return fail("RESULT_PREFLIGHT", err)
	}
	if err := verifyStoredArtifact(dir, p, j, r); err != nil {
		return fail("RESULT_PREFLIGHT", err)
	}
	all, err := api.comments(ctx)
	if err != nil {
		return fail("RESULT_PREFLIGHT", err)
	}
	found, err := publicationSnapshot(all, j, p, r)
	if err != nil {
		return fail("RESULT_PREFLIGHT", err)
	}
	if found == 0 {
		if r.State == "PUBLISHING" {
			found, err = confirmPublication(ctx, j, p, r, api, 0)
			if err != nil {
				return fail("RESULT_RECONCILE", err)
			}
		} else {
			if r.State != "READY" {
				return errors.New("invalid publication state")
			}
			// The exact bytes of the sole POST are inspected again, also on
			// recovery paths. Scanning is not a mutation and may repeat.
			if err := scanInputs(ctx, p.scannerPath(), [][]byte{[]byte(r.Body)}); err != nil {
				return fail("RESULT_PREFLIGHT", err)
			}
			r.State, r.Failure = "PUBLISHING", nil
			if err := transition(dir, j, r); err != nil {
				return err
			}
			if ctx.Err() != nil || !allowed(dir, p) {
				return fail("RESULT_POST", errStopped)
			}
			// Durable intent precedes the sole POST, even on transport failure.
			c, postErr := api.post(ctx, r.Body)
			if postErr == nil {
				found, err = matchResult([]Comment{c}, r, p)
				if err != nil || found == 0 {
					return fail("RESULT_POST", errResultConflict)
				}
			}
			confirmed, err := confirmPublication(ctx, j, p, r, api, found)
			if err != nil {
				if errors.Is(err, errResultAbsent) && postErr != nil {
					return fail("RESULT_POST", postErr)
				}
				return fail("RESULT_READBACK", err)
			}
			found = confirmed
		}
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return fail("RESULT_READBACK", errStopped)
	}
	r.State, r.RemoteID, r.Failure = "PUBLISHED", found, nil
	if err := transition(dir, j, r); err != nil {
		return err
	}
	fmt.Printf("PUBLISHED task=%s comment=%d\n", r.TaskID, found)
	return nil
}

// Explicit owner recovery, not a polling session. Only an existing durable
// PUBLISHING intent may be reconciled; no task admission, POST, PATCH or push.
func reconcileOnly(dir string) error {
	containerLock, err := lockDispatcher()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	p, j, err := loadState(dir)
	if err != nil {
		return err
	}
	if !allowed(dir, p) {
		return errStopped
	}
	ctx, cancel := context.WithDeadline(context.Background(), p.Expires)
	defer cancel()
	api := github{p: p}
	if err := api.verify(ctx); err != nil {
		return err
	}
	return reconcilePending(ctx, dir, j, p, api)
}

func reconcilePending(parent context.Context, dir string, j *Journal, p Policy, api remote) error {
	if parent.Err() != nil || !allowed(dir, p) {
		return errStopped
	}
	var pending *Record
	for _, r := range j.Records {
		if r.State == "PUBLISHING" {
			copy := r
			pending = &copy
		} else if r.State != "PUBLISHED" {
			return errors.New("reconciliation requires existing publication intent")
		}
	}
	if pending == nil {
		return errors.New("no pending publication")
	}
	// A missing result is not evidence that the POST never reached GitHub.
	// In this explicit mode leave the original evidence unchanged on failure.
	ctx, bound := context.WithTimeout(parent, resultPublicationBudget)
	defer bound()
	if err := verifyCommandDiagnostic(p, j, *pending); err != nil {
		return err
	}
	if err := verifyStoredArtifact(dir, p, j, *pending); err != nil {
		return err
	}
	found, err := confirmPublication(ctx, j, p, *pending, api, 0)
	if err != nil {
		return err
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return errStopped
	}
	pending.State, pending.RemoteID, pending.Failure = "PUBLISHED", found, nil
	if err := transition(dir, j, *pending); err != nil {
		return err
	}
	fmt.Printf("RECONCILED task=%s comment=%d\n", pending.TaskID, found)
	return nil
}
