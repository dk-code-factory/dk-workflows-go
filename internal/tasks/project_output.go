package tasks

import (
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const projectOutputBytes = 64 << 10

// RetainProjectOutput records authoritative bytes independently of JSON text.
// The text field is only a bounded display; its changes are explicitly marked.
func RetainProjectOutput(result value.Map, field string, raw []byte) error {
	if result == nil {
		return errors.New("project output requires a result object")
	}
	if field != "output" && field != "stderr" {
		return errors.New("unknown project output stream")
	}
	if len(raw) > projectOutputBytes {
		return errors.New("retained project output exceeds bound")
	}
	text := strings.ToValidUTF8(string(raw), "\ufffd")
	replaced := !utf8.Valid(raw)
	shortened := len(text) > projectOutputBytes
	if shortened {
		end := projectOutputBytes
		for !utf8.ValidString(text[:end]) {
			end--
		}
		text = text[:end]
	}
	result[field] = text
	result[field+"_base64"] = base64.StdEncoding.EncodeToString(raw)
	result[field+"_retained_bytes"] = len(raw)
	result[field+"_retained_sha256"] = value.Hash(raw)
	result[field+"_presentation_replaced"] = replaced
	result[field+"_presentation_truncated"] = shortened
	return nil
}

// Legacy text-only receipts remain historical and byte-for-byte immutable.
// New byte representations are validated, never reconstructed from lossy text.
func projectReceipt(receipt value.Map) (value.Map, error) {
	if receipt == nil {
		return nil, errors.New("project execution receipt must be an object")
	}
	result := value.Map{}
	for key, v := range receipt {
		result[key] = v
	}
	for _, field := range []string{"output", "stderr"} {
		encoded, present := result[field+"_base64"]
		if !present {
			for _, suffix := range []string{"_retained_bytes", "_retained_sha256", "_presentation_replaced", "_presentation_truncated"} {
				if _, exists := result[field+suffix]; exists {
					return nil, errors.New("incomplete project output byte evidence")
				}
			}
			if text, ok := result[field].(string); ok && !utf8.ValidString(text) {
				if err := RetainProjectOutput(result, field, []byte(text)); err != nil {
					return nil, err
				}
			}
			continue
		}
		text, ok := encoded.(string)
		if !ok || len(text) > base64.StdEncoding.EncodedLen(projectOutputBytes) {
			return nil, errors.New("invalid project output byte encoding")
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(text)
		if err != nil || base64.StdEncoding.EncodeToString(raw) != text {
			return nil, errors.New("invalid project output byte encoding")
		}
		expected := value.Map{}
		if err := RetainProjectOutput(expected, field, raw); err != nil {
			return nil, err
		}
		for key, v := range expected {
			if !value.Equal(result[key], v) {
				return nil, errors.New("changed project output byte evidence")
			}
		}
	}
	return result, nil
}
