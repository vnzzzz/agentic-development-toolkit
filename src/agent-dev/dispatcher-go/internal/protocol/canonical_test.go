package protocol

import (
	"strings"
	"testing"
)

func digest(t *testing.T, raw, want string) {
	t.Helper()
	fields, err := DecodeFlat([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got, err := CanonicalDigest(fields)
	if err != nil || got != want {
		t.Fatalf("digest = %s, err = %v, want %s", got, err, want)
	}
}

func TestLiveGoalTaskAndApproval(t *testing.T) {
	// Public Toolkit #50 comment 7643759582 and verified result 7643823653.
	digest(t, `{"version":1,"task_id":"6b90c027-ea3c-4b82-96d7-121220260002","repo":"vnzzzz/agentic-development-toolkit","issue":50,"base_sha":"cfde36aa695776efe795a7e3bc2b40c204090267","agent":"claude","profile":"goal-readonly","expires_at":"2026-12-13T15:00:00Z","timeout_seconds":120,"prompt":"Read only README.md in this repository. Report its first heading and the repository's purpose in one sentence, then finish. Do not read any other files, modify files, run shell commands, or include credentials or private data. The final answer must contain only the public README heading and purpose."}`, "828006e61679af01f72c2c04ad460406872dfe63b67ad4e0156e52dd908d2c3b")
	digest(t, `{"version":1,"queue_repo":"vnzzzz/agentic-development-toolkit","queue_issue":50,"comment_id":7643759582,"author_id":26959578,"created_at":"2026-12-12T03:48:39Z","task_sha256":"828006e61679af01f72c2c04ad460406872dfe63b67ad4e0156e52dd908d2c3b"}`, "90f2af7c901b85d5010281ddcc31c2896e79a9cb0f08ecb9c604ea3dc35a8ce8")
}

func TestASCIIQuoting(t *testing.T) {
	var b strings.Builder
	if err := quoteASCII(&b, "日本語😀 <>&\x7f\n\u2028"); err != nil {
		t.Fatal(err)
	}
	want := `"\u65e5\u672c\u8a9e\ud83d\ude00 <>&\u007f\n\u2028"`
	if b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
}

func TestRejectAmbiguousWireObjects(t *testing.T) {
	for _, raw := range []string{`{"x":1,"x":2}`, `{"x":true}`, `{"x":1.0}`, `{"x":{}}`, `{"x":"\ud800"}`, `{"x":1} {}`} {
		if _, err := DecodeFlat([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
