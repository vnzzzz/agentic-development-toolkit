package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Abandonment is an explicit Owner decision to retire unknown work, not
// evidence that execution or remote mutation did not occur. The original
// journal stays immutable and continues to reserve every task identity.
type grantAbandonment struct {
	PolicySHA  string    `json:"policy_sha256"`
	JournalSHA string    `json:"journal_sha256"`
	At         time.Time `json:"abandoned_at"`
}

func grantJournalDigest(g retainedGrant) (string, error) {
	data, err := json.Marshal(g.Journal)
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

func unresolvedGrant(g retainedGrant) bool {
	if g.Journal.Status != nil && g.Journal.Status.Intent && g.Journal.Status.CommentID == 0 {
		return true
	}
	for _, r := range g.Journal.Records {
		if r.State != "PUBLISHED" {
			return true
		}
	}
	return false
}

func readGrantAbandonment(g retainedGrant) (bool, error) {
	path := filepath.Join(g.Dir, "abandoned.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	data, err := readPrivate(path, 4096)
	if err != nil {
		return false, err
	}
	var a grantAbandonment
	sha, hashErr := grantJournalDigest(g)
	if err := decodeStrict(data, &a); err != nil || hashErr != nil ||
		a.PolicySHA != g.Journal.PolicySHA || a.JournalSHA != sha ||
		a.At.IsZero() || !unresolvedGrant(g) ||
		privateInfo(filepath.Join(g.Dir, "STOP"), 0600, false) != nil {
		return false, errors.New("invalid abandonment evidence")
	}
	return true, nil
}

// Recovery is exclusive with both supervisor and legacy execution. Never
// use a new grant to bypass an unresolved record or delete its journal.
func withGrantRecovery(root, id string, fn func(grantInventory, retainedGrant) error) error {
	return withGrantRecoveryUsing(root, id, lockDispatcher, fn)
}

func withGrantRecoveryUsing(root, id string, lockContainer func() (*os.File, error), fn func(grantInventory, retainedGrant) error) error {
	containerLock, err := lockContainer()
	if err != nil {
		return err
	}
	defer containerLock.Close()
	lock, err := lockState(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.Policy.GrantID != id {
			continue
		}
		if g.Abandoned {
			return errors.New("grant already abandoned; no recovery mutation")
		}
		grantLock, err := lockState(g.Dir)
		if err != nil {
			return err
		}
		defer grantLock.Close()
		return fn(i, g)
	}
	return errors.New("unknown grant")
}

func abandonGrant(root, id, expected string) error {
	return abandonGrantUsing(root, id, expected, lockDispatcher)
}

func abandonGrantUsing(root, id, expected string, lockContainer func() (*os.File, error)) error {
	return withGrantRecoveryUsing(root, id, lockContainer, func(_ grantInventory, g retainedGrant) error {
		return abandonLocked(g, expected)
	})
}

// The caller holds the container, root and grant locks, so the journal read
// into g cannot change before abandoned.json binds to its digest.
func abandonLocked(g retainedGrant, expected string) error {
	sha, err := grantJournalDigest(g)
	if err != nil || sha != expected || !unresolvedGrant(g) {
		return errors.New("journal changed or no unresolved evidence")
	}
	if err := privateInfo(filepath.Join(g.Dir, "STOP"), 0600, false); err != nil {
		return errors.New("revoke grant before abandoning unknown work")
	}
	data, err := json.Marshal(grantAbandonment{PolicySHA: g.Journal.PolicySHA, JournalSHA: sha, At: time.Now().UTC()})
	if err != nil {
		return err
	}
	return writeNew(filepath.Join(g.Dir, "abandoned.json"), data)
}

// Local explicit recovery authorizes bounded readback of an existing intent
// even after expiry/revocation. It never launches a worker or repeats a push
// or POST. Publishing a READY record is a separate, still-authorized action.
func recoverGrantPublication(root, id string, publishReady bool) error {
	return withGrantRecovery(root, id, func(i grantInventory, g retainedGrant) error {
		p, j := g.Policy, g.Journal
		if err := supervisorIdentity(i); err != nil {
			return err
		}
		if err := validateGrantRecoveryEnvironment(p, publishReady); err != nil {
			return err
		}
		var pending *Record
		for _, r := range j.Records {
			if r.State != "PUBLISHED" {
				copy := r
				pending = &copy
			}
		}
		statusPending := j.Status != nil && j.Status.Intent && j.Status.CommentID == 0
		if pending == nil && (publishReady || !statusPending) {
			return errors.New("no unresolved publication intent")
		}
		if publishReady && statusPending {
			return errors.New("reconcile status creation before READY publication")
		}
		ctx, cancel := context.WithTimeout(context.Background(), resultPublicationBudget)
		defer cancel()
		api := github{p: p, dir: g.Dir}
		if err := api.verifyScope(ctx, publishReady); err != nil {
			return err
		}
		if !publishReady && statusPending {
			if err := reconcileGrantStatus(ctx, g, api); err != nil {
				return err
			}
			if pending == nil {
				return nil
			}
		}
		r := *pending
		if publishReady {
			if r.State != "READY" || !allowed(g.Dir, p) {
				return errors.New("READY publication requires an active grant")
			}
			grantCtx, bound := context.WithDeadline(ctx, p.Expires)
			defer bound()
			watchGate(grantCtx, bound, func() bool { return allowed(g.Dir, p) })
			return publish(grantCtx, g.Dir, j, p, r, api)
		}
		return reconcileGrantReadback(ctx, g, r, api)
	})
}

func validateGrantRecoveryEnvironment(p Policy, publishReady bool) error {
	if publishReady {
		return validatePolicyEnvironment(p)
	}
	return validateTransportWorkspace(p)
}

// Reuse the same publisher/session/policy identity checks as live startup,
// but never enter the observer's POST/PATCH path during explicit recovery.
func reconcileGrantStatus(ctx context.Context, g retainedGrant, api remote) error {
	p, j := g.Policy, g.Journal
	if err := validateStatusBinding(p, j.Status); err != nil {
		return err
	}
	b := j.Status
	if b == nil || !b.Intent || b.CommentID != 0 {
		return errors.New("no unresolved status creation intent")
	}
	all, err := api.comments(ctx)
	if err != nil {
		return err
	}
	id, err := findStatus(all, p, b, initialStatusSnapshot(p, j))
	if err != nil {
		return err
	}
	if id == 0 {
		return errors.New("status creation not observed; no repost")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.CommentID = id
	return writeJournal(g.Dir, j)
}

func reconcileGrantReadback(ctx context.Context, g retainedGrant, r Record, api remote) error {
	p, j := g.Policy, g.Journal
	switch r.State {
	case "PUBLISHING":
		found, err := confirmPublication(ctx, j, p, r, api, 0)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.State, r.RemoteID, r.Failure = "PUBLISHED", found, nil
	case "ADVANCING":
		p = publicationForRecord(p, j, r)
		if err := validateAdvanceRecord(p, r); err != nil {
			return err
		}
		if err := requirePRHead(ctx, p, r.Advance.NewSHA, api); err != nil {
			return errAdvanceUnconfirmed
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.State, r.Failure = "READY", nil
	default:
		return errors.New("readback requires durable POST or PR advance intent")
	}
	return transition(g.Dir, j, r)
}
