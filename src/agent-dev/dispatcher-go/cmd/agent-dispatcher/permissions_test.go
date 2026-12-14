package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPublicationPermissions(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"missing contents", `{"issues":"write","pull_requests":"write","metadata":"read","actions":"write"}`, "APP_PERMISSION_MISSING_CONTENTS"},
		{"read only", `{"contents":"read","pull_requests":"read","metadata":"read","issues":"write"}`, "APP_PERMISSION_MISSING_CONTENTS"},
		{"no PR access", `{"contents":"write","metadata":"read","issues":"write"}`, "APP_PERMISSION_MISSING_PULL_REQUESTS"},
		{"no metadata", `{"contents":"write","pull_requests":"read","issues":"write"}`, "APP_PERMISSION_MISSING_METADATA"},
		{"no issue write", `{"contents":"write","pull_requests":"read","metadata":"read","issues":"read"}`, "APP_PERMISSION_MISSING_ISSUES"},
		{"least privilege", `{"contents":"write","pull_requests":"read","metadata":"read","issues":"write","actions":""}`, ""},
		{"unexpected broad permissions", `{"contents":"write","pull_requests":"write","metadata":"read","issues":"write","actions":"write"}`, "APP_PERMISSIONS_UNAVAILABLE"},
		{"invalid", `{"token":"not-a-token"}`, "APP_PERMISSIONS_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePublicationPermissions([]byte(tc.body))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatal("unexpected permission classification", err)
			}
			f := classifyTaskFailure("PR_ADVANCE", err, nil, time.Second)
			if f.Reason != tc.want || !validTaskFailure(Record{State: "ADVANCING", Failure: f}) {
				t.Fatal("invalid durable diagnostic", f)
			}
		})
	}
}

func TestCommentPermissions(t *testing.T) {
	if err := validateCommentPermissions([]byte(`{"contents":"","pull_requests":"","metadata":"read","issues":"write","actions":""}`)); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"metadata":"read","issues":"write","contents":"write"}`,
		`{"metadata":"read","issues":"read"}`,
		`{"metadata":"read","issues":"write","actions":"write"}`,
		`{"metadata":"read","issues":"write","extra":"read"}`,
	} {
		if err := validateCommentPermissions([]byte(body)); err == nil {
			t.Fatal("invalid comment permissions accepted")
		}
	}
}

func TestScopedHelperCompatibility(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"activation", "library", "gh", "git"} {
		path := filepath.Join(dir, name)
		paths = append(paths, path)
		if err := os.WriteFile(path, []byte("#!/bin/bash"+scopedHelperMarker+"exit 0\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyScopedHelperFiles(paths); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("#!/bin/bash\nexit 0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := verifyScopedHelperFiles(paths); err == nil {
			t.Fatal("mixed helper accepted", filepath.Base(path))
		}
		if err := os.WriteFile(path, []byte("#!/bin/bash"+scopedHelperMarker+"exit 0\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
