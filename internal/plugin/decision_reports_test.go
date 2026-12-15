package plugin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionAnswerOwnerLockAndUnavailableOriginalReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, id, control := policyStatusFixture(t)
	state, err := policies.Read(ctx, control)
	if err != nil {
		t.Fatal(err)
	}
	var q policies.Question
	for _, q = range state.Questions {
	}
	before, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
	unlock, err := storage.TryLockExisting(filepath.Join(control.Root, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		unlock()
		t.Fatal("concurrent workflow ownership accepted answer")
	}
	unlock()
	after, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
	if string(before) != string(after) {
		t.Fatal("rejected concurrent answer rewrote original history")
	}
	if err = os.Remove(filepath.Join(control.Root, "decision-answers", q.ID+".json")); err != nil {
		t.Fatal(err)
	}
	status, err := m.StatusContext(ctx, id)
	if err != nil || len(value.List(status["decision_reports"])) != 1 {
		t.Fatal("known scope/original loss hid report", status, err)
	}
	report := value.Obj(value.List(status["decision_reports"])[0])
	if report["state"] != "evidence-unavailable" || report["evidence_error"] == "" || report["question"] != q.ID || report["answer_original"] != q.AnswerOriginal {
		t.Fatal("missing original was presented as actionable answer", report)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		t.Fatal("same answer silently recreated a lost original")
	}
	resumed, err := m.Resume(ctx, id, tasks.Continuation{})
	if err != nil || len(value.List(resumed["decision_reports"])) != 1 {
		t.Fatal("resume lost retained unavailable scope", resumed, err)
	}
	result := waitTerminal(t, m, id)
	if result["state"] != "blocked" || value.Obj(value.List(result["decision_reports"])[0])["question"] != q.ID {
		t.Fatal("missing original authorized or duplicated clarification", result)
	}
	if _, err = m.CancelContext(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		t.Fatal("answer repaired original or cleared cancellation")
	}
	status, err = m.StatusContext(ctx, id)
	if err != nil || status["state"] != "canceled" {
		t.Fatal("answer cleared explicit whole-workflow stop", status, err)
	}
}
