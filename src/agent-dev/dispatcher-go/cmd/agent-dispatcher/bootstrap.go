package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// A new work item may bind one pre-created branch at an exact starting
// SHA before a PR exists. The first substantive commit is published once;
// only the coordinator creates the PR. Bind its identity durably before
// another development task, without modifying the immutable local policy.
func bootstrapMode(p Policy) bool {
	return p.PRPublication != nil && p.PRPublication.PR == 0
}

func withBoundPR(p Policy, number int64) Policy {
	q := *p.PRPublication
	q.PR = number
	q.BootstrapHead = ""
	p.PRPublication = &q
	return p
}

func publicationForRecord(p Policy, j *Journal, r Record) Policy {
	if p.DynamicWorkItems != nil {
		p = dynamicCatalog(p, j)
	}
	if p.PRPublications != nil && r.Advance != nil {
		selected := selectPublication(p, r.Advance.Branch)
		if bootstrapMode(selected) && r.Advance.PR > 0 && j.BoundPRs[r.Advance.Branch] == r.Advance.PR {
			return withBoundPR(selected, r.Advance.PR)
		}
		return selected
	}
	if bootstrapMode(p) && j.BoundPR > 0 && r.Advance != nil && r.Advance.PR == j.BoundPR {
		return withBoundPR(p, j.BoundPR)
	}
	return p
}

func initialAdvance(j *Journal) (Record, bool, error) {
	var first Record
	found := false
	for _, r := range j.Records {
		if r.Advance == nil || r.Advance.PR != 0 {
			continue
		}
		if found {
			return Record{}, false, errors.New("multiple bootstrap advances")
		}
		first, found = r, true
	}
	return first, found, nil
}

func validateBootstrapJournal(p Policy, j *Journal) error {
	if p.DynamicWorkItems != nil {
		return validateDynamicJournal(p, j)
	}
	if p.PRPublications != nil {
		return validateCatalogJournal(p, j)
	}
	if len(j.BoundPRs) != 0 || j.BoundPR < 0 || (!bootstrapMode(p) && j.BoundPR != 0) {
		return errors.New("invalid durable PR binding")
	}
	if !bootstrapMode(p) {
		return nil
	}
	first, found, err := initialAdvance(j)
	if err != nil {
		return err
	}
	if found && first.Advance.OldSHA != p.PRPublication.BootstrapHead {
		return errors.New("bootstrap journal input mismatch")
	}
	if j.BoundPR > 0 && (!found || first.State != "PUBLISHED") {
		return errors.New("PR binding requires published initial advance")
	}
	for _, r := range j.Records {
		if r.Advance != nil && r.Advance.PR != 0 && (j.BoundPR == 0 || r.Advance.PR != j.BoundPR) {
			return errors.New("advance outside durable PR binding")
		}
	}
	return nil
}

type bootstrapRemote interface {
	discoverPR(context.Context, Policy, string) (int64, error)
}

func requireNoBootstrapPR(ctx context.Context, p Policy, expected string, api remote) error {
	lookup, ok := api.(bootstrapRemote)
	if !ok {
		return errors.New("bootstrap lookup unavailable")
	}
	number, err := lookup.discoverPR(ctx, p, expected)
	if err != nil {
		return err // keeps a failed read classifiable and retryable
	}
	if number != 0 {
		return errors.New("bootstrap branch changed or PR already exists")
	}
	return nil
}

func admitPublication(ctx context.Context, dir string, p Policy, j *Journal, t Task, api remote) (Policy, bool, error) {
	if p.DynamicWorkItems != nil {
		if dynamicBranch(p, t.Branch) {
			if err := registerDynamicWorkItem(ctx, dir, p, j, t, api); err != nil {
				return p, false, err
			}
		}
		return admitPublication(ctx, dir, dynamicCatalog(p, j), j, t, api)
	}
	if p.PRPublications != nil {
		if !publicationTask(p, t) || validatePRPublication(p) != nil {
			return p, false, errors.New("task outside authorized publication catalog")
		}
		if err := validateCatalogJournal(p, j); err != nil {
			return p, false, err
		}
		selected := selectPublication(p, t.Branch)
		if !bootstrapMode(selected) {
			return selected, true, nil
		}
		return admitBootstrap(ctx, dir, selected, j, bootstrapJournalView(j, t.Branch), t, api, p)
	}
	if !bootstrapMode(p) {
		return p, true, nil
	}
	if err := validateBootstrapJournal(p, j); err != nil {
		return p, false, err
	}
	return admitBootstrap(ctx, dir, p, j, j, t, api, p)
}

