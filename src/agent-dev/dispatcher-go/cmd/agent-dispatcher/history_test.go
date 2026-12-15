package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryRetainsEvidenceWithoutRuntime(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	if worked, err := runCycle(context.Background(), dir, p, j, api, success); err != nil || !worked {
		t.Fatalf("fixture execution: %v %v", worked, err)
	}
	for _, path := range []string{p.Workspace, p.ClaudeConfigDir, p.SecretScanner} {
		if err := os.Rename(path, path+"-unavailable"); err != nil {
			t.Fatal(err)
		}
	}
	_, history, err := loadHistory(dir)
	if err != nil || history.Records[taskID].State != "PUBLISHED" {
		t.Fatalf("history unavailable: %v", err)
	}
	if _, _, err := loadState(dir); err == nil {
		t.Fatal("missing runtime must not authorize execution")
	}
	if err := cli([]string{"status", "--state", dir}); err != nil {
		t.Fatal(err)
	}
	// Offline inspection still rejects a modified immutable policy.
	data, err := os.ReadFile(filepath.Join(dir, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "policy.json"), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadHistory(dir); err == nil {
		t.Fatal("history accepted modified policy")
	}
}
