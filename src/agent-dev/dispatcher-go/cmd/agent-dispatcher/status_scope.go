package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// This is an explicitly disclosed projection, never execution authority.
// No commands, executable paths, agent homes, model prompts or file paths.
type statusScope struct {
	ApprovedHeads    []string             `json:"approved_heads,omitempty"`
	ApprovedBranches []string             `json:"approved_branches,omitempty"`
	Profiles         []statusScopeProfile `json:"profiles"`
	GrantBudget      bool                 `json:"grant_budget"`
	Publication      *PRPublication       `json:"pr_publication,omitempty"`
	Publications     []PRPublication      `json:"pr_publications,omitempty"`
	DynamicWorkItems *DynamicWorkItems    `json:"dynamic_work_items,omitempty"`
	DynamicGrantID   string               `json:"dynamic_grant_id,omitempty"`
}

type statusScopeProfile struct {
	DiagnosticStdout       bool     `json:"diagnostic_stdout,omitempty"`
	FileArtifactMaxBytes   int64    `json:"file_artifact_max_bytes,omitempty"`
	FileFromProfiles       []string `json:"file_from_profiles,omitempty"`
	StdoutArtifactMaxBytes int64    `json:"stdout_artifact_max_bytes,omitempty"`
	StdinFromProfiles      []string `json:"stdin_from_profiles,omitempty"`
	Name                   string   `json:"name"`
	Mode                   string   `json:"mode"`
	MaxSeconds             int64    `json:"max_seconds"`
	CommandVariants        []string `json:"command_variants,omitempty"`
}

func disclosedScope(p Policy) *statusScope {
	if !p.PublishScope {
		return nil
	}
	s := &statusScope{
		ApprovedHeads:    append([]string(nil), p.ApprovedHeads...),
		ApprovedBranches: append([]string(nil), p.ApprovedBranches...),
		GrantBudget:      grantLifetimeBudget(p),
		Publication:      p.PRPublication,
		Publications:     p.PRPublications,
		DynamicWorkItems: p.DynamicWorkItems,
	}
	if p.DynamicWorkItems != nil {
		s.DynamicGrantID = p.GrantID
	}
	for _, name := range profileNames(p) {
		spec, _ := resolveProfile(p, name)
		s.Profiles = append(s.Profiles, statusScopeProfile{Name: name, Mode: spec.Mode, MaxSeconds: profileTimeoutLimit(p, spec), CommandVariants: commandVariantNames(spec), StdoutArtifactMaxBytes: spec.StdoutArtifactMaxBytes, StdinFromProfiles: append([]string(nil), spec.StdinFromProfiles...), FileArtifactMaxBytes: spec.FileArtifactMaxBytes, FileFromProfiles: append([]string(nil), spec.FileFromProfiles...), DiagnosticStdout: spec.DiagnosticStdout})
	}
	return s
}

func (s *statusScope) valid(maxTasks int) bool {
	p := Policy{ApprovedHeads: s.ApprovedHeads, ApprovedBranches: s.ApprovedBranches,
		MaxTasks: maxTasks, PRPublication: s.Publication, PRPublications: s.Publications, Profiles: map[string]ExecutionProfile{},
		DynamicWorkItems: s.DynamicWorkItems, GrantID: s.DynamicGrantID}
	if (s.DynamicWorkItems == nil && s.DynamicGrantID != "") || (s.DynamicWorkItems != nil && dynamicNamespace(p) == "") {
		return false
	}
	if !sessionMode(p) || validateSession(p) != nil || len(s.Profiles) < 1 || len(s.Profiles) > 32 {
		return false
	}
	last := ""
	variantCount := 0
	for _, v := range s.Profiles {
		if !profileNameRE.MatchString(v.Name) || v.Name <= last || v.MaxSeconds < 0 ||
			v.MaxSeconds > 14400 || (!s.GrantBudget && v.MaxSeconds == 0) {
			return false
		}
		switch v.Mode {
		case "command", "goal-readonly", "goal-validation", "goal-development":
		default:
			return false
		}
		if len(v.CommandVariants) > 32 || (len(v.CommandVariants) != 0 && v.Mode != "command") {
			return false
		}
		variantCount += len(v.CommandVariants)
		if variantCount > maxCatalogVariants {
			return false
		}
		prior := ""
		for _, name := range v.CommandVariants {
			if !profileNameRE.MatchString(name) || name <= prior {
				return false
			}
			prior = name
		}
		last = v.Name
		p.Profiles[v.Name] = ExecutionProfile{Mode: v.Mode, StdoutArtifactMaxBytes: v.StdoutArtifactMaxBytes, StdinFromProfiles: v.StdinFromProfiles, FileArtifactMaxBytes: v.FileArtifactMaxBytes, FileFromProfiles: v.FileFromProfiles, DiagnosticStdout: v.DiagnosticStdout}
	}
	p.StateStorage = "persistent"
	return validatePRPublication(p) == nil && validateArtifactCatalog(p) == nil && validateDiagnosticCatalog(p) == nil
}

