package main

import (
	"errors"
	"maps"
)

// A read-only view is never persisted. Keep the one immutable policy and
// original journal; only the per-branch bound identity is added to it.
func bootstrapJournalView(j *Journal, branch string) *Journal {
	view := &Journal{BoundPR: j.BoundPRs[branch], Records: map[string]Record{}}
	for id, r := range j.Records {
		if r.Advance != nil && r.Advance.Branch == branch {
			view.Records[id] = r
		}
	}
	return view
}

func validateCatalogJournal(p Policy, j *Journal) error {
	if j.BoundPR != 0 || validatePRPublication(p) != nil || len(j.BoundPRs) > len(p.PRPublications) {
		return errors.New("invalid publication catalog journal")
	}
	numbers := map[int64]bool{}
	for _, q := range p.PRPublications {
		if q.PR > 0 {
			numbers[q.PR] = true
		}
	}
	for branch, number := range j.BoundPRs {
		q := publicationBinding(p, branch)
		if q == nil || q.PR != 0 || number <= 0 || numbers[number] {
			return errors.New("invalid or duplicate durable catalog PR")
		}
		numbers[number] = true
	}
	for _, q := range p.PRPublications {
		if q.PR != 0 {
			continue
		}
		if err := validateBootstrapJournal(selectPublication(p, q.Branch), bootstrapJournalView(j, q.Branch)); err != nil {
			return err
		}
	}
	for _, r := range j.Records {
		if r.Advance != nil && validateAdvanceRecord(publicationForRecord(p, j, r), r) != nil {
			return errors.New("catalog advance outside retained binding")
		}
	}
	return nil
}

func bindCatalogPR(dir string, p Policy, j *Journal, branch string, number int64) error {
	if j.BoundPRs[branch] != 0 || number <= 0 {
		return errors.New("catalog PR already bound or invalid")
	}
	before := j.BoundPRs
	j.BoundPRs = maps.Clone(before)
	if j.BoundPRs == nil {
		j.BoundPRs = map[string]int64{}
	}
	j.BoundPRs[branch] = number
	if err := validateCatalogJournal(p, j); err != nil {
		j.BoundPRs = before
		return err
	}
	if err := writeJournal(dir, j); err != nil {
		j.BoundPRs = before
		return err
	}
	return nil
}