func admitBootstrap(ctx context.Context, dir string, p Policy, j, view *Journal, t Task, api remote, original Policy) (Policy, bool, error) {
	if view.BoundPR > 0 {
		return withBoundPR(p, view.BoundPR), true, nil
	}
	first, found, err := initialAdvance(view)
	if err != nil {
		return p, false, err
	}
	if !found {
		if t.BaseSHA != p.PRPublication.BootstrapHead {
			return p, false, errors.New("bootstrap task input must equal approved starting SHA")
		}
		if err := requireNoBootstrapPR(ctx, p, t.BaseSHA, api); err != nil {
			return p, false, admissionReadError(ctx, dir, p, err)
		}
		return p, true, nil
	}
	if first.State != "PUBLISHED" || t.BaseSHA != first.Advance.NewSHA {
		return p, false, errors.New("first PR must be bound at the published bootstrap SHA")
	}
	lookup, ok := api.(bootstrapRemote)
	if !ok {
		return p, false, errors.New("bootstrap lookup unavailable")
	}
	number, err := lookup.discoverPR(ctx, p, first.Advance.NewSHA)
	if err != nil {
		return p, false, admissionReadError(ctx, dir, p, err)
	}
	if number == 0 {
		// No reservation and no mutation while the coordinator prepares PR.
		return p, false, nil
	}
	if number < 1 {
		return p, false, errors.New("invalid PR binding")
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		if p.GrantID != "" {
			return p, false, errStopped
		}
		return p, false, errors.New("PR binding outside active policy")
	}
	if original.PRPublications != nil {
		if err := bindCatalogPR(dir, original, j, t.Branch, number); err != nil {
			return p, false, err
		}
	} else {
		j.BoundPR = number
		if err := writeJournal(dir, j); err != nil {
			j.BoundPR = 0
			return p, false, err
		}
	}
	return withBoundPR(p, number), true, nil
}

// Only query the bound repository's open PRs for the exact head branch.
// At most one matching PR is allowed, including across different bases;
// per_page=2 suffices to detect ambiguity. Verify the full PR/ref again.
func (g github) discoverPR(ctx context.Context, p Policy, expected string) (int64, error) {
	if !bootstrapMode(p) || p.Repo != g.p.Repo || validatePRPublication(p) != nil {
		return 0, errors.New("bootstrap lookup outside policy")
	}
	head, err := g.prHead(ctx, p)
	if err != nil {
		return 0, err
	}
	if head != expected {
		return 0, errors.New("bootstrap head changed")
	}
	owner, _, _ := strings.Cut(p.Repo, "/")
	query := url.Values{"state": {"open"}, "head": {owner + ":" + p.PRPublication.Branch}, "per_page": {"2"}}
	var prs []prInfo
	if err := g.call(ctx, "pull-requests-read", nil, &prs, "--method", "GET", "repos/"+p.Repo+"/pulls?"+query.Encode()); err != nil {
		return 0, err
	}
	if prs == nil || len(prs) > 1 {
		return 0, errors.New("bootstrap PR lookup invalid or ambiguous")
	}
	if len(prs) == 0 {
		return 0, nil
	}
	number := prs[0].Number
	if number < 1 {
		return 0, errors.New("invalid bootstrap PR identity")
	}
	head, err = g.prHead(ctx, withBoundPR(p, number))
	if err != nil || head != expected {
		return 0, errors.New("discovered PR does not match bootstrap policy")
	}
	return number, nil
}
