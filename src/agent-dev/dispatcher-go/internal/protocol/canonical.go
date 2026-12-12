// Package protocol ports the existing v1 wire digest contract.
// It deliberately handles only flat string/integer objects. The full
// inspector and execution state machine remain to be ported.
package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxObjectBytes = 128000

// DecodeFlat rejects duplicate keys, nested values, floats and ambiguous
// Unicode. Only supported wire fields should be passed to CanonicalDigest.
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
			// different string from Python's ensure_ascii contract.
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

// quoteASCII matches Python json.dumps(..., ensure_ascii=True) for valid
// scalar Unicode strings, including non-BMP characters and DEL.
func quoteASCII(b *strings.Builder, s string) error {
	if !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError) {
		return errors.New("invalid or ambiguous Unicode")
	}
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\b':
			b.WriteString("\\b")
		case '\f':
			b.WriteString("\\f")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		default:
			switch {
			case r >= 0x20 && r < 0x7f:
				b.WriteRune(r)
			case r <= 0xffff:
				fmt.Fprintf(b, "\\u%04x", r)
			default:
				hi, lo := utf16.EncodeRune(r)
				fmt.Fprintf(b, "\\u%04x\\u%04x", hi, lo)
			}
		}
	}
	b.WriteByte('"')
	return nil
}

// CanonicalDigest implements the existing sorted-key, compact ASCII JSON
// contract for flat string/int64 fields. Do not change it to Go's default
// JSON encoding: that would invalidate previously issued Owner approvals.
func CanonicalDigest(fields map[string]any) (string, error) {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := quoteASCII(&b, k); err != nil {
			return "", err
		}
		b.WriteByte(':')
		switch v := fields[k].(type) {
		case string:
			if err := quoteASCII(&b, v); err != nil {
				return "", err
			}
		case int64:
			b.WriteString(strconv.FormatInt(v, 10))
		default:
			return "", errors.New("unsupported canonical field")
		}
	}
	b.WriteByte('}')
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:]), nil
}
