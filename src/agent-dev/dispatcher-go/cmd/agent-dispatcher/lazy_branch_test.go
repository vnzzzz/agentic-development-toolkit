package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExactBranchHead(t *testing.T) {
	sha := "1111111111111111111111111111111111111111"
	ref := func(name, kind string) branchReference {
		var r branchReference
		r.Ref, r.Object.Type, r.Object.SHA = "refs/heads/"+name, kind, sha
		return r
	}
	for _, c := range []struct {
		refs []branchReference
		want string
		ok   bool
	}{
		{[]branchReference{}, "", true},
		{[]branchReference{ref("main-old", "commit")}, "", true},
		{[]branchReference{ref("main", "commit"), ref("main-old", "commit")}, sha, true},
		{[]branchReference{ref("main", "tag")}, "", false},
		{nil, "", false},
	} {
		got, err := exactBranchHead(c.refs, "main")
		if got != c.want || (err == nil) != c.ok {
			t.Fatal(c.refs, got, err)
		}
	}
}

// Serve fixed API answers to the real transport: the queried endpoint selects a
// local file, and a missing file is a nonzero CLI exit.
func fakeGitHubReads(t *testing.T) func(endpoint, body string) {
	t.Helper()
	root := t.TempDir()
	script := filepath.Join(root, "gh")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
file="`+root+`/$(printf %s "$6" | tr '/?&=:%' '______')"
[ -f "$file" ] || exit 1
cat "$file"
`), 0700); err != nil {
		t.Fatal(err)
	}
	old := ghPath
	ghPath = script
	t.Cleanup(func() { ghPath = old })
	return func(endpoint, body string) {
		name := strings.NewReplacer("/", "_", "?", "_", "&", "_", "=", "_", ":", "_", "%", "_").Replace(endpoint)
		if body == "" {
			_ = os.Remove(filepath.Join(root, name))
		} else if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func refList(name, sha string) string {
	if sha == "" {
		return "[]"
	}
	return `[{"ref":"refs/heads/` + name + `","object":{"type":"commit","sha":"` + sha + `"}}]`
}

func TestDynamicStartReadsTreatAbsentBranchAsNotYetCreated(t *testing.T) {
	dir, p, j, head := dynamicFixture(t)
	branch := dynamicNamespace(p) + taskID
	other := "1111111111111111111111111111111111111111"
	answer := fakeGitHubReads(t)
	repo := "repos/" + p.Repo
	refs := repo + "/git/matching-refs/heads/"
	pulls := repo + "/pulls?head=" + strings.Split(p.Repo, "/")[0] + "%3A" + strings.ReplaceAll(branch, "/", "%2F") + "&per_page=2&state=all"
	answer(repo, `{"default_branch":"main"}`)
	answer(pulls, `[]`)
	g := github{p: p, dir: dir}
	ctx := context.Background()
	for _, c := range []struct {
		name, base, branch string
		ok, stale          bool
	}{
		{"absent", head, "", true, false},
		{"precreated", head, head, true, false},
		{"branch moved", head, other, false, true},
		{"base moved", other, "", false, true},
		{"base missing", "", "", false, false},
	} {
		answer(refs+"main", refList("main", c.base))
		answer(refs+branch, refList(branch, c.branch))
		err := g.proveDynamicStart(ctx, p, branch, head)
		if (err == nil) != c.ok || errors.Is(err, errDynamicStartStale) != c.stale {
			t.Fatal(c.name, err)
		}
	}
	answer(refs+"main", refList("main", head))
	answer(pulls, `[{"number":7}]`)
	if err := g.proveDynamicStart(ctx, p, branch, head); err == nil {
		t.Fatal("PR history accepted")
	}
	answer(refs+branch, "") // a failed read is never absence
	var failure *transportFailure
	if err := g.proveDynamicStart(ctx, p, branch, head); !errors.As(err, &failure) || failure.Reason != "CLI_EXIT" {
		t.Fatal("failed read not preserved", err)
	}

	answer(refs+branch, "[]")
	answer(repo+"/git/ref/heads/main", `{"ref":"refs/heads/main","object":{"type":"commit","sha":"`+head+`"}}`)
	if _, _, err := g.sourceBranch(ctx, branch, head); err == nil {
		t.Fatal("unregistered absent branch acquired")
	}
	j.DynamicItems = map[string]string{branch: head}
	if err := writeJournal(dir, j); err != nil {
		t.Fatal(err)
	}
	source, ref, err := g.sourceBranch(ctx, branch, head)
	if err != nil || source != "main" || ref.Object.SHA != head {
		t.Fatal("delegated base not used for absent branch", source, err)
	}
	selected := selectPublication(dynamicCatalog(p, j), branch)
	if got, err := g.prHead(ctx, selected); err != nil || got != head {
		t.Fatal("absent branch not at registered start", got, err)
	}
}

func TestCreateOnlyLeaseNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	work, bare := filepath.Join(root, "work"), filepath.Join(root, "bare.git")
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	must := func(args ...string) string {
		out, err := git(args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return out
	}
	must("init", "-q", "--bare", bare)
	must("init", "-q", work)
	must("-C", work, "commit", "-q", "--allow-empty", "-m", "base")
	old := must("-C", work, "rev-parse", "HEAD")
	must("-C", work, "commit", "-q", "--allow-empty", "-m", "next")
	a := PRAdvance{Branch: "agent/x/y", OldSHA: old, NewSHA: must("-C", work, "rev-parse", "HEAD")}
	must(append([]string{"-C", work}, advancePushArgs(bare, a, "")...)...)
	if must("--git-dir="+bare, "rev-parse", "refs/heads/"+a.Branch) != a.NewSHA {
		t.Fatal("branch not created")
	}
	must("--git-dir="+bare, "update-ref", "refs/heads/"+a.Branch, old)
	if _, err := git(append([]string{"-C", work}, advancePushArgs(bare, a, "")...)...); err == nil {
		t.Fatal("create-only push replaced an existing branch")
	}
}

func lazyRemote(t *testing.T) (string, Policy, *Journal, string, *dynamicTestRemote) {
	t.Helper()
	dir, p, j, head := dynamicFixture(t)
	return dir, p, j, head, &dynamicTestRemote{
		bootstrapCatalogRemote: bootstrapCatalogRemote{
			catalogPRRemote: catalogPRRemote{fakeRemote: fakeRemote{p: p}, heads: map[string]string{}},
			prs:             map[string]int64{},
		},
		dir: dir, base: head,
	}
}

func TestDynamicWorkItemPublishesWithoutPrecreatedBranch(t *testing.T) {
	dir, p, j, head, api := lazyRemote(t)
	branch := dynamicNamespace(p) + taskID
	api.list = append(api.list, catalogPRComment(t, p, branch, head, taskID, "develop", 101))
	api.postBase = 199
	if worked, err := runCycle(context.Background(), dir, p, j, api, execute); err != nil || !worked {
		t.Fatal("absent branch blocked the work item", err, j.Records[taskID].State, j.Records[taskID].Failure)
	}
	if j.Records[taskID].State != "PUBLISHED" || len(api.pushes) != 1 || api.heads[branch] == "" ||
		api.heads[branch] != api.pushes[0].NewSHA || api.pushes[0].OldSHA != head {
		t.Fatal("first publication did not create the branch")
	}
}

type failingProofRemote struct {
	*dynamicTestRemote
	err error
}

func (f failingProofRemote) proveDynamicStart(context.Context, Policy, string, string) error {
	return f.err
}

func TestAdmissionReadFailureClassification(t *testing.T) {
	for _, c := range []struct {
		reason   string
		sentinel error
	}{
		{"CLI_EXIT", errPollUnavailable},
		{"DEADLINE", errSupervisorReadUnavailable},
		{"INVALID_RESPONSE", nil},
	} {
		t.Run(c.reason, func(t *testing.T) {
			dir, p, j, head, api := lazyRemote(t)
			f := &transportFailure{Method: "GET", Reason: c.reason}
			if c.reason == "CLI_EXIT" {
				f.ExitCode = 1
			}
			branch := dynamicNamespace(p) + taskID
			api.list = append(api.list, catalogPRComment(t, p, branch, head, taskID, "develop", 101))
			worked, err := runCycle(context.Background(), dir, p, j, failingProofRemote{api, f}, execute)
			if worked || err == nil || len(j.Records) != 0 || len(j.Rejections) != 0 || len(j.DynamicItems) != 0 {
				t.Fatal("failed read changed durable state", err)
			}
			if c.sentinel != nil && !errors.Is(err, c.sentinel) {
				t.Fatal("retryable read halted", err)
			}
			if c.reason == "DEADLINE" {
				return // pauses admission; no halt cause is recorded
			}
			if c.sentinel == nil && errors.Is(err, errPollUnavailable) {
				t.Fatal("invalid response retried", err)
			}
			if got := classifyHalt(err); got.Stage != "ADMISSION" || got.Reason != c.reason || got.Method != "GET" {
				t.Fatal("unclassified admission halt", got)
			}
		})
	}
}
