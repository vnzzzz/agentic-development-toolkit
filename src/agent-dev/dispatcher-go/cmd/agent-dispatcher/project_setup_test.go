package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The same-Issue refusal quotes the state root as one shell argument and
// omits a command it cannot show safely, keeping what the Owner needs.
func TestIssueGrantRefusalQuotesStateRoot(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	common := []string{"Issue #43 has " + id, "nothing was changed", "wait for its expiry or task cap",
		"run setup with that --issue", "if you choose to end this grant", "revoke it manually", "preview again"}
	for _, c := range []struct{ root, cmd string }{
		{"/state/supervisor", "agent-dispatcher grant-revoke --state /state/supervisor --grant " + id},
		{"/state/my supervisor", "agent-dispatcher grant-revoke --state '/state/my supervisor' --grant " + id},
		{`/state/it's "x"`, `agent-dispatcher grant-revoke --state '/state/it'"'"'s "x"' --grant ` + id},
		{"/state/a;rm -rf $HOME", "agent-dispatcher grant-revoke --state '/state/a;rm -rf $HOME' --grant " + id},
	} {
		msg := issueGrantRefusal(43, id, c.root).Error()
		if !strings.HasSuffix(msg, ": "+c.cmd) {
			t.Fatalf("root %q: command not quoted as one trailing argument:\n%s", c.root, msg)
		}
		for _, want := range common {
			if !strings.Contains(msg, want) {
				t.Fatalf("root %q: refusal lacks %q:\n%s", c.root, want, msg)
			}
		}
	}
	for _, root := range []string{"/state/a\nb", "/state/a\rb", "/state/a\x1b[2Jb", "/state/a\tb"} {
		msg := issueGrantRefusal(43, id, root).Error()
		if strings.ContainsFunc(msg, func(r rune) bool { return r < 0x20 || r == 0x7f }) ||
			strings.Contains(msg, "--state") || strings.Contains(msg, root) {
			t.Fatalf("root %q: control characters or unsafe command shown:\n%q", root, msg)
		}
		for _, want := range append(common, "grant-revoke --grant "+id, "command not shown") {
			if !strings.Contains(msg, want) {
				t.Fatalf("root %q: refusal lacks %q:\n%s", root, want, msg)
			}
		}
	}
}

func TestProjectSetupAndAuthorization(t *testing.T) {
	oldRoot, p, _, _ := grantFixture(t)
	root := oldRoot + "-new"
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	setup, err := projectSetup(root, p, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(projectConfigPath(root)); !os.IsNotExist(err) {
		t.Fatal("preview wrote project configuration")
	}
	if _, err := projectSetup(root, p, setup["approval_sha256"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("setup created execution authority")
	}
	c, _, err := readProject(root)
	if err != nil || c.Scope.GrantID != "" || c.Scope.After != 0 || c.Scope.MaxTasks != 0 || !c.Scope.Expires.IsZero() {
		t.Fatal("configuration retained authorization", err)
	}
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	preflight := func(Policy) (int64, error) { return 500, nil }
	plan, id, err := authorizeProject(root, expiry, 4, "", preflight)
	if err != nil || id != "" {
		t.Fatal("authorization preview", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("authorization preview enrolled grant")
	}
	approval := plan["approval_sha256"].(string)
	changedComment := func(Policy) (int64, error) { return 501, nil }
	if _, _, err := authorizeProject(root, expiry, 4, approval, changedComment); err == nil {
		t.Fatal("changed comment boundary accepted")
	}
	if _, _, err := authorizeProject(root, expiry, 5, approval, preflight); err == nil {
		t.Fatal("changed task budget accepted")
	}
	_, id, err = authorizeProject(root, expiry, 4, approval, preflight)
	if err != nil || id == "" {
		t.Fatal("first authorization", err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 || grants[0].Policy.After != 500 || grants[0].Policy.MaxTasks != 4 {
		t.Fatal("incorrect authorization", err)
	}
	if _, _, err := authorizeProject(root, expiry, 4, approval, preflight); err == nil {
		t.Fatal("active route authorized again")
	}
	if err := revokeGrant(root, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := authorizeProject(root, expiry, 4, approval, preflight); err == nil {
		t.Fatal("old approval replay accepted")
	}
	plan, _, err = authorizeProject(root, expiry, 4, "", preflight)
	if err != nil {
		t.Fatal(err)
	}
	_, next, err := authorizeProject(root, expiry, 4, plan["approval_sha256"].(string), preflight)
	if err != nil || next == "" || next == id {
		t.Fatal("repeated explicit authorization", err)
	}
	_, grants, err = snapshotInventory(root)
	if err != nil || len(grants) != 2 || grants[0].Policy.GrantID != id {
		t.Fatal("old history lost", err)
	}
}

func TestProjectImportAndPrivateState(t *testing.T) {
	dir, p, _, _ := dynamicFixture(t)
	root := filepath.Dir(dir)
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	plan, err := projectSetup(root, p, "")
	if err != nil {
		t.Fatal(err)
	}
	approval := plan["approval_sha256"].(string)
	if _, err := projectSetup(root, p, approval); err != nil {
		t.Fatal(err)
	}
	if _, err := projectSetup(root, p, approval); err == nil {
		t.Fatal("setup approval replay accepted")
	}
	p.Issue++
	change, err := projectSetup(root, p, "")
	if err != nil || change["previous"] == nil {
		t.Fatal("configuration change lacks preview", err)
	}
	if _, err := projectSetup(root, p, change["approval_sha256"].(string)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(projectConfigPath(root), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProject(root); err == nil {
		t.Fatal("non-private configuration accepted")
	}
	if err := os.Remove(projectConfigPath(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "policy.json"), projectConfigPath(root)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProject(root); err == nil {
		t.Fatal("symlink configuration accepted")
	}
}

func TestProjectAuthorizationPreflightDoesNotBlockInventory(t *testing.T) {
	root, p, _, _ := grantFixture(t)
	if err := os.Chmod(filepath.Dir(root), 0700); err != nil {
		t.Fatal(err)
	}
	// Keep the original grant eligible on another route.
	p.Issue++
	setup, err := projectSetup(root, p, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectSetup(root, p, setup["approval_sha256"].(string)); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	preflight := func(Policy) (int64, error) {
		// A Supervisor snapshot must succeed while the remote check runs.
		_, _, err := snapshotInventory(root)
		return 500, err
	}
	plan, _, err := authorizeProject(root, expiry, 4, "", preflight)
	if err != nil {
		t.Fatal("preflight blocked supervisor inventory", err)
	}
	approval := plan["approval_sha256"].(string)
	// Simulate a separate local enrollment during the remote call.
	other := p
	other.Issue++
	changed := func(Policy) (int64, error) {
		_, err := enrollGrant(root, other)
		return 500, err
	}
	if _, id, err := authorizeProject(root, expiry, 4, approval, changed); err == nil || id != "" {
		t.Fatal("stale inventory approval accepted")
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 2 || grants[1].Policy.Issue != other.Issue {
		t.Fatal("unexpected enrollment after stale approval", err)
	}
	plan, _, err = authorizeProject(root, expiry, 4, "", preflight)
	if err != nil {
		t.Fatal(err)
	}
	_, id, err := authorizeProject(root, expiry, 4, plan["approval_sha256"].(string), preflight)
	if err != nil || id == "" {
		t.Fatal("fresh approval failed", err)
	}
}
