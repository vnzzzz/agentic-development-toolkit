package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const (
	artifactInputArg  = "@artifact-input@"
	artifactOutputArg = "@artifact-output@"
)

func artifactProducerNames(s ExecutionProfile) []string {
	if s.FileFromProfiles != nil {
		return s.FileFromProfiles
	}
	return s.StdinFromProfiles
}

func artifactOutputLimit(s ExecutionProfile) int64 {
	return max(s.StdoutArtifactMaxBytes, s.FileArtifactMaxBytes)
}

func usesFileArtifact(s ExecutionProfile) bool {
	return s.FileArtifactMaxBytes > 0 || len(s.FileFromProfiles) != 0
}

// A whole locally authored argv element, not remote interpolation. Validate
// all effective command variants; no shell expansion or path from the task.
func validFileArtifactArgv(s ExecutionProfile, argv []string) bool {
	if !usesFileArtifact(s) {
		return true
	}
	if s.Mode != "command" || len(argv) == 0 || argv[0] == artifactInputArg || argv[0] == artifactOutputArg {
		return false
	}
	in, out := 0, 0
	for _, arg := range argv[1:] {
		switch arg {
		case artifactInputArg:
			in++
		case artifactOutputArg:
			out++
		}
	}
	return in <= 1 && out <= 1 &&
		(in == 1) == (len(s.FileFromProfiles) != 0) &&
		(out == 1) == (s.FileArtifactMaxBytes > 0)
}

func validateFileArtifactArgv(s ExecutionProfile) error {
	if !usesFileArtifact(s) {
		return nil
	}
	names := commandVariantNames(s)
	if len(names) == 0 {
		names = []string{""}
	}
	for _, name := range names {
		argv, err := selectedCommandArgv(s, name)
		if err != nil || !validFileArtifactArgv(s, argv) {
			return errors.New("file artifact requires exactly one authorized whole-argument slot per direction")
		}
	}
	return nil
}

func fileArtifactDir(dir, id string) string {
	return filepath.Join(dir, "artifact-io-"+id)
}

func prepareFileArtifactIO(ctx context.Context, dir string, p Policy, t *Task) error {
	s, err := resolveProfile(p, t.Profile)
	if err != nil || !validArtifactSelection(s, *t) {
		return errors.New("invalid file artifact profile")
	}
	if !usesFileArtifact(s) {
		return nil
	}
	if ctx.Err() != nil || !allowed(dir, p) || canonicalDir(dir) != nil || !idRE.MatchString(t.ID) || t.artifactIODir != "" {
		return errors.New("file artifact preparation outside scope")
	}
	path := fileArtifactDir(dir, t.ID)
	if err := os.Mkdir(path, 0700); err != nil {
		return errors.New("private file artifact directory unavailable")
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if len(s.FileFromProfiles) != 0 {
		if !t.artifactReady || digest([]byte(t.artifactStdin)) != t.ArtifactSHA {
			return errors.New("file input not verified")
		}
		if err := writeNew(filepath.Join(path, "input"), []byte(t.artifactStdin)); err != nil {
			return errors.New("file input preparation failed")
		}
	}
	t.artifactIODir = path
	return nil
}

func fileArtifactCommandInput(t Task, s ExecutionProfile, argv []string) ([]string, []byte, error) {
	if !usesFileArtifact(s) {
		return argv, []byte(t.artifactStdin), nil
	}
	if !validFileArtifactArgv(s, argv) || t.artifactIODir == "" || canonicalDir(t.artifactIODir) != nil ||
		!idRE.MatchString(t.ID) || filepath.Base(t.artifactIODir) != "artifact-io-"+t.ID {
		return nil, nil, errors.New("invalid prepared file artifact directory")
	}
	if s.FileArtifactMaxBytes > 0 {
		if _, err := os.Lstat(filepath.Join(t.artifactIODir, "output")); !errors.Is(err, os.ErrNotExist) {
			return nil, nil, errors.New("file output already exists or unavailable")
		}
	}
	argv = slices.Clone(argv)
	stdin := []byte(t.artifactStdin)
	if len(s.FileFromProfiles) != 0 {
		path := filepath.Join(t.artifactIODir, "input")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, nil, errors.New("invalid prepared file input")
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Nlink != 1 {
			return nil, nil, errors.New("prepared input must be an independent file")
		}
		data, err := readPrivate(path, maxStdoutArtifactBytes)
		if err != nil || digest(data) != t.ArtifactSHA || !t.artifactReady {
			return nil, nil, errors.New("prepared file input changed")
		}
		stdin = nil
	}
	for i, arg := range argv {
		switch arg {
		case artifactInputArg:
			argv[i] = filepath.Join(t.artifactIODir, "input")
		case artifactOutputArg:
			argv[i] = filepath.Join(t.artifactIODir, "output")
		}
	}
	return argv, stdin, nil
}

// File output is retained in place. Open only the fixed output name under
// the private task directory; reject links, nonregular files, foreign UID,
// excessive bytes, and any pre-existing output before launch. This is not
// an OS isolation boundary against malicious same-UID commands.
func openFileArtifact(path string, limit int64, capture bool) ([]byte, error) {
	if canonicalDir(path) != nil || limit < 0 || limit > maxStdoutArtifactBytes {
		return nil, errors.New("invalid private file artifact directory or bound")
	}
	dirfd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("private file artifact directory unavailable")
	}
	defer syscall.Close(dirfd)
	var ds syscall.Stat_t
	if syscall.Fstat(dirfd, &ds) != nil || ds.Mode&syscall.S_IFMT != syscall.S_IFDIR || ds.Mode&0777 != 0700 || int(ds.Uid) != os.Geteuid() {
		return nil, errors.New("invalid opened file artifact directory")
	}
	// Reject a special file before opening it as well as checking the
	// opened descriptor. The private directory and trusted same-UID
	// command boundary still apply; this is not an adversarial sandbox.
	info, err := os.Lstat(filepath.Join(path, "output"))
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("file artifact output must be regular")
	}
	before, ok := info.Sys().(*syscall.Stat_t)
	if !ok || before.Nlink != 1 || int(before.Uid) != os.Geteuid() || before.Size > limit {
		return nil, errors.New("invalid file artifact output identity")
	}
	fd, err := syscall.Openat(dirfd, "output", syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("file artifact output missing or inaccessible")
	}
	f := os.NewFile(uintptr(fd), "artifact-output")
	defer f.Close()
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		int(st.Uid) != os.Geteuid() || st.Nlink != 1 || st.Size < 0 || st.Size > limit ||
		st.Dev != before.Dev || st.Ino != before.Ino ||
		(!capture && st.Mode&0777 != 0600) {
		return nil, errors.New("invalid file artifact output")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	var after syscall.Stat_t
	if err != nil || syscall.Fstat(fd, &after) != nil || int64(len(data)) != st.Size ||
		after.Size != st.Size || after.Nlink != 1 || int64(len(data)) > limit {
		return nil, errors.New("file artifact changed during read or exceeds bound")
	}
	if capture {
		if err := f.Chmod(0600); err != nil {
			return nil, errors.New("cannot privatize file artifact")
		}
		if err := f.Sync(); err != nil {
			return nil, errors.New("cannot persist file artifact")
		}
		if err := syscall.Fsync(dirfd); err != nil {
			return nil, errors.New("cannot persist file artifact directory")
		}
	}
	return data, nil
}

