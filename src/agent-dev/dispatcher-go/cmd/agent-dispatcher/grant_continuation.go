package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"syscall"
	"time"
)

type continuedPR struct {
	Binding PRPublication `json:"binding"`
	Head    string        `json:"head"`
}

// Only immutable static bindings or durably bound bootstrap items are
// selectable. Never import an old journal or implicit namespace authority.
func continuationBindings(g retainedGrant) []PRPublication {
	p := dynamicCatalog(g.Policy, g.Journal)
	bindings := slices.Clone(p.PRPublications)
	if p.PRPublication != nil {
		bindings = append(bindings, *p.PRPublication)
	}
	out := make([]PRPublication, 0, len(bindings))
	for _, q := range bindings {
		if q.PR == 0 {
			q.PR = g.Journal.BoundPRs[q.Branch]
			if p.PRPublications == nil {
				q.PR = g.Journal.BoundPR
			}
		}
		if q.PR > 0 {
			q.BootstrapHead = ""
			out = append(out, q)
		}
	}
	return out
}

func latestPublishedHead(g retainedGrant, branch string) string {
	var head string
	var latest int64
	for _, r := range g.Journal.Records {
		if r.State == "PUBLISHED" && r.Advance != nil && r.Advance.Branch == branch && r.RemoteID > latest {
			head, latest = r.Advance.NewSHA, r.RemoteID
		}
	}
	return head
}

func continuedPolicy(p Policy, old retainedGrant, grants []retainedGrant, selected []int64) (Policy, []continuedPR, error) {
	if len(selected) > maxPublicationBindings {
		return p, nil, errors.New("too many continuation PRs")
	}
	p.PRPublication, p.PRPublications = nil, nil
	p.ApprovedBranches = slices.Clone(p.ApprovedBranches)
	bindings := continuationBindings(old)
	var continued []continuedPR
	seen := map[int64]bool{}
	for _, number := range slices.Sorted(slices.Values(selected)) {
		if number < 1 || seen[number] {
			return p, nil, errors.New("duplicate or invalid continuation PR")
		}
		seen[number] = true
		var q PRPublication
		for _, binding := range bindings {
			if binding.PR == number {
				q = binding
				break
			}
		}
		if q.PR == 0 {
			return p, nil, errors.New("PR is not a retained approved or durably bound work item")
		}
		for _, g := range grants {
			if g.Policy.GrantID == old.Policy.GrantID || !allowed(g.Dir, g.Policy) || taskLimitReached(g.Policy, g.Journal) {
				continue
			}
			// Even an unbound bootstrap on the same branch conflicts.
			catalog := dynamicCatalog(g.Policy, g.Journal)
			if dynamicBranch(g.Policy, q.Branch) {
				return p, nil, errors.New("continuation overlaps eligible dynamic namespace")
			}
			if binding := publicationBinding(catalog, q.Branch); binding != nil && binding.Branch == q.Branch {
				return p, nil, errors.New("continuation branch already authorized by an eligible grant")
			}
			for _, binding := range continuationBindings(g) {
				if binding.PR == q.PR {
					return p, nil, errors.New("continuation PR already authorized by an eligible grant")
				}
			}
		}
		if !approvedBranch(p, q.Branch) {
			p.ApprovedBranches = append(p.ApprovedBranches, q.Branch)
		}
		p.PRPublications = append(p.PRPublications, q)
		continued = append(continued, continuedPR{Binding: q, Head: latestPublishedHead(old, q.Branch)})
	}
	if len(p.PRPublications) > p.MaxTasks {
		return p, nil, errors.New("continuation item count exceeds task cap")
	}
	return p, continued, nil
}

func continuationSource(grants []retainedGrant, id string) retainedGrant {
	for _, g := range grants {
		if g.Policy.GrantID == id {
			return g
		}
	}
	return retainedGrant{}
}

func bindContinuationProof(plan grantRenewalPlan, heads map[int64]string) (grantRenewalPlan, error) {
	if len(heads) != len(plan.ContinuedPRs) {
		return plan, errors.New("incomplete continuation proof")
	}
	for i, q := range plan.ContinuedPRs {
		head := heads[q.Binding.PR]
		if !shaRE.MatchString(head) || (q.Head != "" && q.Head != head) {
			return plan, errors.New("continuation PR head differs from retained published advance")
		}
		plan.ContinuedPRs[i].Head = head
	}
	data, err := json.Marshal(struct {
		LocalApproval string
		Continued     []continuedPR
	}{plan.ApprovalSHA, plan.ContinuedPRs})
	if err != nil {
		return plan, err
	}
	plan.ApprovalSHA = digest(data)
	return plan, nil
}

func renewGrantContinuing(root, source string, expires time.Time, tasks int, after int64, approve string, selected []int64, prove func(retainedGrant, []continuedPR) (map[int64]string, error)) (grantRenewalPlan, string, error) {
	var empty grantRenewalPlan
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return empty, "", err
	}
	initial, _, err := planGrantRenewalSelected(root, i, grants, source, expires, tasks, after, selected)
	if err != nil {
		return empty, "", err
	}
	// The Supervisor must continue polling while remote reads are pending.
	heads, err := prove(continuationSource(grants, source), initial.ContinuedPRs)
	if err != nil {
		return empty, "", err
	}
	lock, err := lockNamedState(root, "inventory.lock")
	if err != nil {
		return empty, "", err
	}
	defer lock.Close()
	i, grants, err = readInventory(root)
	if err != nil {
		return empty, "", err
	}
	plan, p, err := planGrantRenewalSelected(root, i, grants, source, expires, tasks, after, selected)
	if err != nil {
		return empty, "", err
	}
	if plan.ApprovalSHA != initial.ApprovalSHA {
		return empty, "", errors.New("renewal changed during PR verification; preview again")
	}
	plan, err = bindContinuationProof(plan, heads)
	if err != nil || approve == "" {
		return plan, "", err
	}
	if approve != plan.ApprovalSHA {
		return plan, "", errors.New("renewal approval digest mismatch; preview again")
	}
	id, err := enrollGrantLocked(root, i, p)
	return plan, id, err
}

func readContinuationHeads(old retainedGrant, continued []continuedPR) (map[int64]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	api := github{p: old.Policy, dir: old.Dir}
	if err := api.verifyScope(ctx, false); err != nil {
		return nil, err
	}
	catalog := dynamicCatalog(old.Policy, old.Journal)
	heads := make(map[int64]string, len(continued))
	for _, q := range continued {
		p := selectPublication(catalog, q.Binding.Branch)
		if bootstrapMode(p) {
			p = withBoundPR(p, q.Binding.PR)
		}
		head, err := api.prHead(ctx, p)
		if err != nil {
			return nil, err
		}
		heads[q.Binding.PR] = head
	}
	return heads, nil
}

// Use the already configured Dispatcher App from the retained workspace.
// The original local-only renewal path does not require network access.
func supervisorAppSession(root, command string, args []string) error {
	i, _, err := snapshotInventory(root)
	if err != nil {
		return err
	}
	if os.Getenv("AGENT_GITHUB_PROFILE") != "" {
		return supervisorIdentity(i)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Chdir(i.Workspace); err != nil {
		return err
	}
	wrapper := "/usr/local/bin/agent-github-auth"
	return syscall.Exec(wrapper, append([]string{wrapper, "dispatcher", "--", executable, command}, args...), os.Environ())
}
