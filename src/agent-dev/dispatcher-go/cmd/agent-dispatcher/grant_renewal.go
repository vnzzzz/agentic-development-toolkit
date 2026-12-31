package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Renewal is a new local authorization, not an extension of the original
// immutable grant. Preview binds the complete candidate and retired source.
type grantRenewalPlan struct {
	SourceGrant      string            `json:"source_grant_id"`
	SourcePolicySHA  string            `json:"source_policy_sha256"`
	SourceJournalSHA string            `json:"source_journal_sha256"`
	Repo             string            `json:"repo"`
	Issue            int64             `json:"issue"`
	ApprovedHeads    []string          `json:"approved_heads,omitempty"`
	ApprovedBranches []string          `json:"approved_branches,omitempty"`
	ProfileNames     []string          `json:"profile_names"`
	Expires          time.Time         `json:"expires_at"`
	MaxTasks         int               `json:"max_tasks"`
	After            int64             `json:"after_comment_id"`
	SlotsRemaining   int               `json:"grant_slots_remaining"`
	Enrollable       int               `json:"enrollable_grants"`
	Retained         int               `json:"retained_grants"`
	ApprovalSHA      string            `json:"approval_sha256"`
	DynamicWorkItems *DynamicWorkItems `json:"dynamic_work_items,omitempty"`
	SourceNamespace  string            `json:"source_namespace,omitempty"`
	ContinuedPRs     []continuedPR     `json:"continued_prs,omitempty"`
}

// Use known local history; a fresh random grant ID also prevents old tasks matching.
func renewalWatermark(grants []retainedGrant, issue int64) int64 {
	var after int64
	for _, g := range grants {
		if g.Policy.Issue != issue {
			continue
		}
		after = max(after, g.Policy.After)
		if g.Journal.Status != nil {
			after = max(after, g.Journal.Status.CommentID)
		}
		for _, r := range g.Journal.Records {
			after = max(after, r.CommentID, r.RemoteID)
		}
		for _, r := range g.Journal.Rejections {
			after = max(after, r.CommentID)
		}
	}
	return after
}

func planGrantRenewal(root string, i grantInventory, grants []retainedGrant, source string, expires time.Time, tasks int, after int64) (grantRenewalPlan, Policy, error) {
	return planGrantRenewalSelected(root, i, grants, source, expires, tasks, after, nil)
}

