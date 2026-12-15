package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestFileArtifactHandoff(t *testing.T) {
	root, p, _, head := grantFixture(t)
	p.Issue++
	p.PublishText, p.LiveStatus, p.PublishScope = false, true, true
	p.ExecutionBudget = "grant"
	p.MaxTasks = 4
	seed := filepath.Join(t.TempDir(), "seed")
	payload := []byte("nonempty-private-file-fixture\x00\xff")
	if err := os.WriteFile(seed, payload, 0600); err != nil {
		t.Fatal(err)
	}
	p.Profiles = map[string]ExecutionProfile{
		"produce":   {Mode: "command", Argv: []string{"/bin/cp", seed, artifactOutputArg}, FileArtifactMaxBytes: 128},
		"transform": {Mode: "command", Argv: []string{"/bin/cp", artifactInputArg, artifactOutputArg}, FileFromProfiles: []string{"produce"}, FileArtifactMaxBytes: 128},
		"consume":   {Mode: "command", Argv: []string{"/usr/bin/sha256sum", artifactInputArg}, FileFromProfiles: []string{"transform"}},
	}
	if _, err := enrollGrant(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil {
		t.Fatal(err)
	}
	g := grants[1]
	p, j := g.Policy, g.Journal
	status, err := initialStatusSnapshot(p, j).body()
	if err != nil || !strings.Contains(status, "file_from_profiles") || strings.Contains(status, artifactInputArg) || strings.Contains(status, "/bin/cp") {
		t.Fatal("file scope disclosure", err)
	}
	if _, err := parseStatus(status); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sha := digest(payload)
	ids := []string{taskID, "6b90c027-ea3c-4b82-96d7-121220260081", "6b90c027-ea3c-4b82-96d7-121220260082"}
	api := &fakeRemote{p: p}
	for n, profile := range []string{"produce", "transform", "consume"} {
		producer, ref := "", ""
		if n != 0 {
			producer, ref = ids[n-1], sha
		}
		api.postBase = int64(200 + n*200)
		api.list = append(api.list, artifactComment(t, p, head, profile, ids[n], int64(101+n*200), producer, ref))
		worked, err := runCycle(ctx, g.Dir, p, j, api, execute)
		if err != nil || !worked || api.posts != n+1 {
			t.Fatal("file handoff failed", n, err)
		}
		m, err := parseResultMetadata(j.Records[ids[n]].Body)
		if err != nil || strings.Contains(j.Records[ids[n]].Body, g.Dir) || strings.Contains(j.Records[ids[n]].Body, "artifact-io-") {
			t.Fatal("file path leaked or malformed result", err)
		}
		if n < 2 {
			if m.FileArtifact == nil || m.FileArtifact.SHA256 != sha || m.FileArtifact.Bytes != int64(len(payload)) || m.StdoutArtifact != nil {
				t.Fatal("missing file descriptor")
			}
			data, err := readRetainedFileArtifact(g.Dir, ids[n], *m.FileArtifact)
			if err != nil || string(data) != string(payload) {
				t.Fatal("retained file differs from source", err)
			}
		} else if m.FileArtifact != nil || !strings.Contains(j.Records[ids[n]].Result, sha) {
			t.Fatal("consumer did not hash file")
		}
		if n > 0 && (m.ArtifactInput == nil || m.ArtifactInput.TaskID != producer || m.ArtifactInput.SHA256 != sha) {
			t.Fatal("input reference lost")
		}
	}
	if len(j.Records) != 3 {
		t.Fatal("expected three retained tasks")
	}
	// The consumer must never launch on a changed retained file, even
	// after its valid producer result was already published.
	if err := os.WriteFile(filepath.Join(fileArtifactDir(g.Dir, ids[1]), "output"), []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	api.list = append(api.list, artifactComment(t, p, head, "consume", "6b90c027-ea3c-4b82-96d7-121220260083", 701, ids[1], sha))
	if worked, err := runCycle(ctx, g.Dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		t.Fatal("modified retained file launched consumer")
		return Terminal{}, nil
	}); err == nil || worked || len(j.Records) != 3 || api.posts != 3 {
		t.Fatal("modified retained file did not block before reservation", err)
	}
}

func TestFileArtifactOutputSafety(t *testing.T) {
	for _, mode := range []string{"missing", "symlink", "hardlink", "fifo", "oversize", "regular"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "output")
			source := filepath.Join(dir, "source")
			if err := os.WriteFile(source, []byte("secret-fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch mode {
			case "symlink":
				err = os.Symlink(source, path)
			case "hardlink":
				err = os.Link(source, path)
			case "fifo":
				err = syscall.Mkfifo(path, 0600)
			case "oversize":
				err = os.WriteFile(path, []byte("123456789"), 0600)
			case "regular":
				err = os.WriteFile(path, []byte("ok"), 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			a, err := captureFileArtifact(dir, 8)
			if mode != "regular" {
				if err == nil {
					t.Fatal("invalid output accepted")
				}
				return
			}
			if err != nil || a.SHA256 != digest([]byte("ok")) || privateInfo(path, 0600, false) != nil {
				t.Fatal("regular output not retained privately", err)
			}
		})
	}
}

func TestFileArtifactArgvPolicy(t *testing.T) {
	s := ExecutionProfile{Mode: "command", Argv: []string{"/bin/cp", artifactInputArg}, FileFromProfiles: []string{"p"}, FileArtifactMaxBytes: 8,
		CommandVariants: map[string][]string{"good": {artifactOutputArg}, "bad": {"literal"}}}
	if validateFileArtifactArgv(s) == nil {
		t.Fatal("variant missing output slot accepted")
	}
	delete(s.CommandVariants, "bad")
	if err := validateFileArtifactArgv(s); err != nil {
		t.Fatal(err)
	}
	s.CommandVariants["duplicate"] = []string{artifactOutputArg, artifactOutputArg}
	if validateFileArtifactArgv(s) == nil {
		t.Fatal("duplicate output slot accepted")
	}
}