func captureFileArtifact(path string, limit int64) (artifactDescriptor, error) {
	data, err := openFileArtifact(path, limit, true)
	if err != nil {
		return artifactDescriptor{}, err
	}
	return artifactDescriptor{SHA256: digest(data), Bytes: int64(len(data))}, nil
}

func readRetainedFileArtifact(dir, id string, a artifactDescriptor) ([]byte, error) {
	if !idRE.MatchString(id) || canonicalDir(dir) != nil || !artifactSHA256RE.MatchString(a.SHA256) {
		return nil, errors.New("invalid retained file artifact identity")
	}
	data, err := openFileArtifact(fileArtifactDir(dir, id), a.Bytes, false)
	if err != nil || int64(len(data)) != a.Bytes || digest(data) != a.SHA256 {
		return nil, errors.New("retained file artifact missing or modified")
	}
	return data, nil
}

func fileArtifactMatchesReport(a artifactDescriptor, raw string) bool {
	var report struct {
		ExitCode     int                 `json:"exit_code"`
		ArgvSHA      string              `json:"argv_sha256"`
		StdoutBytes  int64               `json:"stdout_bytes"`
		StdoutSHA    string              `json:"stdout_sha256"`
		StdoutTail   string              `json:"stdout_tail"`
		FileArtifact *artifactDescriptor `json:"file_artifact"`
	}
	return decodeStrict([]byte(raw), &report) == nil && report.ExitCode == 0 &&
		report.FileArtifact != nil && *report.FileArtifact == a && artifactSHA256RE.MatchString(report.ArgvSHA)
}

func retainFileArtifact(ctx context.Context, dir string, p Policy, t Task, s ExecutionProfile, terminal Terminal) (*artifactDescriptor, error) {
	if ctx.Err() != nil || !allowed(dir, p) || t.artifactIODir != fileArtifactDir(dir, t.ID) ||
		terminal.CommandExit == nil || *terminal.CommandExit != 0 || terminal.artifactFile == nil ||
		terminal.artifactFile.Bytes > s.FileArtifactMaxBytes || !fileArtifactMatchesReport(*terminal.artifactFile, terminal.Result) {
		return nil, errors.New("file artifact retention outside local scope or command evidence")
	}
	if _, err := readRetainedFileArtifact(dir, t.ID, *terminal.artifactFile); err != nil {
		return nil, err
	}
	return terminal.artifactFile, nil
}
