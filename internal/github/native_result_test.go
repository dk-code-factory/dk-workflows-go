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
		fmt.Print(`{"id":91,"number":9,"body":"original"}`)
		os.Exit(0)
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
