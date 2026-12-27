package tasks

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestProjectExecutionJSONRoundTripPreservesOriginalsAndNativeAllowances(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	ctx := context.Background()
	_, err := s.Start(ctx, c, StartOptions{Run: "original-run", Cycle: "original-cycle", Limits: value.Map{}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	selection := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	intent := value.Map{"selected_test": selection, "input_tree": "exact-tree", "environment_identity": "original-environment", "integer": json.Number("9007199254740993")}
	id, err := s.BeginProjectExecution(ctx, "original-assignment", "selected-operation", intent)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.Map{"selected_test": selection, "exit_status": 0, "process_started": true, "process_joined": true, "output": "original bounded output", "integer": json.Number("9007199254740993")}
	ref, err := s.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, receipt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "results", value.String(ref["file"]))
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The same typed receipt and the decoded JSON form are both idempotent.
	for _, same := range []value.Map{receipt, value.Clone(receipt).(value.Map)} {
		got, err := s.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, same)
		if err != nil || !value.Equal(ref, got) {
			t.Fatal("typed/decoded receipt collision", got, err)
		}
	}
	reopened := &Store{Root: s.Root, Subject: value.Clone(s.Subject).(value.Map)}
	status, err := reopened.ProjectExecutionStatus(ctx, "original-assignment", "selected-operation")
	if err != nil || status["state"] != "terminal" || !value.Equal(status["execution_receipt"], ref) {
		t.Fatal(status, err)
	}
	retained := value.Obj(status["receipt"])
	if value.Obj(retained["selected_test"])["path"] != selection.Path || value.Obj(retained["selected_test"])["name"] != selection.Name || retained["integer"] != json.Number("9007199254740993") {
		t.Fatal("selection or integer identity changed", retained)
	}
	after, err := reopened.Read()
	if err != nil || !value.Equal(before["entries"], after["entries"]) || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("project receipt reset native claims or budgets", after, err)
	}
	bytes, err := os.ReadFile(path)
	if err != nil || string(bytes) != string(original) || value.Hash(bytes) != ref["hash"] {
		t.Fatal("roundtrip replaced original receipt bytes", err)
	}
	if _, err = reopened.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, value.Map{"output": "replacement"}); err == nil {
		t.Fatal("immutable receipt replaced")
	}
}

func TestProjectExecutionDamagedHistoryAndUnknownInspectionDoNotCreate(t *testing.T) {
	t.Parallel()
	for _, bad := range []any{nil, "unknown", []any{}, value.Map{"unknown": nil}} {
		s, _, _ := testStore(t)
		if _, err := s.ProjectExecutionStatus(context.Background(), "unknown-assignment", "unknown-operation"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(s.Manifest()); !os.IsNotExist(err) {
			t.Fatal("unknown inspection created a task manifest", err)
		}
		if err := s.Initialize(context.Background()); err != nil {
			t.Fatal(err)
		}
		m, err := s.Read()
		if err != nil {
			t.Fatal(err)
		}
		m["go_project_executions"] = bad
		if err = storage.Write(s.Manifest(), m); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(s.Manifest())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.BeginProjectExecution(context.Background(), "assignment", "operation", value.Map{"input": "original"}); err == nil {
			t.Fatal("damaged project history was reset", bad)
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || string(before) != string(after) {
			t.Fatal("damaged history rewritten", err)
		}
	}
}

func TestProjectExecutionEncodedBoundsBeforeDurableMutation(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	ctx := context.Background()
	if _, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": strings.Repeat("\x01", projectIntentBytes/6)}); err == nil {
		t.Fatal("encoded intent admitted beyond bound")
	}
	if _, err := os.Stat(s.Manifest()); !os.IsNotExist(err) {
		t.Fatal("rejected admission created manifest", err)
	}
	id, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": "bounded"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, receipt := range []value.Map{nil, {"output": strings.Repeat("\x01", projectReceiptBytes/6)}} {
		if _, err = s.FinishProjectExecution(ctx, "assignment", "operation", id, receipt); err == nil {
			t.Fatal("unreadable encoded receipt written")
		}
		if _, err = os.Stat(filepath.Join(s.Root, "results", "project-"+id+".json")); !os.IsNotExist(err) {
			t.Fatal("oversize artifact created", err)
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || string(before) != string(after) {
			t.Fatal("rejected finish reset original intent", err)
		}
	}
	status, err := s.ProjectExecutionStatus(ctx, "assignment", "operation")
	if err != nil || status["state"] != "uncertain" || value.Int(status["attempts"]) != 1 {
		t.Fatal(status, err)
	}
	if _, err = s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": "new"}); err == nil {
		t.Fatal("oversize finish authorized replay")
	}
}

