package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

const maxState = 16 << 20

var (
	repoRE     = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$")
	idRE       = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	shaRE      = regexp.MustCompile("^[0-9a-f]{40}$")
	errStopped = errors.New("owner stopped or policy expired")
)

type Record struct {
	TaskID    string       `json:"task_id"`
	CommentID int64        `json:"comment_id"`
	TaskSHA   string       `json:"task_sha256"`
	State     string       `json:"state"`
	Outcome   string       `json:"outcome,omitempty"`
	Body      string       `json:"body,omitempty"`
	Result    string       `json:"result,omitempty"`
	RemoteID  int64        `json:"remote_id,omitempty"`
	Advance   *PRAdvance   `json:"advance,omitempty"`
	Failure   *TaskFailure `json:"failure,omitempty"`

	Execution *ExecutionEvidence `json:"execution,omitempty"`
	// Absent in journals written before denial evidence existed.
	PermissionDenial *PermissionDenial `json:"permission_denial,omitempty"`
}

// Rejected comments never reached reservation. Store only identity and a fixed reason.
type Rejection struct {
	CommentID int64  `json:"comment_id"`
	TaskID    string `json:"task_id,omitempty"`
	BodySHA   string `json:"body_sha256"`
	Reason    string `json:"reason"`
}

type Journal struct {
	Version      int                 `json:"version"`
	PolicySHA    string              `json:"policy_sha256"`
	Records      map[string]Record   `json:"records"`
	Rejections   map[int64]Rejection `json:"rejections,omitempty"`
	Status       *StatusBinding      `json:"live_status,omitempty"`
	BoundPR      int64               `json:"bound_pr,omitempty"`
	BoundPRs     map[string]int64    `json:"bound_prs,omitempty"`
	DynamicItems map[string]string   `json:"dynamic_items,omitempty"`
}

func privateInfo(path string, mode os.FileMode, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm() != mode ||
		(dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return errors.New("invalid private state path")
	}
	return nil
}

func canonicalDir(path string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || real != path {
		return errors.New("absolute non-symlink directory required")
	}
	return privateInfo(path, 0700, true)
}

func readPrivate(path string, limit int64) ([]byte, error) {
	if err := privateInfo(path, 0600, false); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("invalid opened state file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("state read failed or too large")
	}
	return data, nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func writeJournal(dir string, j *Journal) error {
	data, err := json.Marshal(j)
	if err != nil || len(data) > maxState {
		return errors.New("journal size limit")
	}
	if err = privateInfo(filepath.Join(dir, "journal.json"), 0600, false); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".journal-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "journal.json")); err != nil {
		return err
	}
	return syncDir(dir)
}

func initState(dir string, p Policy) error {
	if p.DynamicWorkItems != nil && p.GrantID == "" {
		return errors.New("dynamic work items require managed grant enrollment")
	}
	if err := checkPolicy(dir, p); err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := syncDir(parent); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	journal := Journal{Version: 3, PolicySHA: digest(data), Records: map[string]Record{}}
	if p.LiveStatus {
		binding, err := newStatusBinding()
		if err != nil {
			return err
		}
		journal.Status = binding
	}
	j, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"policy.json", data}, {"journal.json", j}, {"lock", nil},
	} {
		if err := writeNew(filepath.Join(dir, entry.name), entry.data); err != nil {
			return err
		}
	}
	return nil
}

func loadState(dir string) (Policy, *Journal, error) {
	p, j, err := loadHistory(dir)
	if err != nil {
		return p, nil, err
	}
	if p.GrantID != "" {
		return p, nil, errors.New("managed grant requires supervisor")
	}
	if err := validatePolicyEnvironment(p); err != nil {
		return p, nil, err
	}
	return p, j, nil
}

