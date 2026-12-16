package github

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ValidateRecordedCall checks exact native invocation and complete original raw
// response. It does not establish current lifecycle, permission or API atomicity.
func ValidateRecordedCall(receipt value.Map, host, directory, method, path string, body value.Map) (value.Map, error) {
	fail := func() (value.Map, error) {
		return nil, errors.New("native API result is missing, partial, changed or unsupported")
	}
	if !value.Equal(receipt["native_api_version"], 1) || receipt["executable"] != "gh" || receipt["directory"] != directory || receipt["state"] != "terminal" || !value.Equal(receipt["exit_code"], 0) || value.Int(receipt["pid"]) <= 0 || !value.Equal(receipt["pid"], value.Int(receipt["pid"])) {
		return fail()
	}
	var payload []byte
	argv := []string{"api", "--hostname", host, "--method", method, path, "-H", "Accept: application/vnd.github+json"}
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return fail()
		}
		argv = append(argv, "--input", "-")
	}
	if !value.Equal(receipt["argv"], argv) || receipt["request_body_hash"] != value.Hash(payload) {
		return fail()
	}
	known := map[string]bool{}
	for _, key := range []string{"native_api_version", "executable", "argv", "directory", "request_body_hash", "started_at", "ended_at", "state", "pid", "exit_code", "result"} {
		known[key] = true
	}
	for _, field := range []string{"output", "stderr"} {
		for _, suffix := range []string{"", "_base64", "_retained_bytes", "_retained_sha256", "_presentation_replaced", "_presentation_truncated", "_bytes", "_sha256", "_truncated"} {
			known[field+suffix] = true
		}
	}
	for key := range receipt {
		if !known[key] {
			return fail()
		}
	}
	start, err := time.Parse(time.RFC3339Nano, value.String(receipt["started_at"]))
	end, endErr := time.Parse(time.RFC3339Nano, value.String(receipt["ended_at"]))
	if err != nil || endErr != nil || end.Before(start) {
		return fail()
	}
	var result value.Map
	for _, field := range []string{"output", "stderr"} {
		limit := nativeAPIResponseBytes
		if field == "stderr" {
			limit = nativeAPIDisplayBytes
		}
		if len(value.String(receipt[field+"_base64"])) > base64.StdEncoding.EncodedLen(limit) {
			return fail()
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(value.String(receipt[field+"_base64"]))
		if err != nil || receipt[field+"_truncated"] != false || !value.Equal(receipt[field+"_bytes"], len(raw)) || receipt[field+"_sha256"] != value.Hash(raw) {
			return fail()
		}
		expected := value.Map{}
		if retainNativeAPIOutput(expected, field, raw) != nil {
			return fail()
		}
		for key, want := range expected {
			if !value.Equal(receipt[key], want) {
				return fail()
			}
		}
		if field == "output" {
			result, err = value.Object(raw)
			if err != nil || !value.Equal(result, receipt["result"]) {
				return fail()
			}
		}
	}
	return result, nil
}
