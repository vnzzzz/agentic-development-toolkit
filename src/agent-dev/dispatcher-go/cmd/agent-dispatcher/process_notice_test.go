package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRevocationNoticeWriter(t *testing.T) {
	var output bytes.Buffer
	stats := &transportStats{}
	w := &revocationNoticeWriter{out: &output, onNotice: stats.recordRevocation, tail: "\n"}
	for _, part := range []string{
		"synthetic private stderr\nAGENT_GITHUB_TOKEN_",
		"REVOCATION_UNCONFIRMED\nprivate trailing text\n",
		revocationNotice + "\n",
	} {
		n, err := w.Write([]byte(part))
		if err != nil || n != len(part) {
			t.Fatal("incomplete stderr consumption")
		}
	}
	if output.String() != revocationNotice+"\n" {
		t.Fatal("expected exactly one fixed notice")
	}
	summary := stats.snapshot()
	if summary.RevokeUnconfirmed != 1 || summary.Attempts != 0 || summary.Failures != 0 || !validTransportSummary(summary) {
		t.Fatal("advisory must be separate from operation outcomes")
	}
}

func TestRevocationNoticeWriterIgnoresNonNotice(t *testing.T) {
	var output bytes.Buffer
	w := &revocationNoticeWriter{out: &output, tail: "\n"}
	_, _ = w.Write([]byte("prefix " + revocationNotice + "\n"))
	_, _ = w.Write([]byte(revocationNotice + " suffix\n"))
	if output.Len() != 0 {
		t.Fatal("unexpected notice")
	}
}

func TestDispatcherTransportEnv(t *testing.T) {
	t.Setenv("AGENT_GITHUB_TOKEN_PURPOSE", "untrusted")
	t.Setenv("GIT_TRACE_CURL", "/fixture/trace")
	t.Setenv("GH_DEBUG", "api")
	t.Setenv("BASH_ENV", "/fixture/bash-env")
	t.Setenv("GIT_TRACE2_EVENT", "/fixture/event")
	t.Setenv("HTTPS_PROXY", "http://example.invalid")
	env := strings.Join(dispatcherTransportEnv("api-read"), "\n")
	for _, bad := range []string{"untrusted", "/fixture/", "GH_DEBUG="} {
		if strings.Contains(env, bad) {
			t.Fatal("unsafe inherited transport setting")
		}
	}
	for _, expected := range []string{"AGENT_GITHUB_TOKEN_PURPOSE=api-read", "GIT_TRACE2_EVENT=0", "HTTPS_PROXY=http://example.invalid"} {
		if !strings.Contains(env, expected) {
			t.Fatal("missing expected transport setting")
		}
	}
}