func TestProjectExecutionByteReceiptAndLegacyPreservation(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	ctx := context.Background()
	id, err := s.BeginProjectExecution(ctx, "byte-assignment", "operation", value.Map{"input": "original"})
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte{0xff, 0xfe}
	ref, err := s.FinishProjectExecution(ctx, "byte-assignment", "operation", id, value.Map{"output": string(raw), "stderr": string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.ProjectExecutionStatus(ctx, "byte-assignment", "operation")
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.Obj(status["receipt"])
	for _, field := range []string{"output", "stderr"} {
		decoded, err := base64.StdEncoding.DecodeString(value.String(receipt[field+"_base64"]))
		if err != nil || !bytes.Equal(decoded, raw) {
			t.Fatal(field, decoded, err)
		}
	}
	original, err := os.ReadFile(filepath.Join(s.Root, "results", value.String(ref["file"])))
	if err != nil {
		t.Fatal(err)
	}
	bad := value.Clone(receipt).(value.Map)
	bad["output_retained_sha256"] = "changed"
	if _, err = s.FinishProjectExecution(ctx, "byte-assignment", "operation", id, bad); err == nil {
		t.Fatal("changed authoritative prefix accepted")
	}
	after, err := os.ReadFile(filepath.Join(s.Root, "results", value.String(ref["file"])))
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("byte artifact replaced", err)
	}
	// A historical text-only artifact is read and finished without adding invented
	// byte evidence or rewriting its original immutable bytes/hash.
	legacyID, err := s.BeginProjectExecution(ctx, "legacy", "operation", value.Map{"input": "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	legacy := value.Map{"output": "historical text", "stderr": ""}
	envelope := value.Map{"version": 1, "assignment": "legacy", "operation": "operation", "id": legacyID, "intent": value.Map{"input": "legacy"}, "receipt": legacy}
	path := filepath.Join(s.Root, "results", "project-"+legacyID+".json")
	if err = storage.Write(path, envelope); err != nil {
		t.Fatal(err)
	}
	previous, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	status, err = s.ProjectExecutionStatus(ctx, "legacy", "operation")
	if err != nil || value.Obj(status["receipt"])["output_base64"] != nil {
		t.Fatal("historical bytes manufactured", status, err)
	}
	if _, err = s.FinishProjectExecution(ctx, "legacy", "operation", legacyID, legacy); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(after, previous) || value.Hash(after) != value.Obj(status["execution_receipt"])["hash"] {
		t.Fatal("legacy artifact rewritten", err)
	}
}

func TestProjectExecutionExpandedByteEvidenceFitsEncodedBounds(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	ctx := context.Background()
	// Conservative expansion: a full raw-argv budget, both retained control-byte
	// streams, and duplicated selected-test identity each expand sixfold in JSON.
	raw := []byte(strings.Repeat("\x01", 64<<10))
	args := []string{string(raw)}
	selection := value.Map{"path": string(raw), "name": "TestSelected"}
	receipt := value.Map{"arguments": args, "selected_test": selection, "selected_tests": []any{selection}}
	for _, field := range []string{"output", "stderr"} {
		if err := RetainProjectOutput(receipt, field, raw); err != nil {
			t.Fatal(err)
		}
	}
	encoded, err := projectExecutionJSON(receipt, projectReceiptBytes)
	if err != nil || len(encoded) <= 2<<20 {
		t.Fatal("added byte representation reserve not exercised", len(encoded), err)
	}
	id, err := s.BeginProjectExecution(ctx, "worst-case", "operation", value.Map{"arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := s.FinishProjectExecution(ctx, "worst-case", "operation", id, receipt)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.ProjectExecutionStatus(ctx, "worst-case", "operation")
	if err != nil || !value.Equal(status["execution_receipt"], ref) {
		t.Fatal(status, err)
	}
	same, err := s.FinishProjectExecution(ctx, "worst-case", "operation", id, value.Obj(status["receipt"]))
	if err != nil || !value.Equal(same, ref) {
		t.Fatal(same, err)
	}
	t.Logf("encoded_receipt=%d envelope_cap=%d", len(encoded), projectExecutionBytes)
}

func TestProjectExecutionRejectsMalformedByteEvidenceWithoutStateRepair(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	ctx := context.Background()
	id, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": "original"})
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.Map{}
	if err = RetainProjectOutput(receipt, "output", []byte{0xff}); err != nil {
		t.Fatal(err)
	}
	for _, encoded := range []any{"!invalid", strings.Repeat("A", base64.StdEncoding.EncodedLen(64<<10)+4), true} {
		bad := value.Clone(receipt).(value.Map)
		bad["output_base64"] = encoded
		if _, err = s.FinishProjectExecution(ctx, "assignment", "operation", id, bad); err == nil {
			t.Fatal("invalid byte encoding created terminal evidence")
		}
		if _, err = os.Stat(filepath.Join(s.Root, "results", "project-"+id+".json")); !os.IsNotExist(err) {
			t.Fatal("rejected bytes wrote artifact", err)
		}
	}
	ref, err := s.FinishProjectExecution(ctx, "assignment", "operation", id, receipt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "results", value.String(ref["file"]))
	artifact, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(artifact["receipt"])["output_retained_bytes"] = 2
	if err = storage.Write(path, artifact); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Update the reference hash too: reader validation must reject contradictory
	// byte metadata itself, without resetting or repairing the damaged history.
	manifest, err := storage.Read(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{"assignment", "operation"})])
	attempt := value.Obj(value.List(row["attempts"])[0])
	value.Obj(attempt["result"])["hash"] = value.Hash(data)
	if err = storage.Write(s.Manifest(), manifest); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProjectExecutionStatus(ctx, "assignment", "operation"); err == nil {
		t.Fatal("contradictory byte evidence recovered as terminal")
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("damaged byte history repaired/reset", err)
	}
}

func TestProjectExecutionSourceEffectsRequireTypedDispositionAndDenyReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, _ := testStore(t)
	hash := value.Hash([]byte("observed tree"))
	intent := value.Map{"version": 1, "kind": "source-effect", "recipe": hash, "before": hash, "index_before": hash, "profile": hash, "action": value.Map{"boundary": "apply", "changes": []any{}, "evidence": hash}}
	id, err := s.BeginProjectExecution(ctx, "assignment", "source-effect", intent)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []any{nil, "unknown", json.Number("0")} {
		receipt := value.Map{"effect_uncertain": bad, "authority_current": true, "before": hash, "after": hash, "index_before": hash, "index_after": hash, "callback_receipt": nil}
		if _, err = s.FinishProjectExecution(ctx, "assignment", "source-effect", id, receipt); err == nil {
			t.Fatal("unknown source disposition accepted", bad)
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || !bytes.Equal(original, after) {
			t.Fatal("invalid disposition rewrote pending history", err)
		}
	}
	contradictory := value.Map{"effect_uncertain": false, "authority_current": false, "before": hash, "after": hash, "index_before": hash, "index_after": hash, "callback_receipt": nil}
	if _, err = s.FinishProjectExecution(ctx, "assignment", "source-effect", id, contradictory); err == nil {
		t.Fatal("unresolved authority became replay-eligible success")
	}
	unchanged, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(original, unchanged) {
		t.Fatal("contradictory authority rewrote pending history", err)
	}
	receipt := value.Map{"effect_uncertain": true, "authority_current": true, "before": hash, "after": hash, "index_before": hash, "index_after": hash, "callback_receipt": nil, "error": "callback result uncertain"}
	if _, err = s.FinishProjectExecution(ctx, "assignment", "source-effect", id, receipt); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginProjectExecution(ctx, "assignment", "source-effect", intent); err == nil {
		t.Fatal("terminal uncertain source effect replayed after same-tree observation")
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("replay denial changed immutable effect history", err)
	}
}

func TestProjectExecutionMalformedEnvelopePreservesDecodeError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, _ := testStore(t)
	id, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"source": "file"})
	if err != nil {
		t.Fatal(err)
	}
	name := "project-" + id + ".json"
	raw := []byte("{")
	if err = storage.Atomic(filepath.Join(s.Root, "results", name), raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ProjectExecutionStatus(ctx, "assignment", "operation"); err == nil || !strings.Contains(err.Error(), "damaged interrupted project receipt") || !strings.Contains(err.Error(), "EOF") {
		t.Fatal(err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := value.MustDigest([]string{"assignment", "operation"})
	row := value.Obj(value.Obj(m["go_project_executions"])[key])
	attempt := value.Obj(value.List(row["attempts"])[0])
	if attempt["state"] != "pending" {
		t.Fatal(attempt)
	}
	attempt["state"] = "terminal"
	attempt["result"] = value.Map{"file": name, "execution_id": id, "hash": value.Hash(raw)}
	if err = s.validateProjectExecutions(m); err == nil || !strings.Contains(err.Error(), "damaged project receipt identity") || !strings.Contains(err.Error(), "EOF") {
		t.Fatal(err)
	}
}
