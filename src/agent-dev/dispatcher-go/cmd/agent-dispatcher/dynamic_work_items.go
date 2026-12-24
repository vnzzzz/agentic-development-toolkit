package main

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
)

// An explicit finite local delegation, distinct from read branch scope.
// Only a fresh grant-specific namespace is writable by this contract.
type DynamicWorkItems struct {
	Base     string   `json:"base"`
	Profiles []string `json:"profiles"`
	MaxItems int      `json:"max_items"`
}

func dynamicNamespace(p Policy) string {
	if p.DynamicWorkItems == nil || !grantIDRE.MatchString(p.GrantID) {
		return ""
	}
	return "agent/" + p.GrantID + "/"
}

func dynamicBranch(p Policy, branch string) bool {
	prefix := dynamicNamespace(p)
	return prefix != "" && strings.HasPrefix(branch, prefix) && idRE.MatchString(strings.TrimPrefix(branch, prefix))
}

func dynamicProfile(p Policy, profile string) bool {
	return p.DynamicWorkItems != nil && slices.Contains(p.DynamicWorkItems.Profiles, profile)
}

func validateDynamicWorkItems(p Policy) error {
	q := p.DynamicWorkItems
	if q == nil || p.PRPublication != nil ||
		p.StateStorage != "persistent" || len(p.ApprovedHeads) != 0 || len(p.ApprovedBranches) < 1 ||
		len(p.ApprovedBranches) > 31 || !validBranch(q.Base) || strings.HasPrefix(q.Base, "agent/") ||
		!slices.Contains(p.ApprovedBranches, q.Base) || q.MaxItems < 1 || q.MaxItems > maxPublicationBindings ||
		q.MaxItems > p.MaxTasks || len(q.Profiles) < 1 || len(q.Profiles)*q.MaxItems > 32 ||
		(p.GrantID != "" && !grantIDRE.MatchString(p.GrantID)) {
		return errors.New("invalid dynamic work-item delegation")
	}
	// Validate explicit catalog entries independently of the delegated
	// namespace, then apply the shared item and profile-reference caps.
	if p.PRPublications != nil {
		static := p
		static.DynamicWorkItems = nil
		if err := validatePublicationCatalog(static); err != nil {
			return err
		}
		if len(p.PRPublications)+q.MaxItems > maxPublicationBindings ||
			len(p.PRPublications)+q.MaxItems > p.MaxTasks {
			return errors.New("combined publication item cap exceeded")
		}
		profiles := len(q.Profiles) * q.MaxItems
		for _, binding := range p.PRPublications {
			profiles += len(binding.Profiles)
			if namespace := dynamicNamespace(p); namespace != "" && strings.HasPrefix(binding.Branch, namespace) {
				return errors.New("static publication overlaps delegated namespace")
			}
		}
		if profiles > 32 {
			return errors.New("combined publication profile cap exceeded")
		}
	}
	seen := map[string]bool{}
	for _, name := range q.Profiles {
		if seen[name] || p.Profiles[name].Mode != "goal-development" {
			return errors.New("invalid delegated development profile")
		}
		seen[name] = true
	}
	return nil
}

func remainingWorkItems(p Policy, j *Journal) int {
	if p.DynamicWorkItems == nil {
		return 0
	}
	return max(0, p.DynamicWorkItems.MaxItems-len(j.DynamicItems))
}

// Derive an exact catalog from durable start SHAs and the immutable envelope.
// The original stored policy and policy SHA never change.
func dynamicCatalog(p Policy, j *Journal) Policy {
	if p.DynamicWorkItems == nil {
		return p
	}
	q := p.DynamicWorkItems
	namespace := dynamicNamespace(p)
	p.DynamicWorkItems = nil
	p.PRPublications = slices.Clone(p.PRPublications)
	p.ApprovedBranches = slices.Clone(p.ApprovedBranches)
	if !slices.Contains(p.ApprovedBranches, namespace) {
		p.ApprovedBranches = append(p.ApprovedBranches, namespace)
	}
	for _, branch := range slices.Sorted(maps.Keys(j.DynamicItems)) {
		p.PRPublications = append(p.PRPublications, PRPublication{
			Branch: branch, Base: q.Base, Profiles: slices.Clone(q.Profiles), BootstrapHead: j.DynamicItems[branch],
		})
	}
	return p
}

