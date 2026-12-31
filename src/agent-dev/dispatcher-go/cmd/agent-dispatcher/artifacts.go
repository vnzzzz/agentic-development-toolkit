package main

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
)

const (
	maxStdoutArtifactBytes   = 1 << 20
	maxArtifactProducerLinks = 128
)

var artifactSHA256RE = regexp.MustCompile("^[0-9a-f]{64}$")

type artifactDescriptor struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type artifactReference struct {
	TaskID string `json:"task_id"`
	SHA256 string `json:"sha256"`
}

// Private handoff is opt-in for bounded persistent sessions, and never
// publishes the raw stdout/tail. Task and grant limits bound retained bytes
// (at most 32 MiB per grant). Finished grants keep theirs, so the total of a
// supervisor grows with its retained history.
func validateArtifactCatalog(p Policy) error {
	links := 0
	for _, s := range p.Profiles {
		if s.StdoutArtifactMaxBytes == 0 && s.StdinFromProfiles == nil && s.FileArtifactMaxBytes == 0 && s.FileFromProfiles == nil {
			continue
		}
		if s.Mode != "command" || !sessionMode(p) || p.StateStorage != "persistent" || p.PublishText ||
			p.MaxTasks < 1 || p.MaxTasks > 32 || s.StdoutArtifactMaxBytes < 0 || s.FileArtifactMaxBytes < 0 ||
			s.StdoutArtifactMaxBytes > maxStdoutArtifactBytes || s.FileArtifactMaxBytes > maxStdoutArtifactBytes ||
			(s.StdoutArtifactMaxBytes > 0 && s.FileArtifactMaxBytes > 0) ||
			(s.StdinFromProfiles != nil && s.FileFromProfiles != nil) || len(artifactProducerNames(s)) > 32 ||
			(s.StdinFromProfiles != nil && len(s.StdinFromProfiles) == 0) ||
			(s.FileFromProfiles != nil && len(s.FileFromProfiles) == 0) {
			return errors.New("artifact handoff requires bounded private command session")
		}
		links += len(artifactProducerNames(s))
		if links > maxArtifactProducerLinks {
			return errors.New("artifact producer catalog exceeds limit")
		}
		seen := map[string]bool{}
		for _, name := range artifactProducerNames(s) {
			producer, ok := p.Profiles[name]
			if !ok || seen[name] || producer.Mode != "command" || artifactOutputLimit(producer) <= 0 ||
				artifactOutputLimit(producer) > maxStdoutArtifactBytes {
				return errors.New("invalid local artifact producer catalog")
			}
			seen[name] = true
		}
	}
	return nil
}

func validArtifactSelection(s ExecutionProfile, t Task) bool {
	if len(artifactProducerNames(s)) == 0 {
		return t.ArtifactTaskID == "" && t.ArtifactSHA == "" && !t.artifactReady && t.artifactStdin == ""
	}
	return s.Mode == "command" && idRE.MatchString(t.ArtifactTaskID) && t.ArtifactTaskID != t.ID &&
		artifactSHA256RE.MatchString(t.ArtifactSHA)
}

func validArtifactResult(m resultMetadata) bool {
	if m.StdoutArtifact == nil && m.FileArtifact == nil && m.ArtifactInput == nil {
		return true
	}
	if m.Agent != "command" || m.ExitCode == nil || m.Outcome != "COMMAND_EXITED" {
		return false
	}
	if m.StdoutArtifact != nil && m.FileArtifact != nil {
		return false
	}
	for _, a := range []*artifactDescriptor{m.StdoutArtifact, m.FileArtifact} {
		if a != nil && (*m.ExitCode != 0 || a.Bytes < 0 ||
			a.Bytes > maxStdoutArtifactBytes || !artifactSHA256RE.MatchString(a.SHA256)) {
			return false
		}
	}
	if a := m.ArtifactInput; a != nil && (!idRE.MatchString(a.TaskID) || a.TaskID == m.TaskID ||
		!artifactSHA256RE.MatchString(a.SHA256)) {
		return false
	}
	return true
}

