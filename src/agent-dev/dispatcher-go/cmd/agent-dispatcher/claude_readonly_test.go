package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClaudeReadonlyArgs(t *testing.T) {
	for _, profile := range []string{"", "goal-readonly"} {
		p := Policy{Profile: profile}
		task := Task{Profile: "goal-readonly", Timeout: 10, Prompt: "/goal Read README"}
		args, err := claudeArgs(p, task)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"--print", "--permission-mode", "dontAsk", "--tools", "Read",
			"--setting-sources", "user,project", "--settings",
			`{"disableAllHooks":true,"enableAllProjectMcpServers":false,"disableClaudeAiConnectors":true}`,
			"--allowedTools", "Read", "--mcp-config", `{"mcpServers":{}}`, "--strict-mcp-config",
			"--output-format", "stream-json", "--verbose"}
		if len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
			t.Fatal("unexpected read-only worker arguments", args)
		}
		prompt := args[len(want)]
		if !strings.HasPrefix(prompt, "Use only Read") || !strings.HasSuffix(prompt, "\n\nTask:\n"+task.Prompt) {
			t.Fatal("task must remain inside a bounded print request")
		}
	}
}

// Exercise the installed CLI with the production worker and publication path.
// Use the fixture scanner, a loopback Messages endpoint and a fake GitHub remote.
func TestInstalledClaudeReadonly(t *testing.T) {
	if os.Getenv("AGENT_DEV_TEST_CLAUDE") != "1" {
		t.Skip("requires the Feature test container")
	}
	var received atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err == nil && strings.Contains(string(body), "Use only Read") && strings.Contains(string(body), "Read README") {
			received.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"message_start","message":{"id":"msg_fixture","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"README unavailable in fixture."}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":7}}`,
			`{"type":"message_stop"}`,
		} {
			var header struct{ Type string }
			if err := json.Unmarshal([]byte(event), &header); err != nil {
				t.Error(err)
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", header.Type, event)
		}
	}))
	defer server.Close()

	_, p, _, head := fixture(t)
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	p.Claude = filepath.Join(base, "worker")
	// Keep test routing out of the Dispatcher's production environment allowlist.
	script := "#!/bin/sh\nexport ANTHROPIC_BASE_URL=" + server.URL + "\n" +
		"export ANTHROPIC_AUTH_TOKEN=fixture CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_AUTOUPDATER=1\n" +
		"exec claude \"$@\"\n"
	if err := os.WriteFile(p.Claude, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p.StateStorage, p.ApprovedHeads, p.MaxTasks = "persistent", []string{head}, 1
	root := filepath.Join(base, "supervisor")
	if _, err := initSupervisor(root, p); err != nil {
		t.Fatal(err)
	}
	_, grants, err := snapshotInventory(root)
	if err != nil || len(grants) != 1 {
		t.Fatal("invalid fixture", err)
	}
	g := grants[0]
	api := &fakeRemote{p: g.Policy, list: []Comment{grantComment(g.Policy, head, taskID, 101)}}
	worked, err := runCycle(context.Background(), g.Dir, g.Policy, g.Journal, api, execute)
	record := g.Journal.Records[taskID]
	if err != nil || !worked || !received.Load() || api.posts != 1 || record.State != "PUBLISHED" ||
		!strings.Contains(record.Body, "README unavailable in fixture.") {
		t.Fatalf("read-only task: worked=%v received=%v posts=%d state=%s error=%v", worked, received.Load(), api.posts, record.State, err)
	}
}