func validateDynamicJournal(p Policy, j *Journal) error {
	if validateDynamicWorkItems(p) != nil || dynamicNamespace(p) == "" ||
		len(j.DynamicItems) > p.DynamicWorkItems.MaxItems || j.BoundPR != 0 {
		return errors.New("invalid dynamic work-item journal")
	}
	for branch, sha := range j.DynamicItems {
		if !dynamicBranch(p, branch) || !shaRE.MatchString(sha) {
			return errors.New("invalid retained dynamic binding")
		}
	}
	if len(j.DynamicItems) == 0 && len(p.PRPublications) == 0 {
		if len(j.BoundPRs) != 0 {
			return errors.New("PR bound without dynamic registration")
		}
		for _, r := range j.Records {
			if r.Advance != nil {
				return errors.New("advance without dynamic registration")
			}
		}
		return nil
	}
	return validateCatalogJournal(dynamicCatalog(p, j), j)
}

// A confirmed pre-reservation SHA mismatch is correctable. Never use this
// sentinel for failed reads, invalid identities or uncertain mutations.
var errDynamicStartStale = errors.New("dynamic start SHA no longer current")

func checkDynamicAdmission(p Policy, j *Journal, t Task) error {
	if !dynamicBranch(p, t.Branch) || !dynamicProfile(p, t.Profile) {
		return rejectScope
	}
	if _, ok := j.DynamicItems[t.Branch]; ok {
		// Selection must not classify start drift before exact comment
		// re-fetch and remote identity/PR-history proof.
		return nil
	}
	if remainingWorkItems(p, j) == 0 || t.Branch != dynamicNamespace(p)+t.ID {
		return rejectScope
	}
	return nil
}

type dynamicStartRemote interface {
	proveDynamicStart(context.Context, Policy, string, string) error
}

func registerDynamicWorkItem(ctx context.Context, dir string, p Policy, j *Journal, t Task, api remote) error {
	if err := validateDynamicJournal(p, j); err != nil {
		return err
	}
	if err := checkDynamicAdmission(p, j, t); err != nil {
		return err
	}
	start, registered := j.DynamicItems[t.Branch]
	if registered {
		_, advanced, err := initialAdvance(bootstrapJournalView(j, t.Branch))
		if err != nil || advanced {
			return err
		}
	}
	prover, ok := api.(dynamicStartRemote)
	if !ok {
		return errors.New("dynamic start proof unavailable")
	}
	expected := t.BaseSHA
	if registered {
		expected = start
	}
	if err := prover.proveDynamicStart(ctx, p, t.Branch, expected); err != nil {
		return admissionReadError(ctx, dir, p, err)
	}
	if ctx.Err() != nil || !allowed(dir, p) {
		return errStopped
	}
	if registered {
		if t.BaseSHA != start {
			return errDynamicStartStale
		}
		return nil // reverified existing immutable starting SHA
	}
	before := j.DynamicItems
	j.DynamicItems = maps.Clone(before)
	if j.DynamicItems == nil {
		j.DynamicItems = map[string]string{}
	}
	j.DynamicItems[t.Branch] = t.BaseSHA
	if err := validateDynamicJournal(p, j); err != nil {
		j.DynamicItems = before
		return err
	}
	if err := writeJournal(dir, j); err != nil {
		j.DynamicItems = before
		return err
	}
	return nil
}

