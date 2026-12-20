package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTypedKnowledgeCLIAdmissionFreshReadsAndHistory(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	input := filepath.Join(t.TempDir(), "input.json")
	call := func(sub string, m value.Map) (value.Map, error) {
		t.Helper()
		if err := storage.Write(input, m); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		err := command(context.Background(), []string{"decisions", sub, "--repository", "github.com/o/r", "--directory", directory, "--input", input}, &out, &diag, loc)
		if err != nil {
			return nil, err
		}
		result, err := value.Object(out.Bytes())
		return result, err
	}
	captured, err := call("capture", value.Map{"source": decisions.Source{ID: "proof", Kind: "comment", Author: "fixture:observer", CheckedAt: "2026-12-11T12:00:00Z"}, "content": "Observed Linux validation profile"})
	if err != nil {
		t.Fatal(err)
	}
	src := value.Obj(captured["source"])
	k := decisions.Knowledge{ID: "linux", Revision: 1, Kind: "validation-profile", Summary: "Observed profile, no execution permission", Scope: decisions.Scope{Statement: "Source", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "directory", Path: "src"}}}}}, Sources: []string{"proof"}, Freshness: decisions.KnowledgeFreshness{ObservedAt: "2026-12-11T12:00:00Z", ValidUntil: "2099-01-01T00:00:00Z", Basis: "Explicit bounded observation"}, Validation: &decisions.ValidationKnowledge{Profile: "linux", ProfileDigest: value.String(src["sha256"]), BroadLocation: "ci", Checks: []string{"linux-race"}}}
	first, err := call("knowledge-record", value.Map{"knowledge": k})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = call("knowledge-record", value.Map{"knowledge": k}); err == nil {
		t.Fatal("CLI overwrote immutable revision")
	}
	search, err := call("knowledge-search", value.Map{"paths": []string{"src/a.go"}})
	if err != nil || len(value.List(search["matches"])) != 1 {
		t.Fatal(search, err)
	}
	resolved, err := call("knowledge-resolve", value.Map{"paths": []string{"src/a.go"}})
	if err != nil || len(value.List(resolved["entries"])) != 1 || !strings.Contains(value.String(resolved["authority"]), "evidence only") {
		t.Fatal(resolved, err)
	}
	k.Revision++
	k.Validation.Checks = []string{"linux-race", "linux-arm"}
	if _, err = call("knowledge-record", value.Map{"knowledge": k}); err != nil {
		t.Fatal(err)
	}
	historical, err := call("knowledge-get", value.Map{"id": k.ID, "snapshot": first["snapshot"]})
	if err != nil || value.Int(historical["revision"]) != 1 {
		t.Fatal(historical, err)
	}
	data, err := base64.StdEncoding.DecodeString(value.String(historical["data"]))
	if err != nil {
		t.Fatal(err)
	}
	var old decisions.Knowledge
	if err = json.Unmarshal(data, &old); err != nil || len(old.Validation.Checks) != 1 {
		t.Fatal(old, err)
	}
	raw, _ := value.Canonical(k)
	m, _ := value.Object(raw)
	m["revision"] = 3
	m["permission"] = "publish"
	if _, err = call("knowledge-record", value.Map{"knowledge": m}); err == nil {
		t.Fatal("CLI silently discarded unknown knowledge fields")
	}
	m["kind"] = "future-v2"
	delete(m, "permission")
	if _, err = call("knowledge-record", value.Map{"knowledge": m}); err == nil {
		t.Fatal("CLI admitted unknown knowledge type")
	}
	// Failed admission preserves original knowledge and does not create a decision.
	s, err := decisions.New(loc, "github.com/o/r", directory)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Read("")
	if err != nil || len(c.Knowledge[k.ID]) != 2 || len(c.Decisions) != 0 {
		t.Fatal(c, err)
	}
}

func TestDocumentationProofCLIReportsOnlyHistoricalScopedEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const repository, pr = "github.com/o/r", "https://github.com/o/r/pull/7"
	const body = "Example API v2 retained reference"
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	s, err := decisions.New(loc, repository, directory)
	if err != nil {
		t.Fatal(err)
	}
	ref := decisions.DocumentationReference{
		DocumentationKnowledge: decisions.DocumentationKnowledge{URL: "https://docs.example.net/v2/api", Version: "v2", ContentDigest: value.Hash([]byte(body))},
		Product:                "example", VersionBasis: "exact version path segment", Source: value.Hash([]byte("registered source")), Repository: repository, PR: pr,
	}
	const capturedAt = "2026-12-11T12:00:00Z"
	if err := s.RetainDocumentation(ctx, decisions.DocumentationCapture{Reference: ref, ObservedAt: capturedAt, Text: body}); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "proof.json")
	if err := storage.Write(input, value.Map{"id": ref.ID(), "offset": 8}); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"decisions", "documentation-proof", "--repository", repository, "--directory", directory, "--input", input}
	if err := command(ctx, args, &out, &diag, loc); err == nil {
		t.Fatal("CLI disclosed a PR-scoped proof without the assigned PR")
	}
	if err := command(ctx, append(args, "--pr", pr+"/"), &out, &diag, loc); err != nil {
		t.Fatal(err)
	}
	page, err := value.Object(out.Bytes())
	data, decodeErr := base64.StdEncoding.DecodeString(value.String(page["data"]))
	if err != nil || decodeErr != nil || string(data) != body[8:] || page["status"] != "historical" ||
		page["observed_at"] != capturedAt || page["proof"] != ref.ID() || page["text"] != nil {
		t.Fatal(page, err, decodeErr)
	}
}
