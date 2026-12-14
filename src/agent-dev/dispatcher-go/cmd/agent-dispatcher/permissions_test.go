package main

import (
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
		{"PR read only", `{"contents":"write","pull_requests":"read","metadata":"read","issues":"write"}`, "APP_PERMISSION_MISSING_PULL_REQUESTS"},
		{"no metadata", `{"contents":"write","pull_requests":"write","issues":"write"}`, "APP_PERMISSION_MISSING_METADATA"},
		{"no issue write", `{"contents":"write","pull_requests":"write","metadata":"read","issues":"read"}`, "APP_PERMISSION_MISSING_ISSUES"},
		{"least privilege", `{"contents":"write","pull_requests":"write","metadata":"read","issues":"write","actions":""}`, ""},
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
	if err := validateCommentPermissions([]byte(`{"contents":"","pull_requests":"write","metadata":"read","issues":"write","actions":""}`)); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"metadata":"read","issues":"write"}`,
		`{"metadata":"read","issues":"write","pull_requests":"read"}`,
		`{"metadata":"read","issues":"write","pull_requests":"write","contents":"write"}`,
		`{"metadata":"read","issues":"read","pull_requests":"write"}`,
		`{"metadata":"read","issues":"write","pull_requests":"write","actions":"write"}`,
		`{"metadata":"read","issues":"write","pull_requests":"write","extra":"read"}`,
	} {
		if err := validateCommentPermissions([]byte(body)); err == nil {
			t.Fatal("invalid comment permissions accepted")
		}
	}
}