// No claim of branch creator provenance: the coordinator and repository
// writers are trusted. Exact current base, no PR history and a branch that is
// either absent or still at that base is the explicit admission contract.
// Recheck before initial push, which creates an absent branch.
func (g github) proveDynamicStart(ctx context.Context, p Policy, branch, sha string) error {
	if !reflect.DeepEqual(p, g.p) || validateDynamicWorkItems(p) != nil ||
		!dynamicBranch(p, branch) || !shaRE.MatchString(sha) {
		return errors.New("dynamic proof outside grant")
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.call(ctx, "metadata-read", nil, &repo, "--method", "GET", "repos/"+p.Repo); err != nil {
		return err
	}
	if repo.DefaultBranch == "" || branch == repo.DefaultBranch {
		return errors.New("dynamic default branch forbidden")
	}
	base, err := g.branchHead(ctx, p.DynamicWorkItems.Base)
	if err != nil {
		return err
	}
	if base == "" {
		return errors.New("dynamic base branch missing")
	}
	head, err := g.branchHead(ctx, branch)
	if err != nil {
		return err
	}
	owner, _, _ := strings.Cut(p.Repo, "/")
	query := url.Values{"state": {"all"}, "head": {owner + ":" + branch}, "per_page": {"2"}}
	var prs []prInfo
	if err := g.call(ctx, "pull-requests-read", nil, &prs, "--method", "GET", "repos/"+p.Repo+"/pulls?"+query.Encode()); err != nil {
		return err
	}
	if prs == nil || len(prs) != 0 {
		return errors.New("dynamic branch has existing PR history")
	}
	if base != sha || (head != "" && head != sha) {
		return errDynamicStartStale
	}
	return nil
}

// Unlike git/ref, matching-refs answers an absent ref with a successful list,
// so absence is distinguishable from a transport or permission failure.
func (g github) branchHead(ctx context.Context, name string) (string, error) {
	var refs []branchReference
	if err := g.call(ctx, "contents-read", nil, &refs, "--method", "GET", "repos/"+g.p.Repo+"/git/matching-refs/heads/"+name); err != nil {
		return "", err
	}
	return exactBranchHead(refs, name)
}

// Where a task on branch starts. A registered work item that has published
// nothing may not exist remotely yet; its input is then the delegated base.
func (g github) sourceBranch(ctx context.Context, branch, sha string) (string, branchReference, error) {
	var ref branchReference
	name := branch
	if dynamicBranch(g.p, branch) {
		head, err := g.branchHead(ctx, branch)
		if err != nil {
			return "", ref, err
		}
		if head == "" {
			_, j, err := loadHistory(g.dir)
			if err != nil || j.DynamicItems[branch] != sha {
				return "", ref, errors.New("dynamic branch absent without matching registration")
			}
			name = g.p.DynamicWorkItems.Base
		}
	}
	err := g.call(ctx, "contents-read", nil, &ref, "--method", "GET", "repos/"+g.p.Repo+"/git/ref/heads/"+name)
	return name, ref, err
}

// matching-refs matches by prefix. Return the exact branch head, or "" when the
// listing proves the branch is absent.
func exactBranchHead(refs []branchReference, name string) (string, error) {
	if refs == nil {
		return "", errors.New("dynamic ref listing invalid")
	}
	for _, ref := range refs {
		if ref.Ref != "refs/heads/"+name {
			continue
		}
		if ref.Object.Type != "commit" || !shaRE.MatchString(ref.Object.SHA) {
			return "", errors.New("dynamic ref identity invalid")
		}
		return ref.Object.SHA, nil
	}
	return "", nil
}

// Read-only discovery can inspect a prospective PR. A delegated push needs
// both the exact durable bound identity and the persisted ADVANCING intent.
func dynamicPublicationBound(original Policy, j *Journal, selected Policy, advance *PRAdvance) bool {
	if validateDynamicJournal(original, j) != nil || selected.PRPublication == nil ||
		!publicationTransportBound(dynamicCatalog(original, j), selected) {
		return false
	}
	q := selected.PRPublication
	// The combined catalog contains both explicitly authorized static
	// bindings and durable dynamic registrations. A static existing PR
	// is immutable policy authority; a bootstrap PR uses its journal binding.
	expected := j.BoundPRs[q.Branch]
	if binding := publicationBinding(original, q.Branch); binding != nil && binding.PR > 0 {
		expected = binding.PR
	}
	if advance == nil {
		return true
	}
	if q.PR != expected || advance.PR != q.PR || advance.Branch != q.Branch {
		return false
	}
	for _, r := range j.Records {
		if r.State == "ADVANCING" && r.Advance != nil && *r.Advance == *advance &&
			validateAdvanceRecord(selected, r) == nil {
			return true
		}
	}
	return false
}

func (g github) publicationBound(selected Policy, advance *PRAdvance) bool {
	if g.p.DynamicWorkItems == nil {
		return publicationTransportBound(g.p, selected)
	}
	if g.dir == "" {
		return false
	}
	p, j, err := loadHistory(g.dir)
	return err == nil && reflect.DeepEqual(g.p, p) && dynamicPublicationBound(p, j, selected, advance)
}