func artifactPath(dir, id string) string {
	// Callers validate UUIDs before invoking this helper.
	return filepath.Join(dir, "stdout-"+id+".bin")
}

// Admission resolves a logical identity from this journal only. A missing,
// foreign, unpublished or unauthorized producer is an invalid task, not
// authorization to look elsewhere or regenerate it.
type resolvedArtifact struct {
	artifactDescriptor
	file bool
}

func artifactSource(p Policy, j *Journal, t Task) (resolvedArtifact, error) {
	var empty resolvedArtifact
	spec, err := resolveProfile(p, t.Profile)
	if err != nil || !validArtifactSelection(spec, t) || t.ArtifactTaskID == "" {
		return empty, errors.New("invalid artifact reference")
	}
	r, ok := j.Records[t.ArtifactTaskID]
	if !ok || r.State != "PUBLISHED" || r.RemoteID < 1 || r.TaskID != t.ArtifactTaskID || r.RemoteID >= t.CommentID {
		return empty, errors.New("artifact producer is not a prior published task in this grant")
	}
	m, err := parseResultMetadata(r.Body)
	if err != nil || m.TaskID != r.TaskID || m.CommentID != r.CommentID ||
		m.TaskSHA != r.TaskSHA || m.PolicySHA != j.PolicySHA || m.Repo != p.Repo ||
		m.ResultSHA != digest([]byte(r.Result)) || !slices.Contains(artifactProducerNames(spec), m.Profile) {
		return empty, errors.New("artifact descriptor outside local scope")
	}
	producer, err := resolveProfile(p, m.Profile)
	a := m.StdoutArtifact
	file := producer.FileArtifactMaxBytes > 0
	if file {
		a = m.FileArtifact
	}
	if err != nil || a == nil || artifactOutputLimit(producer) <= 0 || a.Bytes > artifactOutputLimit(producer) ||
		a.SHA256 != t.ArtifactSHA || (file && !fileArtifactMatchesReport(*a, r.Result)) ||
		(!file && !artifactMatchesReport(*a, r.Result, 0)) {
		return empty, errors.New("artifact producer outside local bounds")
	}
	return resolvedArtifact{artifactDescriptor: *a, file: file}, nil
}

func readArtifact(dir, id string, a artifactDescriptor) ([]byte, error) {
	if !idRE.MatchString(id) || a.Bytes < 0 || a.Bytes > maxStdoutArtifactBytes ||
		!artifactSHA256RE.MatchString(a.SHA256) || canonicalDir(dir) != nil {
		return nil, errors.New("invalid artifact storage identity")
	}
	data, err := readPrivate(artifactPath(dir, id), a.Bytes)
	if err != nil || int64(len(data)) != a.Bytes || digest(data) != a.SHA256 {
		return nil, errors.New("retained artifact missing or modified; owner review required")
	}
	return data, nil
}

func readArtifactInput(dir string, p Policy, j *Journal, t Task) ([]byte, error) {
	a, err := artifactSource(p, j, t)
	if err != nil {
		return nil, err
	}
	if a.file {
		return readRetainedFileArtifact(dir, t.ArtifactTaskID, a.artifactDescriptor)
	}
	return readArtifact(dir, t.ArtifactTaskID, a.artifactDescriptor)
}

