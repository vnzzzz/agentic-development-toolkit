package main

import (
	"bytes"
	"testing"
)

func TestRevocationNoticeWriter(t *testing.T) {
	var output bytes.Buffer
	w := &revocationNoticeWriter{out: &output, tail: "\n"}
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
