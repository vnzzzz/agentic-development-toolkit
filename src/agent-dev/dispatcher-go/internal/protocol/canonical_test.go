package protocol

import "testing"

func TestDecodeFlat(t *testing.T) {
	got, err := DecodeFlat([]byte(`{"version":2,"prompt":"日本語😀","priority":0}`))
	if err != nil || got["version"] != int64(2) || got["prompt"] != "日本語😀" || got["priority"] != int64(0) {
		t.Fatalf("invalid decode: %v", err)
	}
}

func TestRejectAmbiguousWireObjects(t *testing.T) {
	for _, raw := range []string{`{"x":1,"x":2}`, `{"x":true}`, `{"x":1.0}`, `{"x":{}}`, `{"x":"\ud800"}`, `{"x":1} {}`} {
		if _, err := DecodeFlat([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
