// Package protocol decodes flat task objects, rejecting ambiguous JSON.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const maxObjectBytes = 128000

// DecodeFlat rejects duplicate keys, nested values, floats and ambiguous
// Unicode. Callers must validate the supported wire fields.
func DecodeFlat(raw []byte) (map[string]any, error) {
	if len(raw) > maxObjectBytes || !utf8.Valid(raw) {
		return nil, errors.New("invalid object size or encoding")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("object required")
	}
	out := make(map[string]any)
	for d.More() {
		keyToken, err := d.Token()
		key, ok := keyToken.(string)
		if err != nil || !ok || strings.ContainsRune(key, utf8.RuneError) {
			return nil, errors.New("invalid object key")
		}
		if _, exists := out[key]; exists {
			return nil, errors.New("duplicate object key")
		}
		v, err := d.Token()
		if err != nil {
			return nil, errors.New("invalid object value")
		}
		switch v := v.(type) {
		case string:
			// encoding/json replaces malformed UTF-16 surrogates with U+FFFD.
			// Reject replacement characters conservatively rather than hash a
			// different task from the one received.
			if strings.ContainsRune(v, utf8.RuneError) {
				return nil, errors.New("ambiguous Unicode")
			}
			out[key] = v
		case json.Number:
			n, err := v.Int64()
			if err != nil {
				return nil, errors.New("integer required")
			}
			out[key] = n
		default:
			return nil, errors.New("unsupported object value")
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("invalid object ending")
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON data")
	}
	return out, nil
}