// Only a completed successful worker with drift checks already passed can
// create an output file. Exclusive creation and fsync precede READY; orphan
// files on interruption are retained, never automatically reused/deleted.
func storeStdoutArtifact(ctx context.Context, dir string, p Policy, t Task, spec ExecutionProfile, terminal Terminal) (*artifactDescriptor, error) {
	if ctx.Err() != nil || !allowed(dir, p) || canonicalDir(dir) != nil || !idRE.MatchString(t.ID) ||
		spec.StdoutArtifactMaxBytes <= 0 || spec.StdoutArtifactMaxBytes > maxStdoutArtifactBytes ||
		terminal.CommandExit == nil || *terminal.CommandExit != 0 || terminal.artifactStdout == nil {
		return nil, errors.New("artifact retention outside local scope")
	}
	data := *terminal.artifactStdout
	a := artifactDescriptor{SHA256: digest(data), Bytes: int64(len(data))}
	if a.Bytes > spec.StdoutArtifactMaxBytes || !artifactMatchesReport(a, terminal.Result, 0) {
		return nil, errors.New("artifact exceeds local bound or differs from command evidence")
	}
	if err := writeNew(artifactPath(dir, t.ID), data); err != nil {
		return nil, err
	}
	if _, err := readArtifact(dir, t.ID, a); err != nil {
		return nil, err
	}
	return &a, nil
}

func artifactMatchesReport(a artifactDescriptor, raw string, exit int) bool {
	var report struct {
		ExitCode    int    `json:"exit_code"`
		ArgvSHA     string `json:"argv_sha256"`
		StdoutBytes int64  `json:"stdout_bytes"`
		StdoutSHA   string `json:"stdout_sha256"`
		StdoutTail  string `json:"stdout_tail"`
	}
	return decodeStrict([]byte(raw), &report) == nil && report.ExitCode == exit &&
		report.StdoutBytes == a.Bytes && report.StdoutSHA == a.SHA256 && artifactSHA256RE.MatchString(report.ArgvSHA)
}

func verifyStoredArtifact(dir string, p Policy, j *Journal, r Record) error {
	enabled := false
	for _, s := range p.Profiles {
		enabled = enabled || artifactOutputLimit(s) > 0 || len(artifactProducerNames(s)) != 0
	}
	if !enabled {
		return nil
	}
	m, err := parseResultMetadata(r.Body)
	if err != nil || m.TaskID != r.TaskID || m.TaskSHA != r.TaskSHA || m.CommentID != r.CommentID ||
		m.PolicySHA != j.PolicySHA || m.Repo != p.Repo || m.ResultSHA != digest([]byte(r.Result)) {
		return errors.New("invalid artifact result binding")
	}
	spec, err := resolveProfile(p, m.Profile)
	if err != nil {
		return err
	}
	if (len(artifactProducerNames(spec)) != 0) != (m.ArtifactInput != nil) {
		return errors.New("missing or unexpected input artifact reference")
	}
	if m.ArtifactInput != nil {
		if _, err := artifactSource(p, j, Task{ID: m.TaskID, Profile: m.Profile, CommentID: m.CommentID,
			ArtifactTaskID: m.ArtifactInput.TaskID, ArtifactSHA: m.ArtifactInput.SHA256}); err != nil {
			return err
		}
	}
	if spec.FileArtifactMaxBytes > 0 && m.ExitCode != nil && *m.ExitCode == 0 {
		if m.FileArtifact == nil || m.FileArtifact.Bytes > spec.FileArtifactMaxBytes ||
			!fileArtifactMatchesReport(*m.FileArtifact, r.Result) {
			return errors.New("missing authorized file artifact descriptor")
		}
		_, err = readRetainedFileArtifact(dir, r.TaskID, *m.FileArtifact)
		return err
	}
	if spec.StdoutArtifactMaxBytes > 0 && m.ExitCode != nil && *m.ExitCode == 0 {
		if m.StdoutArtifact == nil || m.StdoutArtifact.Bytes > spec.StdoutArtifactMaxBytes ||
			!artifactMatchesReport(*m.StdoutArtifact, r.Result, *m.ExitCode) {
			return errors.New("missing authorized artifact descriptor")
		}
		_, err = readArtifact(dir, r.TaskID, *m.StdoutArtifact)
		return err
	}
	if m.StdoutArtifact != nil || m.FileArtifact != nil {
		return errors.New("unexpected artifact descriptor")
	}
	return nil
}