func planGrantRenewalSelected(root string, i grantInventory, grants []retainedGrant, source string, expires time.Time, tasks int, after int64, selected []int64) (grantRenewalPlan, Policy, error) {
	var plan grantRenewalPlan
	var p Policy
	if !grantIDRE.MatchString(source) || !time.Now().Before(expires) || tasks < 1 || tasks > 32 || after < 0 {
		return plan, p, errors.New("explicit future expiry, 1–32 tasks and source grant required")
	}
	if supervisorStopped(root) {
		return plan, p, errors.New("supervisor stopped; owner recovery required")
	}
	if err := enrollmentCapacity(grants, time.Now()); err != nil {
		return plan, p, err
	}
	if _, err := grantHistory(grants, ""); err != nil {
		return plan, p, err
	}
	var old *retainedGrant
	for n := range grants {
		if grants[n].Policy.GrantID == source {
			old = &grants[n]
			break
		}
	}
	if old == nil || old.Abandoned || unresolvedGrant(*old) {
		return plan, p, errors.New("renewal requires a known, resolved source grant")
	}
	if len(selected) == 0 && (old.Policy.PRPublication != nil || old.Policy.PRPublications != nil) {
		return plan, p, errors.New("existing PR publication bindings require explicit new authorization")
	}
	stop := filepath.Join(old.Dir, "STOP")
	_, err := os.Lstat(stop)
	if err == nil {
		if err := privateInfo(stop, 0600, false); err != nil {
			return plan, p, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return plan, p, err
	} else if time.Now().Before(old.Policy.Expires) && !taskLimitReached(old.Policy, old.Journal) {
		return plan, p, errors.New("source grant still eligible; wait for retirement or revoke explicitly")
	}
	watermark := renewalWatermark(grants, old.Policy.Issue)
	if after == 0 {
		after = watermark
	}
	if after < watermark {
		return plan, p, errors.New("renewal comment boundary below retained history")
	}
	p = old.Policy
	p.GrantID = ""
	p.Expires, p.MaxTasks, p.After = expires.UTC(), tasks, after
	var continued []continuedPR
	if len(selected) != 0 {
		var err error
		p, continued, err = continuedPolicy(p, *old, grants, selected)
		if err != nil {
			return plan, p, err
		}
	}
	if err := validatePolicy(p, filepath.Join(root, "grant-renewal-preview")); err != nil {
		return plan, p, err
	}
	candidate, err := json.Marshal(p)
	if err != nil {
		return plan, p, err
	}
	for _, g := range grants {
		prior := g.Policy
		prior.GrantID = ""
		data, err := json.Marshal(prior)
		if err != nil {
			return plan, p, err
		}
		if digest(data) == digest(candidate) {
			return plan, p, errors.New("identical authorization already retained; no duplicate enrollment")
		}
	}
	journalSHA, err := grantJournalDigest(*old)
	if err != nil {
		return plan, p, err
	}
	// Bind the complete candidate, including private scope, without printing it.
	binding, err := json.Marshal(struct {
		Identity string
		Source   string
		Policy   string
		Journal  string
		New      Policy
	}{i.Identity, source, old.Journal.PolicySHA, journalSHA, p})
	if err != nil {
		return plan, p, err
	}
	active := activeGrants(grants, time.Now())
	plan = grantRenewalPlan{
		SourceGrant: source, SourcePolicySHA: old.Journal.PolicySHA, SourceJournalSHA: journalSHA,
		Repo: p.Repo, Issue: p.Issue, ApprovedHeads: p.ApprovedHeads, ApprovedBranches: p.ApprovedBranches,
		ProfileNames: profileNames(p), Expires: p.Expires, MaxTasks: p.MaxTasks, After: p.After,
		SlotsRemaining: grantSlotsLeft(active), Enrollable: enrollableGrants(active, len(grants)),
		Retained: len(grants), ApprovalSHA: digest(binding),
		DynamicWorkItems: p.DynamicWorkItems, SourceNamespace: dynamicNamespace(old.Policy),
		ContinuedPRs: continued,
	}
	return plan, p, nil
}

func renewGrant(root, source string, expires time.Time, tasks int, after int64, approve string) (grantRenewalPlan, string, error) {
	var plan grantRenewalPlan
	lock, err := lockInventoryWait(root)
	if err != nil {
		return plan, "", err
	}
	defer lock.Close()
	i, grants, err := readInventory(root)
	if err != nil {
		return plan, "", err
	}
	plan, p, err := planGrantRenewal(root, i, grants, source, expires, tasks, after)
	if err != nil || approve == "" {
		return plan, "", err
	}
	if approve != plan.ApprovalSHA {
		return plan, "", errors.New("renewal approval digest mismatch; preview again")
	}
	id, err := enrollGrantLocked(root, i, grants, p)
	return plan, id, err
}

func grantRenewCLI(args []string) error {
	fs := flag.NewFlagSet("grant-renew", flag.ContinueOnError)
	root := fs.String("state", "", "absolute supervisor root")
	source := fs.String("grant", "", "retired, resolved source grant")
	expiry := fs.String("expires-at", "", "explicit new RFC3339 expiry")
	tasks := fs.Int("max-tasks", 0, "explicit new task cap (1–32)")
	after := fs.Int64("after-comment-id", 0, "optional boundary at or above retained local history")
	approve := fs.String("approve", "", "exact approval_sha256 from local preview; omit for read-only preview")
	var selected []int64
	fs.Func("continue-pr", "existing PR number to continue from the source grant (repeatable)", func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return errors.New("positive PR number required")
		}
		selected = append(selected, n)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	expires, err := time.Parse(time.RFC3339, *expiry)
	if err != nil || fs.NArg() != 0 || *root == "" {
		return errors.New("invalid renewal arguments; see grant-renew --help")
	}
	var plan grantRenewalPlan
	var id string
	if len(selected) == 0 {
		plan, id, err = renewGrant(*root, *source, expires, *tasks, *after, *approve)
	} else {
		if err := supervisorAppSession(*root, "grant-renew", args); err != nil {
			return err
		}
		plan, id, err = renewGrantContinuing(*root, *source, expires, *tasks, *after, *approve, selected, readContinuationHeads)
	}
	if err != nil {
		return err
	}
	if id != "" {
		fmt.Println("GRANT_ID=" + id)
		return nil
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(plan)
}
