package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Outbound secret scan. Detection is delegated entirely to the established
// Gitleaks scanner with its embedded default rules; this file contains no
// detection patterns. It only (a) assembles the exact outbound bytes, (b)
// refuses content the scanner cannot inspect, and (c) runs the scanner in an
// environment that no repository, user or ambient configuration can influence.
//
// Scope is bounded: the exact result/comment body about to be posted and, when
// the same task pushes a candidate, the exact commit object, changed paths and
// new or changed regular-file blobs of that single-commit delta. It never reads
// historical state, the local DB/CAS/PDF store, or credential paths.
const (
	// Fixed, reviewed scanner version. Install with scripts/install-gitleaks.sh.
	gitleaksVersion = "8.30.0"

	bundledScannerPath = "/usr/local/lib/agent-dev/gitleaks"

	scanInputLimit = 2 << 20  // equals the candidate per-file limit
	scanTotalLimit = 16 << 20 // equals the candidate total limit
	scanInputCount = 131      // report + 128 candidate files + commit object + path list
)

// Fixed vocabulary only. Scanner output, matches and file names are never
// retained, printed or journaled.
type scanFailure string

func (e scanFailure) Error() string { return string(e) }

const (
	scanFinding       scanFailure = "SECRET_SCAN_FINDING"
	scanUnavailable   scanFailure = "SECRET_SCAN_UNAVAILABLE"
	scanUninspectable scanFailure = "SECRET_SCAN_UNINSPECTABLE"
)

func validScanReason(reason string) bool {
	switch scanFailure(reason) {
	case scanFinding, scanUnavailable, scanUninspectable:
		return true
	}
	return false
}

func (p Policy) scannerPath() string {
	if p.SecretScanner != "" {
		return p.SecretScanner
	}
	return bundledScannerPath
}

// Check the actual fixed scanner and its rules before admitting work. Only
// synthetic input is used; per-publication scanning remains mandatory.
func scannerPreflight(parent context.Context, p Policy) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return scanInputs(ctx, p.scannerPath(), [][]byte{[]byte("dispatcher preflight\n")})
}

func validateScanner(path string) error {
	info, err := os.Stat(path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		!info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("invalid trusted secret scanner executable")
	}
	return nil
}

// The scanner never receives ambient environment: no GITLEAKS_* configuration
// or token. HOME and the working directory are private and empty.
func scanEnv(root string) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + filepath.Join(root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "home"), "LANG=C.UTF-8"}
}

// runScan inspects one directory of regular files. Exit 0 means clean and the
// distinct exit 2 means findings. Gitleaks reports its own failures as exit 1,
// so every other result is an error, never a pass.
func runScan(ctx context.Context, scanner, root, target string) error {
	args := []string{"dir", "--no-banner", "--no-color", "--redact", "--log-level", "error",
		"--exit-code", "2", "--max-target-megabytes", "4", "--ignore-gitleaks-allow", target}
	_, code, err := runCommandExit(ctx, 120*time.Second, 1<<20, filepath.Join(root, "cwd"),
		scanEnv(root), nil, scanner, args...)
	if err != nil {
		return scanUnavailable
	}
	switch code {
	case 0:
		return nil
	case 2:
		return scanFinding
	}
	return scanUnavailable
}

