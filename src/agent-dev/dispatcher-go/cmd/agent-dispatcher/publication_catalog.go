package main

import (
	"errors"
	"reflect"
)

const maxPublicationBindings = 8

func hasPublication(p Policy) bool {
	return p.PRPublication != nil || p.PRPublications != nil || p.DynamicWorkItems != nil
}

// The catalog binds exact branches to existing PRs or approved bootstrap
// starting SHAs. It does not delegate ref/PR creation or namespace writes.
func validatePublicationCatalog(p Policy) error {
	if p.PRPublication != nil || p.StateStorage != "persistent" ||
		len(p.PRPublications) < 1 || len(p.PRPublications) > maxPublicationBindings {
		return errors.New("invalid persistent publication catalog")
	}
	branches := map[string]bool{}
	numbers := map[int64]bool{}
	profiles := 0
	for _, q := range p.PRPublications {
		profiles += len(q.Profiles)
		if q.PR < 0 || branches[q.Branch] || (q.PR > 0 && numbers[q.PR]) || profiles > 32 {
			return errors.New("publication catalog requires unique PRs and branches")
		}
		selected := selectPublication(p, q.Branch)
		if selected.PRPublication == nil || validatePRPublication(selected) != nil {
			return errors.New("invalid publication catalog binding")
		}
		branches[q.Branch], numbers[q.PR] = true, true
	}
	return nil
}

func publicationBinding(p Policy, branch string) *PRPublication {
	if p.PRPublications == nil {
		return p.PRPublication
	}
	var found *PRPublication
	for i := range p.PRPublications {
		if p.PRPublications[i].Branch == branch {
			if found != nil {
				return nil
			}
			found = &p.PRPublications[i]
		}
	}
	return found
}

// Derive a task-local policy value; never rewrite the retained policy,
// its digest, common queue or reservation budget.
func selectPublication(p Policy, branch string) Policy {
	if p.PRPublications == nil {
		return p
	}
	q := publicationBinding(p, branch)
	if q != nil {
		p.PRPublication = q
		p.PRPublications = nil
	}
	return p
}

// Recheck a selected binding against the original local catalog at the
// transport boundary. Legacy singular bootstrap binding is unchanged.
func publicationTransportBound(original, selected Policy) bool {
	if original.DynamicWorkItems != nil {
		return false // requires a verified durable journal, not only policy
	}
	if original.PRPublications == nil {
		return true
	}
	if selected.PRPublications != nil || selected.PRPublication == nil || validatePRPublication(original) != nil {
		return false
	}
	q := publicationBinding(original, selected.PRPublication.Branch)
	if q == nil {
		return false
	}
	if q.PR == 0 && selected.PRPublication.PR > 0 {
		// Read-only discovery verifies the prospective PR before it is
		// durably bound. Admission/recovery independently require that binding.
		bound := *q
		bound.PR, bound.BootstrapHead = selected.PRPublication.PR, ""
		return reflect.DeepEqual(&bound, selected.PRPublication)
	}
	return reflect.DeepEqual(q, selected.PRPublication)
}