func (s *statusScope) markdown(language string) string {
	var b strings.Builder
	if len(s.ApprovedBranches) != 0 {
		fmt.Fprintf(&b, tr(language, "| Authorized branches | `%s` |\n", "| 認可branch | `%s` |\n"), strings.Join(s.ApprovedBranches, "`, `"))
	} else {
		fmt.Fprintf(&b, tr(language, "| Authorized HEADs | `%s` |\n", "| 認可HEAD | `%s` |\n"), strings.Join(s.ApprovedHeads, "`, `"))
	}
	var names []string
	for _, p := range s.Profiles {
		names = append(names, p.Name)
	}
	fmt.Fprintf(&b, tr(language, "| Authorized profiles | `%s` |\n", "| 認可profile | `%s` |\n"), strings.Join(names, "`, `"))
	for _, p := range s.Profiles {
		if len(p.CommandVariants) != 0 {
			fmt.Fprintf(&b, tr(language, "| Choices for `%s` | `%s` |\n", "| `%s` の選択肢 | `%s` |\n"), p.Name, strings.Join(p.CommandVariants, "`, `"))
		}
	}
	for _, p := range s.Profiles {
		if p.DiagnosticStdout {
			fmt.Fprintf(&b, tr(language, "| Structured diagnostic for `%s` | stdout v1 |\n", "| `%s` の構造化診断 | stdout v1 |\n"), p.Name)
		}
		if p.StdoutArtifactMaxBytes > 0 {
			fmt.Fprintf(&b, tr(language, "| Artifact output for `%s` | stdout, max %d bytes |\n", "| `%s` の成果物出力 | stdout、最大 %d byte |\n"), p.Name, p.StdoutArtifactMaxBytes)
		}
		if p.FileArtifactMaxBytes > 0 {
			fmt.Fprintf(&b, tr(language, "| Artifact output for `%s` | file, max %d bytes |\n", "| `%s` の成果物出力 | file、最大 %d byte |\n"), p.Name, p.FileArtifactMaxBytes)
		}
		if len(p.FileFromProfiles) != 0 {
			fmt.Fprintf(&b, tr(language, "| File input for `%s` | `%s` |\n", "| `%s` のfile入力 | `%s` |\n"), p.Name, strings.Join(p.FileFromProfiles, "`, `"))
		}
		if len(p.StdinFromProfiles) != 0 {
			fmt.Fprintf(&b, tr(language, "| Artifact input for `%s` | `%s` |\n", "| `%s` の成果物入力 | `%s` |\n"), p.Name, strings.Join(p.StdinFromProfiles, "`, `"))
		}
	}
	budget := tr(language, "Per-task deadline required", "task別の期限指定が必要")
	if s.GrantBudget {
		budget = tr(language, "Grant lifetime (optional narrower task cap)", "grant期限（task別の上限指定は任意）")
	}
	fmt.Fprintf(&b, tr(language, "| Execution budget | %s |\n", "| 実行時間 | %s |\n"), budget)
	if s.Publication != nil {
		fmt.Fprintf(&b, tr(language, "| Publication branch | `%s` |\n", "| 公開branch | `%s` |\n"), s.Publication.Branch)
	}
	if q := s.DynamicWorkItems; q != nil {
		fmt.Fprintf(&b, tr(language, "| Delegated new branches | `agent/%s/<initial-task-uuid>` |\n| Delegated base | `%s` |\n| Delegated profiles | `%s` |\n| Work item cap | %d |\n", "| 委譲新規branch | `agent/%s/<initial-task-uuid>` |\n| 委譲base | `%s` |\n| 委譲profile | `%s` |\n| work item上限 | %d |\n"), s.DynamicGrantID, q.Base, strings.Join(q.Profiles, "`, `"), q.MaxItems)
	}
	for _, q := range s.Publications {
		if q.PR == 0 {
			fmt.Fprintf(&b, tr(language, "| Bootstrap branch | `%s` → `%s` at `%s` |\n", "| bootstrap branch | `%s` → `%s`、開始 `%s` |\n"), q.Branch, q.Base, q.BootstrapHead)
		} else {
			fmt.Fprintf(&b, tr(language, "| Publication PR #%d | `%s` → `%s` |\n", "| 公開PR #%d | `%s` → `%s` |\n"), q.PR, q.Branch, q.Base)
		}
	}
	return b.String()
}

func scanStatusScope(parent context.Context, p Policy, s statusSnapshot) error {
	if !s.Scope.valid(s.MaxTasks) {
		return scanUninspectable
	}
	data, err := json.Marshal(s.Scope)
	if err != nil {
		return scanUninspectable
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return scanInputs(ctx, p.scannerPath(), [][]byte{data, []byte(s.Scope.markdown(s.Language))})
}
