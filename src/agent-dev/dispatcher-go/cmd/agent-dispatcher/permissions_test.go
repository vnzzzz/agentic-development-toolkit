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
		{"no metadata", `{"contents":"write","pull_requests":"read","issues":"write"}`, "APP_PERMISSION_MISSING_METADATA"},
		{"no issue write", `{"contents":"write","pull_requests":"read","metadata":"read","issues":"read"}`, "APP_PERMISSION_MISSING_ISSUES"},
		{"least privilege", `{"contents":"write","pull_requests":"read","metadata":"read","issues":"write","actions":""}`, ""},
		{"existing PR write", `{"contents":"write","pull_requests":"write","metadata":"read","issues":"write","actions":"write"}`, ""},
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
