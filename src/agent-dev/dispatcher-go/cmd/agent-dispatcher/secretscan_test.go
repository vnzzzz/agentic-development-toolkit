package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Inert synthetic positive. It resembles no real credential; the fake scanner
// below flags it. Real-rule behavior is covered only by the optional live test.
const scanMarker = "SYNTHETIC_SCAN_MARKER"

// A deterministic stand-in that mimics only the Gitleaks CLI contract used by
// the Dispatcher (version, "dir", exit 0/2, error 1). It also asserts the
// hardened invocation: fixed flags, no config flag, no ambient GITLEAKS_*
// environment and an empty private working directory. Control files next to
// the script switch error modes; every scanned target is appended to a log.
func fakeScanner(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "fake-gitleaks")
	script := `#!/bin/sh
if [ "$1" = version ]; then
  if [ -f "$0.version" ]; then cat "$0.version"; else echo v8.30.0; fi
  [ ! -f "$0.versionfail" ] || exit 1
  exit 0
fi
[ "$1" = dir ] || exit 1
for a; do target=$a; done
case " $* " in *" --exit-code 2 "*) ;; *) exit 1;; esac
case " $* " in *" --ignore-gitleaks-allow "*) ;; *) exit 1;; esac
case " $* " in *" --config "*|*" --baseline-path "*|*" --gitleaks-ignore-path "*) exit 1;; esac
[ -z "$(env | grep '^GITLEAKS_' || true)" ] || exit 1
[ -z "$(ls -A .)" ] || exit 1
{ cat "$target"/*; echo; echo ---END---; } >> "$0.log"
[ ! -f "$0.fail" ] || exit 1
[ ! -f "$0.flood" ] || { head -c 2000000 /dev/zero | tr '\0' x; exit 0; }
if grep -rqE '` + scanMarker + `|AKIA' "$target"; then exit 2; fi
exit 0
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func scanLog(t *testing.T, scanner string) string {
	t.Helper()
	data, err := os.ReadFile(scanner + ".log")
	if err != nil {
		return ""
	}
	return string(data)
}

func scanReason(err error) string {
	var f scanFailure
	if errors.As(err, &f) {
		return string(f)
	}
	return ""
}

func claudeInit(tools ...string) string {
	b, _ := json.Marshal(map[string]any{"type": "system", "subtype": "init", "tools": tools,
		"mcp_servers": []string{}, "plugins": []string{}})
	return string(b)
}

func TestScanInputsAllowedAndDisallowed(t *testing.T) {
	scanner := fakeScanner(t, t.TempDir())
	ctx := context.Background()
	if err := scanInputs(ctx, scanner, [][]byte{[]byte("ordinary report\n")}); err != nil {
		t.Fatal(err)
	}
	if err := scanInputs(ctx, scanner, [][]byte{[]byte("ok"), []byte("x " + scanMarker)}); scanReason(err) != "SECRET_SCAN_FINDING" {
		t.Fatal("finding passed or misclassified", err)
	}
	// Exact input binding: the scanner saw both inputs, byte for byte.
	if log := scanLog(t, scanner); !strings.Contains(log, "ordinary report\n") || !strings.Contains(log, "x "+scanMarker) {
		t.Fatal("scanner did not receive the exact inputs")
	}
	// Ambient configuration cannot reach the scanner.
	t.Setenv("GITLEAKS_CONFIG", "/nonexistent")
	t.Setenv("GITLEAKS_CONFIG_TOML", "[allowlist]")
	if err := scanInputs(ctx, scanner, [][]byte{[]byte("ordinary")}); err != nil {
		t.Fatal("ambient configuration reached scanner", err)
	}
}

func TestScanFailsClosed(t *testing.T) {
	ctx := context.Background()
	huge := make([]byte, scanInputLimit+1)
	for i := range huge {
		huge[i] = 'a'
	}
	many := make([][]byte, scanInputCount+1)
	for i := range many {
		many[i] = []byte("a")
	}
	for name, tc := range map[string]struct {
		inputs [][]byte
		want   string
	}{
		"nul byte":     {[][]byte{[]byte("a\x00b")}, "SECRET_SCAN_UNINSPECTABLE"},
		"invalid utf8": {[][]byte{{0xff, 0xfe, 'a'}}, "SECRET_SCAN_UNINSPECTABLE"},
		"oversize":     {[][]byte{huge}, "SECRET_SCAN_UNINSPECTABLE"},
		"too many":     {many, "SECRET_SCAN_UNINSPECTABLE"},
		"no input":     {nil, "SECRET_SCAN_UNINSPECTABLE"},
	} {
		t.Run(name, func(t *testing.T) {
			scanner := fakeScanner(t, t.TempDir())
			if err := scanInputs(ctx, scanner, tc.inputs); scanReason(err) != tc.want {
				t.Fatal(err)
			}
			if scanLog(t, scanner) != "" {
				t.Fatal("uninspectable content reached the scanner")
			}
		})
	}
	for name, setup := range map[string]func(string){
		"scanner error":       func(s string) { _ = os.WriteFile(s+".fail", nil, 0600) },
		"output flood":        func(s string) { _ = os.WriteFile(s+".flood", nil, 0600) },
		"unexpected version":  func(s string) { _ = os.WriteFile(s+".version", []byte("v0.0.1\n"), 0600) },
		"version exit error":  func(s string) { _ = os.WriteFile(s+".versionfail", nil, 0600) },
		"missing executable":  func(s string) { _ = os.Remove(s) },
		"not executable file": func(s string) { _ = os.Chmod(s, 0600) },
	} {
		t.Run(name, func(t *testing.T) {
			scanner := fakeScanner(t, t.TempDir())
			setup(scanner)
			if err := scanInputs(ctx, scanner, [][]byte{[]byte("ordinary")}); scanReason(err) != "SECRET_SCAN_UNAVAILABLE" {
				t.Fatal("scanner failure passed or misclassified", err)
			}
		})
	}
	// A scanner that never reports findings (disabled rules, exclusions,
	// hidden config) fails its own generated canary rather than passing.
	blind := filepath.Join(t.TempDir(), "blind-gitleaks")
	if err := os.WriteFile(blind, []byte("#!/bin/sh\n[ \"$1\" != version ] || { echo 8.30.0; exit 0; }\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := scanInputs(ctx, blind, [][]byte{[]byte("ordinary")}); scanReason(err) != "SECRET_SCAN_UNAVAILABLE" {
		t.Fatal("blind scanner accepted", err)
	}
	if err := scanInputs(ctx, "relative-gitleaks", [][]byte{[]byte("ordinary")}); scanReason(err) != "SECRET_SCAN_UNAVAILABLE" {
		t.Fatal("relative scanner accepted", err)
	}
}

// Deterministic entropy extremes, including input that made the old sampler
// produce a low-entropy canary. Never print credential-shaped test values.
func TestCanaryDistinctCharacters(t *testing.T) {
	for _, raw := range canaryEdgeInputs() {
		value := string(canaryFromRandom(raw))
		prefix := "canary = " + "AKIA"
		suffix := strings.TrimSuffix(strings.TrimPrefix(value, prefix), "\n")
		if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, "\n") || len(suffix) != 16 {
			t.Fatal("invalid canary shape")
		}
		seen := map[byte]bool{}
		for i := 0; i < len(suffix); i++ {
			b := suffix[i]
			if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", rune(b)) || strings.ContainsRune("AKI", rune(b)) || seen[b] {
				t.Fatal("canary did not meet pinned rule constraints")
			}
			seen[b] = true
		}
	}
}

func canaryEdgeInputs() [][16]byte {
	inputs := make([][16]byte, 256)
	for i := range inputs {
		for j := range inputs[i] {
			inputs[i][j] = byte(i)
		}
	}
	return inputs
}

// Demonstrate the old generator's possible miss and validate deterministic
// edge cases against the actual pinned rules, without using real credentials.
func TestRealGitleaksCanaryGenerator(t *testing.T) {
	scanner := os.Getenv("AGENT_DISPATCHER_GITLEAKS")
	if scanner == "" {
		t.Skip("residual gap: real Gitleaks " + gitleaksVersion + " not provided")
	}
	ctx := context.Background()
	oldLowEntropy := []byte("canary = " + "AKIA" + strings.Repeat("A", 16) + "\n")
	if err := scanInputs(ctx, scanner, [][]byte{oldLowEntropy}); err != nil {
		t.Fatal("old generator's low-entropy example did not demonstrate the expected miss", err)
	}
	inputs := canaryEdgeInputs()
	for _, i := range []int{0, 1, 31, 127, 255} {
		if err := scanInputs(ctx, scanner, [][]byte{canaryFromRandom(inputs[i])}); scanReason(err) != "SECRET_SCAN_FINDING" {
			t.Fatalf("pinned scanner missed deterministic positive control %d: %v", i, err)
		}
	}
}

// Optional live check against the real pinned scanner. Skipped (and reported
// as a residual gap) unless AGENT_DISPATCHER_GITLEAKS names the executable.
func TestRealGitleaksCanary(t *testing.T) {
	scanner := os.Getenv("AGENT_DISPATCHER_GITLEAKS")
	if scanner == "" {
		t.Skip("residual gap: real Gitleaks " + gitleaksVersion + " not provided")
	}
	canary, err := scanCanary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := scanInputs(ctx, scanner, [][]byte{[]byte("plain text\n")}); err != nil {
		t.Fatal(err)
	}
	if err := scanInputs(ctx, scanner, [][]byte{canary}); scanReason(err) != "SECRET_SCAN_FINDING" {
		t.Fatal("real scanner did not flag generated canary", err)
	}
	if err := scanInputs(ctx, scanner, [][]byte{[]byte(strings.TrimSpace(string(canary)) + " gitleaks:allow\n")}); scanReason(err) != "SECRET_SCAN_FINDING" {
		t.Fatal("inline allow comment suppressed a finding", err)
	}
}

func TestScannerPathAndPreflight(t *testing.T) {
	if got := (Policy{}).scannerPath(); got != "/usr/local/lib/agent-dev/gitleaks" {
		t.Fatal("unexpected bundled scanner path", got)
	}
	scanner := fakeScanner(t, t.TempDir())
	p := Policy{SecretScanner: scanner}
	if p.scannerPath() != scanner {
		t.Fatal("explicit scanner ignored")
	}
	if err := scannerPreflight(context.Background(), p); err != nil {
		t.Fatal("healthy scanner preflight", err)
	}
	if err := os.WriteFile(scanner+".version", []byte("0.0.0"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := scannerPreflight(context.Background(), p); scanReason(err) != "SECRET_SCAN_UNAVAILABLE" {
		t.Fatal("wrong version accepted", err)
	}
}

func TestPolicyRequiresScannerAndClaudeHome(t *testing.T) {
	dir, p, _, _ := fixture(t)
	if err := validatePolicy(p, dir); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Policy){
		"missing scanner":   func(q *Policy) { q.SecretScanner = filepath.Join(t.TempDir(), "missing") },
		"relative scanner":  func(q *Policy) { q.SecretScanner = "gitleaks" },
		"missing home":      func(q *Policy) { q.ClaudeConfigDir = "" },
		"relative home":     func(q *Policy) { q.ClaudeConfigDir = "claude-config" },
		"home in workspace": func(q *Policy) { q.ClaudeConfigDir = q.Workspace },
	}
	for name, mutate := range bad {
		q := p
		mutate(&q)
		if validatePolicy(q, dir) == nil {
			t.Fatal("accepted", name)
		}
	}
	loose := filepath.Join(filepath.Dir(dir), "loose-home")
	if err := os.Mkdir(loose, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0755); err != nil {
		t.Fatal(err)
	}
	q := p
	q.ClaudeConfigDir = loose
	if validatePolicy(q, dir) == nil {
		t.Fatal("non-private Claude home accepted")
	}
}

func rawJournal(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReportFindingBlocksPostAndPersistsNoBody(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	leak := func(context.Context, Policy, Task) (Terminal, error) {
		return Terminal{Turns: 1, Result: "report " + scanMarker}, nil
	}
	worked, err := runCycle(context.Background(), dir, p, j, api, leak)
	if err == nil || worked || api.posts != 0 {
		t.Fatal("unsafe report was published", worked, err, api.posts)
	}
	_, j, err = loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := j.Records[taskID]
	if r.State != "UNCERTAIN" || r.Failure == nil || r.Failure.Stage != "SECRET_SCAN" || r.Failure.Reason != "SECRET_SCAN_FINDING" ||
		r.Body != "" || r.Result != "" || strings.Contains(rawJournal(t, dir), scanMarker) {
		t.Fatal("unsafe evidence handling", r)
	}
	// No replay and no later publication of the blocked result.
	if _, err := runCycle(context.Background(), dir, p, j, api, success); err == nil || api.posts != 0 {
		t.Fatal("blocked task was replayed", err)
	}
}

func TestReportScannerErrorBlocksPost(t *testing.T) {
	dir, p, j, head := fixture(t)
	if err := os.WriteFile(p.SecretScanner+".fail", nil, 0600); err != nil {
		t.Fatal(err)
	}
	api := &fakeRemote{p: p, list: []Comment{comment(p, head)}}
	if _, err := runCycle(context.Background(), dir, p, j, api, success); err == nil || api.posts != 0 {
		t.Fatal("scanner failure did not block", err, api.posts)
	}
	_, j, err := loadState(dir)
	if err != nil || j.Records[taskID].Failure == nil || j.Records[taskID].Failure.Reason != "SECRET_SCAN_UNAVAILABLE" {
		t.Fatal("fixed reason not recorded", err)
	}
}

func TestPublishRescansExactBodyBeforePost(t *testing.T) {
	dir, p, j, head := fixture(t)
	task := comment(p, head)
	r := Record{TaskID: taskID, CommentID: task.ID, TaskSHA: digest([]byte(task.Body)), State: "READY",
		Outcome: "GOAL_CLI_OK", Body: "tampered " + scanMarker}
	if err := transition(dir, j, r); err != nil {
		t.Fatal(err)
	}
	api := &fakeRemote{p: p, list: []Comment{task}}
	if err := publish(context.Background(), dir, j, p, r, api); scanReason(err) != "SECRET_SCAN_FINDING" || api.posts != 0 {
		t.Fatal("recovery path posted unscanned body", err, api.posts)
	}
	if j.Records[taskID].State != "READY" || j.Records[taskID].Failure.Reason != "SECRET_SCAN_FINDING" {
		t.Fatal("expected READY with fixed failure reason", j.Records[taskID])
	}
}

func leakingWorker(t *testing.T, dir, readme, result string) string {
	t.Helper()
	worker := filepath.Join(filepath.Dir(dir), "leak-worker")
	script := "#!/bin/sh\nset -eu\nprintf '%s\\n' '" + readme + "' >> README.md\n" +
		"printf '%s\\n' '" + claudeInit("Read", "Glob", "Grep", "Edit", "Write") + "'\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"num_turns\":1,\"result\":\"" + result + "\"}'\n"
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return worker
}

func TestCoupledScanBeforeFirstPush(t *testing.T) {
	for name, tc := range map[string]struct {
		readme, result string
		failScanner    bool
		reason         string
	}{
		"candidate blob":   {scanMarker, "candidate report", false, "SECRET_SCAN_FINDING"},
		"report only":      {"edit", "report " + scanMarker, false, "SECRET_SCAN_FINDING"},
		"scanner error":    {"edit", "candidate report", true, "SECRET_SCAN_UNAVAILABLE"},
		"clean both sides": {"edit", "candidate report", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir, p, _, head := publicationFixture(t)
			p.Claude = leakingWorker(t, dir, tc.readme, tc.result)
			p.PublishText = true // project the worker report into the outbound body
			dir += "-leak"
			if err := initState(dir, p); err != nil {
				t.Fatal(err)
			}
			_, j, err := loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failScanner {
				if err := os.WriteFile(p.SecretScanner+".fail", nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true}
			api.list = append(api.list, prTaskComment(p, head, taskID, "develop", 101))
			worked, err := runCycle(context.Background(), dir, p, j, api, execute)
			_, j, lerr := loadState(dir)
			if lerr != nil {
				t.Fatal(lerr)
			}
			if tc.reason == "" {
				if err != nil || !worked || api.pushes != 1 || api.posts != 1 {
					t.Fatal("clean candidate was not published", worked, err)
				}
				// The scanner saw the exact pushed commit object and blob, plus the report.
				log := scanLog(t, p.SecretScanner)
				commit, cerr := exec.Command("git", "-C", p.Workspace, "cat-file", "commit", api.head).Output()
				if cerr != nil || !strings.Contains(log, string(commit)) ||
					!strings.Contains(log, "old\nedit\n") || !strings.Contains(log, "README.md\n") ||
					!strings.Contains(log, "candidate report") {
					t.Fatal("scanned input is not bound to the pushed commit and posted body")
				}
				return
			}
			r := j.Records[taskID]
			if err == nil || worked || api.pushes != 0 || api.posts != 0 || api.head != head {
				t.Fatal("unsafe push or comment occurred", err, api.pushes, api.posts)
			}
			if r.State != "UNCERTAIN" || r.Advance != nil || r.Failure == nil || r.Failure.Reason != tc.reason ||
				strings.Contains(rawJournal(t, dir), scanMarker) {
				t.Fatal("unexpected durable record", r)
			}
			// Candidate evidence stays local and retained for owner review.
			if out, gerr := exec.Command("git", "-C", p.Workspace, "rev-parse", "--verify", "refs/agent-dispatcher/candidates/"+taskID).Output(); gerr != nil || len(out) == 0 {
				t.Fatal("candidate evidence not preserved", gerr)
			}
		})
	}
}

// Optional end-to-end check of the coupled candidate+report scan with the real
// pinned scanner, through runCycle/execute and the fake PR remote only (no
// network). Skipped unless AGENT_DISPATCHER_GITLEAKS names the executable.
// Canaries are generated per run and never logged.
func TestRealGitleaksCoupledPublication(t *testing.T) {
	scanner := os.Getenv("AGENT_DISPATCHER_GITLEAKS")
	if scanner == "" {
		t.Skip("residual gap: real Gitleaks " + gitleaksVersion + " not provided")
	}
	for name, tc := range map[string]struct{ candidate, report bool }{
		"clean both sides": {false, false},
		"candidate blob":   {true, false},
		"report only":      {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			canary, err := scanCanary()
			if err != nil {
				t.Fatal(err)
			}
			secret := strings.TrimSpace(string(canary)) // letters, digits, " " and "=" only: JSON/shell safe
			readme, result := "edit", "candidate report"
			if tc.candidate {
				readme = secret
			}
			if tc.report {
				result = "report " + secret
			}
			dir, p, _, head := publicationFixture(t)
			p.SecretScanner = scanner
			p.Claude = leakingWorker(t, dir, readme, result)
			p.PublishText = true
			dir += "-real"
			if err := initState(dir, p); err != nil {
				t.Fatal(err)
			}
			_, j, err := loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
			api := &fakePRRemote{fakeRemote: fakeRemote{p: p}, head: head, commit: true}
			api.list = append(api.list, prTaskComment(p, head, taskID, "develop", 101))
			worked, err := runCycle(context.Background(), dir, p, j, api, execute)
			_, j, lerr := loadState(dir)
			if lerr != nil {
				t.Fatal(lerr)
			}
			if strings.Contains(rawJournal(t, dir), secret) {
				t.Fatal("finding retained in journal")
			}
			if !tc.candidate && !tc.report {
				if err != nil || !worked || api.pushes != 1 || api.posts != 1 {
					t.Fatal("clean candidate was not published exactly once", worked, err, api.pushes, api.posts)
				}
				return
			}
			r := j.Records[taskID]
			if err == nil || worked || api.pushes != 0 || api.posts != 0 || api.head != head {
				t.Fatal("unsafe push or comment occurred", api.pushes, api.posts)
			}
			if r.State != "UNCERTAIN" || r.Advance != nil || r.Failure == nil || r.Failure.Stage != "SECRET_SCAN" ||
				r.Failure.Reason != "SECRET_SCAN_FINDING" || r.Body != "" || r.Result != "" {
				t.Fatal("unexpected durable record", r.State, r.Failure)
			}
			if out, gerr := exec.Command("git", "-C", p.Workspace, "rev-parse", "--verify", "refs/agent-dispatcher/candidates/"+taskID).Output(); gerr != nil || len(out) == 0 {
				t.Fatal("candidate evidence not preserved", gerr)
			}
		})
	}
}

func TestCandidateScanRefusesNonRegularAndMismatchedInput(t *testing.T) {
	dir, p, _, head := publicationFixture(t)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", p.Workspace}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	// A symlink entry is not an inspectable regular file.
	empty := git("hash-object", "-w", "--stdin")
	tree := git("rev-parse", head+"^{tree}")
	idx := filepath.Join(filepath.Dir(dir), "index-for-link")
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", p.Workspace}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+idx)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("read-tree", tree)
	run("update-index", "--add", "--cacheinfo", "120000,"+empty+",src/link")
	newTree := run("write-tree")
	sha := git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", newTree, "-p", head, "-m", "Dispatcher candidate "+taskID)
	git("update-ref", "refs/agent-dispatcher/candidates/"+taskID, sha)
	task := Task{ID: taskID, BaseSHA: head}
	c := Candidate{SHA: sha, Tree: newTree, Ref: "refs/agent-dispatcher/candidates/" + taskID, DiffSHA: strings.Repeat("a", 64), Files: 1}
	if _, err := candidateScanInputs(context.Background(), p, task, c); scanReason(err) != "SECRET_SCAN_UNINSPECTABLE" {
		t.Fatal("symlink candidate accepted", err)
	}
	// A candidate that is not the commit bound to the push never matches.
	r := Record{Body: "report", Advance: &PRAdvance{PR: 101, Branch: "feat/work", OldSHA: head, NewSHA: strings.Repeat("b", 40)}}
	if err := scanOutbound(context.Background(), p, task, r, &c); scanReason(err) != "SECRET_SCAN_UNINSPECTABLE" {
		t.Fatal("mismatched candidate binding accepted", err)
	}
	r.Advance = &PRAdvance{PR: 101, Branch: "feat/work", OldSHA: head, NewSHA: sha}
	if err := scanOutbound(context.Background(), p, task, r, nil); scanReason(err) != "SECRET_SCAN_UNINSPECTABLE" {
		t.Fatal("push without candidate accepted", err)
	}
}
