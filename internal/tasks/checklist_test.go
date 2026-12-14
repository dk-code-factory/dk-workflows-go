package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func checklistReport(complete bool) value.Map {
	items := []any{}
	for _, raw := range value.List(CompletionChecklist()["items"]) {
		item := value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"assigned source"}}
		if !complete {
			item = value.Map{"id": value.Obj(raw)["id"], "status": "unfinished", "reason": "required evidence unavailable"}
		}
		items = append(items, item)
	}
	return value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}, "checklist": items}
}
func pendingCompletion(t *testing.T) (*Store, Capture) {
	t.Helper()
	s, _, c := testStore(t)
	c.Checklist = CompletionChecklist()
	started, err := s.Start(context.Background(), c, StartOptions{Run: "run", Cycle: "cycle"})
	if err != nil {
		t.Fatal(err)
	}
	report := value.Map{"complete": true, "findings": []any{}}
	raw, _ := value.Canonical(report)
	done, err := s.Finish(context.Background(), c, value.String(value.Obj(started["claim"])["id"]), raw, report, "complete")
	if err != nil || done["status"] != "acceptance_pending" {
		t.Fatal(done, err)
	}
	return s, c
}
func TestCompletionExhaustionPreservesPrimaryAndBudgets(t *testing.T) {
	s, c := pendingCompletion(t)
	before, _ := s.Read()
	original := value.Clone(value.Obj(value.Obj(before["entries"])[c.Key])["result"])
	for n := 0; n < 3; n++ {
		state, err := s.BeginCompletion(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		report := checklistReport(false)
		raw, _ := value.Canonical(report)
		receipt := value.Map{"taskId": ID(), "text": string(raw), "cost": value.Map{"status": "completed"}}
		accepted, err := s.FinishCompletion(context.Background(), c, value.String(state["round"]), raw, report, receipt)
		if err != nil || accepted {
			t.Fatal(accepted, err)
		}
	}
	reopened := &Store{Root: s.Root, Subject: s.Subject}
	state, err := reopened.Completion(c.Key)
	if err != nil || state["outcome"] != "failed" || len(value.List(state["checks"])) != 3 {
		t.Fatal(state, err)
	}
	if _, err = reopened.BeginCompletion(context.Background(), c); err == nil {
		t.Fatal("renewed check allowance")
	}
	if err = reopened.ValidateOriginal(c.Key, value.Obj(original), value.MustDigest(c.Checklist)); err == nil {
		t.Fatal("exhausted mandatory checks established success")
	}
	after, _ := s.Read()
	entry := value.Obj(value.Obj(after["entries"])[c.Key])
	if !value.Equal(before["runs"], after["runs"]) || !value.Equal(original, entry["result"]) || !value.Equal(value.Obj(value.Obj(before["entries"])[c.Key])["attempts"], entry["attempts"]) {
		t.Fatal("reset native originals/history/budgets")
	}
}
func TestCompletionUnsupportedOrDamagedStateBlocksRecovery(t *testing.T) {
	for _, mode := range []string{"schema", "result", "contract", "allowance", "disposition", "native attempt"} {
		t.Run(mode, func(t *testing.T) {
			s, c := pendingCompletion(t)
			m, _ := s.Read()
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			state := value.Obj(entry["go_completion"])
			switch mode {
			case "schema":
				state["schema"] = 99
			case "result":
				state["primary"] = "wrong"
			case "contract":
				delete(value.Obj(state["contract"]), "items")
			case "allowance":
				state["checks"] = nil
			case "disposition":
				state["outcome"] = "unsupported"
			case "native attempt":
				value.Obj(value.List(entry["attempts"])[0])["status"] = "unsupported"
			}
			if err := storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(s.Manifest())
			if _, err := s.Start(context.Background(), c, StartOptions{Run: "run", Cycle: "cycle", Retry: true}); err == nil {
				t.Fatal("damaged state admitted")
			}
			after, _ := os.ReadFile(s.Manifest())
			if string(before) != string(after) {
				t.Fatal("damaged state rewritten")
			}
		})
	}
}
func TestCompletionRejectsInvalidReceiptAndChangedInputs(t *testing.T) {
	s, c := pendingCompletion(t)
	round, err := s.BeginCompletion(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	raw, _ := value.Canonical(report)
	for _, receipt := range []value.Map{nil, {"taskId": ID(), "text": string(raw), "cost": value.Map{"status": "failed"}}, {"taskId": ID(), "text": "different", "cost": value.Map{"status": "completed"}}} {
		if accepted, err := s.FinishCompletion(context.Background(), c, value.String(round["round"]), raw, report, receipt); err == nil || accepted {
			t.Fatal("invalid receipt accepted")
		}
	}
	changed := c
	changed.Fingerprint = "changed"
	receipt := value.Map{"taskId": ID(), "text": string(raw), "cost": value.Map{"status": "completed"}}
	if accepted, err := s.FinishCompletion(context.Background(), changed, value.String(round["round"]), raw, report, receipt); err == nil || accepted {
		t.Fatal("stale check accepted")
	}
	state, err := s.Completion(c.Key)
	if err != nil || state["outcome"] != "running" || len(value.List(state["checks"])) != 0 {
		t.Fatal("lost uncertain round", state, err)
	}
}
func TestCompletionContractRefreshDoesNotRepeatPrimary(t *testing.T) {
	s, _, c := testStore(t)
	c.Checklist = CompletionChecklist()
	started, _ := s.Start(context.Background(), c, StartOptions{})
	report := checklistReport(true)
	raw, _ := value.Canonical(report)
	_, err := s.Finish(context.Background(), c, value.String(value.Obj(started["claim"])["id"]), raw, report, "complete")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := s.Read()
	changed := c
	changed.Checklist = value.Clone(c.Checklist).(value.Map)
	changed.Checklist["items"] = append(value.List(changed.Checklist["items"]), value.Map{"id": "invariant", "text": "Verify a new required invariant"})
	result, err := s.Start(context.Background(), changed, StartOptions{})
	if err != nil || result["action"] != "recheck" {
		t.Fatal(result, err)
	}
	after, _ := s.Read()
	if !value.Equal(value.Obj(value.Obj(before["entries"])[c.Key])["result"], value.Obj(value.Obj(after["entries"])[c.Key])["result"]) {
		t.Fatal("replaced immutable primary")
	}
	// Artifact corruption must remain a blocker even when its outer schema is valid.
	entry := value.Obj(value.Obj(after["entries"])[c.Key])
	path := filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if err := storage.Atomic(path, []byte(`{"contract":2}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(context.Background(), changed, StartOptions{}); err == nil {
		t.Fatal("corrupted original reused")
	}
}
