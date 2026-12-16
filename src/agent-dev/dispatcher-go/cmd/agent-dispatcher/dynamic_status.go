package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type statusWorkItem struct {
	Branch   string `json:"branch"`
	StartSHA string `json:"start_sha"`
	PR       int64  `json:"pr"`
}

type statusWorkItems struct {
	Remaining int              `json:"remaining"`
	Items     []statusWorkItem `json:"items,omitempty"`
}

func disclosedWorkItems(p Policy, j *Journal) *statusWorkItems {
	if !p.PublishScope || p.DynamicWorkItems == nil {
		return nil
	}
	s := &statusWorkItems{Remaining: remainingWorkItems(p, j)}
	for _, branch := range slices.Sorted(maps.Keys(j.DynamicItems)) {
		s.Items = append(s.Items, statusWorkItem{Branch: branch, StartSHA: j.DynamicItems[branch], PR: j.BoundPRs[branch]})
	}
	return s
}

func validWorkItemsProjection(s statusSnapshot) bool {
	if s.Scope != nil && s.Scope.DynamicWorkItems != nil && s.Scope.DynamicGrantID != s.GrantID {
		return false
	}
	if s.WorkItems == nil {
		return true
	}
	if s.Scope == nil || s.Scope.DynamicWorkItems == nil || s.Scope.DynamicGrantID != s.GrantID {
		return false
	}
	p := Policy{GrantID: s.GrantID, DynamicWorkItems: s.Scope.DynamicWorkItems}
	items := s.WorkItems
	if items.Remaining < 0 || len(items.Items)+items.Remaining != p.DynamicWorkItems.MaxItems ||
		len(items.Items) > maxPublicationBindings {
		return false
	}
	last := ""
	prs := map[int64]bool{}
	for _, q := range s.Scope.Publications {
		if q.PR > 0 {
			prs[q.PR] = true
		}
	}
	for _, q := range items.Items {
		if !dynamicBranch(p, q.Branch) || q.Branch <= last || !shaRE.MatchString(q.StartSHA) ||
			q.PR < 0 || (q.PR > 0 && prs[q.PR]) {
			return false
		}
		last = q.Branch
		prs[q.PR] = true
	}
	return true
}

func (s statusSnapshot) workItemsMarkdown() string {
	if s.WorkItems == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, tr(s.Language, "\n**Delegated work items:** %d remaining\n", "\n**委譲work item:** 残り%d件\n"), s.WorkItems.Remaining)
	for _, item := range s.WorkItems.Items {
		if item.PR > 0 {
			fmt.Fprintf(&b, "- `%s` — PR #%d\n", item.Branch, item.PR)
		} else {
			fmt.Fprintf(&b, tr(s.Language, "- `%s` — bootstrap at `%s`; PR not bound\n", "- `%s` — 開始 `%s`、PR未binding\n"), item.Branch, item.StartSHA)
		}
	}
	return b.String()
}

func scanWorkItemsProjection(parent context.Context, p Policy, s statusSnapshot) error {
	if !validWorkItemsProjection(s) {
		return scanUninspectable
	}
	data, err := json.Marshal(s.WorkItems)
	if err != nil {
		return scanUninspectable
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return scanInputs(ctx, p.scannerPath(), [][]byte{data, []byte(s.workItemsMarkdown())})
}
