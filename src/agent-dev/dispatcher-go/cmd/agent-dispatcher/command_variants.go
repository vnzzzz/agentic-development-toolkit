package main

import (
	"errors"
	"sort"
	"strings"
)

const maxCatalogVariants = 128

func commandVariantNames(s ExecutionProfile) []string {
	if len(s.CommandVariants) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.CommandVariants))
	for name := range s.CommandVariants {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func catalogVariantNames(p Policy) map[string][]string {
	names := map[string][]string{}
	for name, spec := range p.Profiles {
		if variants := commandVariantNames(spec); len(variants) != 0 {
			names[name] = variants
		}
	}
	return names
}

// Named choices select an entire locally authored suffix, never substitute
// remote text into argv or construct a shell expression. Base argv and every
// suffix remain trusted local code/data, not an OS sandbox.
func validateCommandVariants(s ExecutionProfile) error {
	if s.CommandVariants == nil {
		return nil
	}
	if s.Mode != "command" || len(s.CommandVariants) < 1 || len(s.CommandVariants) > 32 {
		return errors.New("command variants require a bounded direct command catalog")
	}
	for name, suffix := range s.CommandVariants {
		if !profileNameRE.MatchString(name) || suffix == nil || len(s.Argv)+len(suffix) > 32 {
			return errors.New("invalid local command variant")
		}
		for _, arg := range suffix {
			if len(arg) > 1024 || strings.ContainsRune(arg, 0) {
				return errors.New("invalid local variant argument")
			}
		}
	}
	return nil
}

func validCommandSelection(s ExecutionProfile, name string) bool {
	if len(s.CommandVariants) == 0 {
		return name == ""
	}
	if s.Mode != "command" || !profileNameRE.MatchString(name) {
		return false
	}
	_, ok := s.CommandVariants[name]
	return ok
}

func selectedCommandArgv(s ExecutionProfile, name string) ([]string, error) {
	if s.Mode != "command" || len(s.Argv) == 0 || validateCommandVariants(s) != nil || !validCommandSelection(s, name) {
		return nil, errors.New("invalid direct command selection")
	}
	argv := append([]string(nil), s.Argv...)
	if name != "" {
		argv = append(argv, s.CommandVariants[name]...)
	}
	return argv, nil
}
