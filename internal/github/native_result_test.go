package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// A compiled Go test executable supplies offline native gh transport. It never
// authenticates, uses a provider or contacts an external service.
func init() {
	if os.Getenv("DK_INITIAL_GH_FIXTURE") == "1" && filepath.Base(os.Args[0]) == "gh" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(3)
		}
		if err = os.WriteFile(os.Getenv("DK_INITIAL_GH_INPUT"), raw, 0600); err != nil {
			os.Exit(4)
		}
		if response := os.Getenv("DK_INITIAL_GH_RESPONSE"); response != "" {
			data, err := os.ReadFile(response)
			if err != nil {
				os.Exit(5)
			}
			_, _ = os.Stdout.Write(data)
			os.Exit(0)
		}
		fmt.Print(`{"id":91,"number":9,"body":"original"}`)
		os.Exit(0)
	}
}

func TestInitialNativeAPIAdmittedBodyBoundary(t *testing.T) {
	root := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(binary, filepath.Join(root, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DK_INITIAL_GH_FIXTURE", "1")
	t.Setenv("DK_INITIAL_GH_INPUT", filepath.Join(root, "input.json"))
	t.Setenv("DK_INITIAL_GH_RESPONSE", filepath.Join(root, "response.json"))
	for _, scenario := range []string{"ascii", "escaped-and-metadata", "over-bound"} {
		t.Run(scenario, func(t *testing.T) {
			text := strings.Repeat("a", 64<<10)
			if scenario == "escaped-and-metadata" {
				text = strings.Repeat("\x00", 64<<10)
			}
			body := value.Map{"draft": true, "head": "branch", "base": "main", "title": "Title", "body": text}
			response := value.Map{"id": 91, "number": 9, "body": text}
			if scenario == "escaped-and-metadata" {
				response["metadata"] = strings.Repeat("m", 256<<10)
			}
			if scenario == "over-bound" {
				response["metadata"] = strings.Repeat("m", 2<<20)
			}
			raw, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "response.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			var original value.Map
			result, err := (CLI{Host: "github.com", Directory: root}).CallRecorded(context.Background(), "POST", "repos/o/r/pulls", body, func(receipt value.Map) error { original = value.Clone(receipt).(value.Map); return nil })
			if scenario == "over-bound" {
				if err == nil || result != nil || original["output_truncated"] != true {
					t.Fatal("oversized output established original identity", result, err)
				}
				if _, err = ValidateRecordedCall(original, "github.com", root, "POST", "repos/o/r/pulls", body); err == nil {
					t.Fatal("truncated proof accepted")
				}
				return
			}
			if err != nil || !value.Equal(result, response) {
				t.Fatalf("accepted body lost original native result: encoded_response=%d error=%v", len(raw), err)
			}
			if _, err = ValidateRecordedCall(original, "github.com", root, "POST", "repos/o/r/pulls", body); err != nil {
				t.Fatal(err)
			}
			encoded, err := value.Canonical(value.Map{"version": 1, "operation_id": "operation", "request_hash": "request", "result": original, "digest": value.MustDigest(original)})
			if err != nil || len(encoded) > 4<<20 {
				t.Fatal("native result cannot fit publication artifact", len(encoded), err)
			}
			input, err := os.ReadFile(filepath.Join(root, "input.json"))
			wanted, _ := json.Marshal(body)
			if err != nil || string(input) != string(wanted) {
				t.Fatal("native payload changed", err)
			}
		})
	}
}
func TestInitialNativeAPIResultBeforeLostTransportAndStrictProof(t *testing.T) {
	root := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(binary, filepath.Join(root, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DK_INITIAL_GH_FIXTURE", "1")
	t.Setenv("DK_INITIAL_GH_INPUT", filepath.Join(root, "input.json"))
	cli := CLI{Host: "github.com", Directory: root}
	body := value.Map{"draft": true, "head": "branch", "base": "main", "title": "Title", "body": "original"}
	var original value.Map
	result, err := cli.CallRecorded(context.Background(), "POST", "repos/o/r/pulls", body, func(receipt value.Map) error {
		original = value.Clone(receipt).(value.Map)
		return errors.New("transport lost after durable native result")
	})
	if err == nil || value.Obj(result)["number"] == nil || original == nil {
		t.Fatal(result, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "input.json"))
	wanted, _ := json.Marshal(body)
	if err != nil || string(raw) != string(wanted) {
		t.Fatal(string(raw), err)
	}
	observed, err := ValidateRecordedCall(original, "github.com", root, "POST", "repos/o/r/pulls", body)
	if err != nil || !value.Equal(observed, result) {
		t.Fatal(observed, err)
	}
	for _, mutation := range []string{"newer", "partial", "null", "raw", "payload", "route", "result"} {
		t.Run(mutation, func(t *testing.T) {
			receipt := value.Clone(original).(value.Map)
			changed := value.Clone(body).(value.Map)
			switch mutation {
			case "newer":
				receipt["native_api_version"] = 2
			case "partial":
				delete(receipt, "stderr_sha256")
			case "null":
				receipt["result"] = nil
			case "raw":
				receipt["output_base64"] = ""
			case "payload":
				changed["title"] = "changed"
			case "route":
				receipt["argv"] = []any{"api", "other"}
			case "result":
				value.Obj(receipt["result"])["id"] = 92
			}
			if _, err = ValidateRecordedCall(receipt, "github.com", root, "POST", "repos/o/r/pulls", changed); err == nil {
				t.Fatal("changed original native proof accepted", mutation)
			}
		})
	}
	if !strings.Contains(value.String(original["output"]), "original") {
		t.Fatal(original)
	}
}

func TestRecordedNilBodyMatchesNativeInvocation(t *testing.T) {
	root := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(binary, filepath.Join(root, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DK_INITIAL_GH_FIXTURE", "1")
	t.Setenv("DK_INITIAL_GH_INPUT", filepath.Join(root, "input.json"))
	var original value.Map
	result, err := (CLI{Host: "github.com", Directory: root}).CallRecorded(context.Background(), "GET", "repos/o/r/pulls/9", nil, func(receipt value.Map) error {
		original = value.Clone(receipt).(value.Map)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := os.ReadFile(filepath.Join(root, "input.json"))
	if err != nil || len(input) != 0 || original["request_body_hash"] != value.Hash(nil) {
		t.Fatal("nil request sent bytes", original, err)
	}
	if _, err = ValidateRecordedCall(original, "github.com", root, "GET", "repos/o/r/pulls/9", nil); err != nil {
		t.Fatal("producer's nil invocation rejected", err)
	}
	if !value.Equal(original["result"], result) {
		t.Fatal("native result changed")
	}
	for _, mutation := range []string{"stdin-null", "input-flag", "method", "path", "raw", "result", "nonnil-body"} {
		t.Run(mutation, func(t *testing.T) {
			receipt := value.Clone(original).(value.Map)
			var body value.Map
			switch mutation {
			case "stdin-null":
				receipt["request_body_hash"] = value.Hash([]byte("null"))
			case "input-flag":
				receipt["argv"] = append(value.List(receipt["argv"]), "--input", "-")
			case "method":
				args := value.List(receipt["argv"])
				args[4] = "POST"
			case "path":
				args := value.List(receipt["argv"])
				args[5] = "repos/foreign/r/pulls/9"
			case "raw":
				receipt["output_base64"] = ""
			case "result":
				value.Obj(receipt["result"])["id"] = 92
			case "nonnil-body":
				body = value.Map{}
			}
			if _, err := ValidateRecordedCall(receipt, "github.com", root, "GET", "repos/o/r/pulls/9", body); err == nil {
				t.Fatal("mutated proof admitted", mutation)
			}
		})
	}
}
