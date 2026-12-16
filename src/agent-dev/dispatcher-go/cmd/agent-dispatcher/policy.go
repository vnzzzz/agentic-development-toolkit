package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Local policy is an explicit, expiring delegation, never inferred from a
// GitHub actor. Validation commands are locally authorized, not remote flags.
type Policy struct {
	GrantID               string                      `json:"grant_id,omitempty"`
	Version               int                         `json:"version"`
	Repo                  string                      `json:"repo"`
	Issue                 int64                       `json:"issue"`
	Author                int64                       `json:"author_id"`
	Publisher             int64                       `json:"publisher_id"`
	After                 int64                       `json:"after_comment_id"`
	Workspace             string                      `json:"workspace"`
	Claude                string                      `json:"claude,omitempty"`
	Expires               time.Time                   `json:"expires_at"`
	CollaborationLanguage string                      `json:"collaboration_language,omitempty"`
	Model                 string                      `json:"model,omitempty"`
	Effort                string                      `json:"effort,omitempty"`
	PublishText           bool                        `json:"publish_text"`
	Profile               string                      `json:"profile,omitempty"`
	ValidationCommands    []string                    `json:"validation_commands,omitempty"`
	MaxSeconds            int64                       `json:"max_seconds,omitempty"`
	MaxTasks              int                         `json:"max_tasks,omitempty"`
	ApprovedHeads         []string                    `json:"approved_heads,omitempty"`
	ApprovedBranches      []string                    `json:"approved_branches,omitempty"`
	Profiles              map[string]ExecutionProfile `json:"profiles,omitempty"`
	LiveStatus            bool                        `json:"live_status,omitempty"`
	PublishScope          bool                        `json:"publish_scope,omitempty"`
	PRPublication         *PRPublication              `json:"pr_publication,omitempty"`
	PRPublications        []PRPublication             `json:"pr_publications,omitempty"`
	DynamicWorkItems      *DynamicWorkItems           `json:"dynamic_work_items,omitempty"`
	PreparationSeconds    int64                       `json:"preparation_seconds,omitempty"`
	ExecutionBudget       string                      `json:"execution_budget,omitempty"`
	// Operator declaration, not proof of a persistent mount. Empty is legacy/unknown.
	StateStorage string `json:"state_storage,omitempty"`
	// Dedicated, operator-provisioned Claude configuration directory for the
	// Dispatcher worker. Never copied from the interactive home.
	ClaudeConfigDir string `json:"claude_config_dir,omitempty"`
	// Optional absolute path to a trusted fixed-version Gitleaks executable.
	// Empty selects the bundled scanner; no PATH lookup or fallback.
	SecretScanner string `json:"secret_scanner,omitempty"`
}

func validatePolicy(p Policy, dir string) error {
	if err := validatePolicyShape(p, dir); err != nil {
		return err
	}
	return validatePolicyEnvironment(p)
}

// Historical policy validation is not execution authority.
func validatePolicyShape(p Policy, dir string) error {
	if p.StateStorage != "" && p.StateStorage != "volatile" && p.StateStorage != "persistent" {
		return errors.New("invalid declared state storage")
	}
	if !validLanguage(p.CollaborationLanguage) {
		return errors.New("unsupported collaboration language")
	}
	if p.Version != 2 || p.MaxTasks < 0 || p.MaxTasks > 1000 || !repoRE.MatchString(p.Repo) || p.Issue < 1 ||
		p.Author < 1 || p.Publisher < 1 || p.Author == p.Publisher || p.After < 1 ||
		!filepath.IsAbs(p.Workspace) || p.Expires.IsZero() {
		return errors.New("invalid local policy")
	}
	if p.GrantID != "" && (!grantIDRE.MatchString(p.GrantID) || !sessionMode(p) || p.MaxTasks < 1 || p.StateStorage != "persistent") {
		return errors.New("managed grant requires bounded persistent session")
	}
	if err := validateSession(p); err != nil {
		return err
	}
	if p.PreparationSeconds < 0 || p.PreparationSeconds > 300 || (p.PreparationSeconds != 0 && !sessionMode(p)) {
		return errors.New("invalid preparation budget")
	}
	if p.ExecutionBudget != "" && (p.ExecutionBudget != "grant" || !sessionMode(p)) {
		return errors.New("grant lifetime budget requires bounded worktree session")
	}
	if p.LiveStatus && !sessionMode(p) {
		return errors.New("live status requires bounded worktree session")
	}
	if p.PublishScope && (!p.LiveStatus || !sessionMode(p) || p.StateStorage != "persistent") {
		return errors.New("scope disclosure requires explicit persistent bounded live status")
	}
	if err := validateCatalogShape(p); err != nil {
		return err
	}
	if err := validatePRPublication(p); err != nil {
		return err
	}
	if filepath.Clean(p.Workspace) != p.Workspace {
		return errors.New("canonical workspace required")
	}
	rel, err := filepath.Rel(p.Workspace, dir)
	if err != nil || (rel != ".." && !startsOutside(rel)) {
		return errors.New("state must be outside workspace")
	}
	if scanner := p.scannerPath(); !filepath.IsAbs(scanner) || filepath.Clean(scanner) != scanner {
		return errors.New("invalid trusted secret scanner executable")
	}
	// Only an already validated, nonempty command-only catalog can omit
	// both Claude fields. Mixed and legacy policies keep the existing gate.
	if !commandOnly(p) || p.Claude != "" || p.ClaudeConfigDir != "" {
		if !filepath.IsAbs(p.Claude) {
			return errors.New("invalid trusted Claude executable")
		}
		if !filepath.IsAbs(p.ClaudeConfigDir) || filepath.Clean(p.ClaudeConfigDir) != p.ClaudeConfigDir {
			return errors.New("canonical private Claude config directory required")
		}
		rel, err = filepath.Rel(p.Workspace, p.ClaudeConfigDir)
		if err != nil || (rel != ".." && !startsOutside(rel)) {
			return errors.New("Claude config directory must be outside workspace")
		}
	}
	return nil
}

// Call only after validating the immutable policy shape. Every execution
// entry retains the filesystem checks; historical inspection does not.
func validatePolicyEnvironment(p Policy) error {
	if err := validateCatalogEnvironment(p); err != nil {
		return err
	}
	if err := validateTransportWorkspace(p); err != nil {
		return err
	}
	if err := validateScanner(p.scannerPath()); err != nil {
		return err
	}
	if !commandOnly(p) || p.Claude != "" || p.ClaudeConfigDir != "" {
		info, err := os.Stat(p.Claude)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return errors.New("invalid trusted Claude executable")
		}
		if err := canonicalDir(p.ClaudeConfigDir); err != nil {
			return errors.New("canonical private Claude config directory required")
		}
	}
	return nil
}

func validateTransportWorkspace(p Policy) error {
	root, err := filepath.EvalSymlinks(p.Workspace)
	if err != nil || root != p.Workspace {
		return errors.New("canonical workspace required")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return errors.New("transport workspace unavailable")
	}
	return nil
}

func startsOutside(rel string) bool {
	return len(rel) >= 3 && rel[:3] == "../"
}

func checkPolicy(dir string, p Policy) error {
	parent := filepath.Dir(dir)
	real, err := filepath.EvalSymlinks(parent)
	if err != nil || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || real != parent {
		return errors.New("canonical state parent required")
	}
	if err := validatePolicy(p, dir); err != nil {
		return err
	}
	if !time.Now().Before(p.Expires) {
		return errStopped
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return errors.New("state path must not exist")
	}
	return nil
}
