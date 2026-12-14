package main

import (
	"context"
	"time"
)

// A public repository's successful GET/fetch does not establish write access.
// Verify the effective repository-scoped installation token's permissions,
// not the registration's desired configuration or a user-supplied flag.
type publicationPermissions struct {
	Contents     string `json:"contents"`
	PullRequests string `json:"pull_requests"`
	Metadata     string `json:"metadata"`
	Issues       string `json:"issues"`
	Actions      string `json:"actions"`
}

func validatePublicationPermissions(data []byte) error {
	var p publicationPermissions
	if err := decodeStrict(data, &p); err != nil {
		return advanceFailure("APP_PERMISSIONS_UNAVAILABLE")
	}
	if p.Contents != "write" {
		return advanceFailure("APP_PERMISSION_MISSING_CONTENTS")
	}
	if p.PullRequests != "read" && p.PullRequests != "write" {
		return advanceFailure("APP_PERMISSION_MISSING_PULL_REQUESTS")
	}
	if p.Metadata != "read" {
		return advanceFailure("APP_PERMISSION_MISSING_METADATA")
	}
	if p.Issues != "write" {
		return advanceFailure("APP_PERMISSION_MISSING_ISSUES")
	}
	return nil
}

func verifyPublicationPermissions(ctx context.Context, p Policy) error {
	data, code, err := runCommandExit(ctx, 45*time.Second, 4096, p.Workspace, dispatcherTransportEnv(""), nil,
		"/usr/local/bin/agent-github-auth", "permissions", "dispatcher", "publication-check")
	if err != nil || code != 0 {
		return advanceFailure("APP_PERMISSIONS_UNAVAILABLE")
	}
	return validatePublicationPermissions(data)
}
