package main

import (
	"errors"
	"reflect"
)

const maxPublicationBindings = 8

func hasPublication(p Policy) bool {
	return p.PRPublication != nil || p.PRPublications != nil
}

// The catalog only binds existing PRs. It does not delegate branch creation,
// PR creation, bootstrap discovery or a namespace-wide mutation authority.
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
		if q.PR <= 0 || q.BootstrapHead != "" || branches[q.Branch] || numbers[q.PR] || profiles > 32 {
			return errors.New("publication catalog requires unique existing PRs and branches")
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
	if original.PRPublications == nil {
		return true
	}
	if selected.PRPublications != nil || selected.PRPublication == nil || validatePRPublication(original) != nil {
		return false
	}
	return reflect.DeepEqual(publicationBinding(original, selected.PRPublication.Branch), selected.PRPublication)
}