func writeScanDir(dir string, inputs [][]byte) error {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for i, data := range inputs {
		// Neutral names: no repository path can select a scanner allowlist.
		name := filepath.Join(dir, "input-"+strconv.Itoa(i+1)+".txt")
		if err := os.WriteFile(name, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// A fresh synthetic positive control exercises the scanner, its default
// rules and clean environment. It is generated, never committed.
func scanCanary() ([]byte, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	return canaryFromRandom(raw), nil
}

func canaryFromRandom(raw [16]byte) []byte {
	// Gitleaks v8.30.0's aws-access-token rule requires entropy > 3
	// and excludes the EXAMPLE suffix. Pick distinct base32 characters
	// without replacement, excluding the prefix's A, K and I. Even a
	// degenerate random input gives a 20-character match with entropy
	// log2(20)-2/20 > 3 and cannot end in EXAMPLE. Modulo bias is
	// irrelevant for this synthetic control; no credential is generated.
	pool := []byte("BCDEFGHJLMNOPQRSTUVWXYZ234567")
	for i, b := range raw {
		j := int(b) % len(pool)
		raw[i] = pool[j]
		pool[j] = pool[len(pool)-1]
		pool = pool[:len(pool)-1]
	}
	return []byte("canary = " + "AKIA" + string(raw[:]) + "\n")
}

// scanInputs fails closed. Anything not valid UTF-8 text, over a limit or
// containing NUL is uninspectable: the scanner may silently skip binary or
// oversize files, so such content is refused before it can reach the scanner.
func scanInputs(ctx context.Context, scanner string, inputs [][]byte) error {
	if validateScanner(scanner) != nil {
		return scanUnavailable
	}
	if len(inputs) == 0 || len(inputs) > scanInputCount {
		return scanUninspectable
	}
	total := 0
	for _, data := range inputs {
		total += len(data)
		if len(data) > scanInputLimit || total > scanTotalLimit ||
			!utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
			return scanUninspectable
		}
	}
	root, err := os.MkdirTemp("", "dispatcher-scan-")
	if err != nil {
		return scanUnavailable
	}
	defer os.RemoveAll(root)
	for _, name := range []string{"home", "cwd"} {
		if os.Mkdir(filepath.Join(root, name), 0700) != nil {
			return scanUnavailable
		}
	}
	out, code, err := runCommandExit(ctx, 20*time.Second, 4096, filepath.Join(root, "cwd"),
		scanEnv(root), nil, scanner, "version")
	if got := strings.TrimPrefix(strings.TrimSpace(string(out)), "v"); err != nil || code != 0 || got != gitleaksVersion {
		return scanUnavailable
	}
	canary, err := scanCanary()
	if err != nil {
		return scanUnavailable
	}
	canaryDir := filepath.Join(root, "canary")
	if writeScanDir(canaryDir, [][]byte{canary}) != nil || runScan(ctx, scanner, root, canaryDir) != scanFinding {
		return scanUnavailable
	}
	target := filepath.Join(root, "target")
	if writeScanDir(target, inputs) != nil {
		return scanUnavailable
	}
	return runScan(ctx, scanner, root, target)
}

// Exact candidate delta: the commit object, the changed path list and every
// new or changed blob of the single commit that will be pushed. Symlinks,
// submodules and anything else that is not a regular file are uninspectable.
func candidateScanInputs(ctx context.Context, p Policy, t Task, c Candidate) ([][]byte, error) {
	if err := verifyAdvanceCandidate(ctx, p, t, c); err != nil {
		return nil, scanUninspectable
	}
	commit, err := sessionGit(ctx, p.Workspace, "cat-file", "commit", c.SHA)
	if err != nil {
		return nil, scanUnavailable
	}
	raw, err := sessionGit(ctx, p.Workspace, "diff-tree", "-r", "-z", "--raw", "--no-abbrev",
		"--no-renames", "--no-ext-diff", "--no-textconv", t.BaseSHA, c.SHA, "--")
	if err != nil {
		return nil, scanUnavailable
	}
	entries, err := nulPaths(raw)
	if err != nil || len(entries)%2 != 0 || len(entries)/2 != c.Files {
		return nil, scanUninspectable
	}
	inputs := [][]byte{commit, nil}
	total := int64(len(commit))
	if total > scanInputLimit {
		return nil, scanUninspectable
	}
	var paths []string
	for i := 0; i < len(entries); i += 2 {
		fields := strings.Fields(strings.TrimPrefix(entries[i], ":"))
		if len(fields) != 5 {
			return nil, scanUninspectable
		}
		paths = append(paths, entries[i+1])
		if fields[4] == "D" {
			continue
		}
		if (fields[1] != "100644" && fields[1] != "100755") || !shaRE.MatchString(fields[3]) {
			return nil, scanUninspectable
		}
		size, err := sessionGit(ctx, p.Workspace, "cat-file", "-s", fields[3])
		n, parseErr := strconv.ParseInt(strings.TrimSpace(string(size)), 10, 64)
		if err != nil || parseErr != nil || n < 0 || n > scanInputLimit || total+n > scanTotalLimit {
			return nil, scanUninspectable
		}
		blob, err := sessionGit(ctx, p.Workspace, "cat-file", "blob", fields[3])
		if err != nil || int64(len(blob)) != n {
			return nil, scanUnavailable
		}
		total += n
		inputs = append(inputs, blob)
	}
	inputs[1] = []byte(strings.Join(paths, "\n") + "\n")
	return inputs, nil
}

// scanOutbound inspects exactly what will leave the machine for this task:
// the result body, plus the candidate commit delta when a push is bound to it.
// Call before the first remote mutation of either kind.
func scanOutbound(ctx context.Context, p Policy, t Task, r Record, c *Candidate) error {
	inputs := [][]byte{[]byte(r.Body)}
	if r.Advance != nil {
		if c == nil || c.SHA != r.Advance.NewSHA {
			return scanUninspectable
		}
		more, err := candidateScanInputs(ctx, p, t, *c)
		if err != nil {
			return err
		}
		inputs = append(inputs, more...)
	}
	return scanInputs(ctx, p.scannerPath(), inputs)
}