// History is evidence, never execution authority. Keep the full journal
// integrity checks even when a grant's runtime no longer exists.
func loadHistory(dir string) (Policy, *Journal, error) {
	var p Policy
	var j Journal
	if err := canonicalDir(dir); err != nil {
		return p, nil, err
	}
	raw, err := readPrivate(filepath.Join(dir, "policy.json"), 65536)
	if err != nil {
		return p, nil, err
	}
	if err = decodeStrict(raw, &p); err != nil {
		return p, nil, err
	}
	if err = validatePolicyShape(p, dir); err != nil {
		return p, nil, err
	}
	data, err := readPrivate(filepath.Join(dir, "journal.json"), maxState)
	if err != nil {
		return p, nil, err
	}
	if err = decodeStrict(data, &j); err != nil {
		return p, nil, err
	}
	if j.Version != 3 || j.PolicySHA != digest(raw) || j.Records == nil {
		return p, nil, errors.New("journal/policy mismatch")
	}
	if err := validateStatusBinding(p, j.Status); err != nil {
		return p, nil, err
	}
	seen := map[int64]bool{}
	active := 0
	for key, r := range j.Records {
		if key != r.TaskID || !idRE.MatchString(key) || r.CommentID <= p.After ||
			seen[r.CommentID] || len(r.TaskSHA) != 64 {
			return p, nil, errors.New("invalid journal record")
		}
		seen[r.CommentID] = true
		if !validTaskFailure(r) || !validExecutionEvidence(r) || !validPermissionDenial(r) {
			return p, nil, errors.New("invalid task failure metadata")
		}
		if err := validateAdvanceRecord(publicationForRecord(p, &j, r), r); err != nil {
			return p, nil, err
		}
		switch r.State {
		case "ADVANCING":
			active++
		case "RESERVED", "UNCERTAIN":
			active++
		case "READY", "PUBLISHING":
			active++
			if r.Body == "" || !completedOutcome(r.Outcome) {
				return p, nil, errors.New("invalid pending result")
			}
		case "PUBLISHED":
			if r.RemoteID < 1 || r.Body == "" || !completedOutcome(r.Outcome) {
				return p, nil, errors.New("invalid published record")
			}
		default:
			return p, nil, errors.New("invalid state")
		}
	}
	if p.DynamicWorkItems == nil && len(j.DynamicItems) != 0 {
		return p, nil, errors.New("dynamic items without delegation")
	}
	if err := validateBootstrapJournal(p, &j); err != nil {
		return p, nil, err
	}
	rejectedIDs := map[string]bool{}
	for id, r := range j.Rejections {
		if id != r.CommentID || id <= p.After || seen[id] || len(r.BodySHA) != 64 ||
			!validRejectionReason(r.Reason) {
			return p, nil, errors.New("invalid rejected comment record")
		}
		if r.TaskID != "" {
			if !idRE.MatchString(r.TaskID) || rejectedIDs[r.TaskID] {
				return p, nil, errors.New("invalid rejected task identity")
			}
			if _, ok := j.Records[r.TaskID]; ok {
				return p, nil, errors.New("rejected task identity reused")
			}
			rejectedIDs[r.TaskID] = true
		}
	}
	if active > 1 {
		return p, nil, errors.New("multiple unresolved records")
	}
	if p.MaxTasks > 0 && len(j.Records) > p.MaxTasks {
		return p, nil, errors.New("journal exceeds local task limit")
	}
	return p, &j, nil
}

var errDispatcherLocked = errors.New("dispatcher already active or lock unavailable")

func lockState(dir string) (*os.File, error) {
	return lockNamedState(dir, "lock")
}

func lockNamedState(dir, name string) (*os.File, error) {
	if err := canonicalDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if err := privateInfo(path, 0600, false); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errDispatcherLocked
		}
		return nil, errors.New("dispatcher already active or lock unavailable")
	}
	return f, nil
}

func stopState(dir string) error {
	if err := canonicalDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, "STOP")
	err := writeNew(path, []byte("OWNER_STOP\n"))
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	// Closing an expired grant for budget reuse is not an Owner decision; a
	// later revocation must still be recorded as one.
	content, _, err := stopContent(dir)
	if err == nil && content == sealedStop {
		return replacePrivate(path, []byte("OWNER_STOP\n"))
	}
	return nil
}

func allowed(dir string, p Policy) bool {
	_, err := os.Lstat(filepath.Join(dir, "STOP"))
	if !errors.Is(err, os.ErrNotExist) || !time.Now().Before(p.Expires) {
		return false
	}
	// Apply the supervisor STOP gate at the final launch and publication
	// checks as well as at the polling boundary.
	if p.GrantID != "" {
		if filepath.Base(dir) != "grant-"+p.GrantID {
			return false
		}
		_, err = os.Lstat(filepath.Join(filepath.Dir(dir), "STOP"))
		return errors.Is(err, os.ErrNotExist)
	}
	return true
}

func transition(dir string, j *Journal, r Record) error {
	j.Records[r.TaskID] = r
	if err := writeJournal(dir, j); err != nil {
		return fmt.Errorf("durable transition failed: %w", err)
	}
	return nil
}
