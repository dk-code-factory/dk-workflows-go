package policies

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionAnswerEncodedBoundaryAndInterruptedOriginals(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct{ name, text string }{
		{"unicode", strings.Repeat("é", 2048)},
		{"supplementary", strings.Repeat("🌱", 1024)},
		{"escaped", strings.Repeat("\\\"", 2048)},
		{"control", strings.Repeat("\x01", 4096)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, w, p, c, action, q := reportActionFixture(t)
			answer := Answer{Question: q.ID, Governing: q.Governing, Statement: sample.text, Interpretation: sample.text, Source: value.Hash([]byte(sample.text)), Permit: true}
			oversized := answer
			oversized.Statement += "x"
			if err := AnswerQuestion(ctx, w, r, oversized); err == nil {
				t.Fatal("oversized source accepted")
			}
			if _, err := os.Stat(answerPath(w, q)); !os.IsNotExist(err) {
				t.Fatal("invalid answer left an immutable unreadable artifact", err)
			}
			if _, err := retainAnswer(w, q, answer); err != nil {
				t.Fatal("permitted encoded boundary could not persist", err)
			}
			original, err := os.ReadFile(answerPath(w, q))
			if err != nil || len(original) > MaxAnswerBytes {
				t.Fatal("original does not fit its own reader", len(original), err)
			}
			if len(original) <= 16<<10 {
				t.Fatal("fixture did not cross the previous encoded reader bound", len(original))
			}
			reopened := &tasks.Workflow{Root: w.Root}
			if err := CheckAction(ctx, reopened, p, r, c, action); err == nil {
				t.Fatal("uncommitted original granted permission")
			}
			if err = AnswerQuestion(ctx, reopened, r, answer); err != nil {
				t.Fatal("same explicit answer could not reconcile interrupted original", err)
			}
			state, err := Read(ctx, reopened)
			if err != nil || state.Questions[q.ID].Answer.Statement != sample.text || state.Questions[q.ID].Answer.Source != answer.Source {
				t.Fatal("exact original UTF-8 source changed across restart", state, err)
			}
			if err = CheckAction(ctx, reopened, p, r, c, action); err != nil {
				t.Fatal("consumer could not read permitted original", err)
			}
			if err = AnswerQuestion(ctx, reopened, r, answer); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(answerPath(w, q))
			if string(after) != string(original) {
				t.Fatal("same answer replaced original encoding")
			}
		})
	}
}

func TestDecisionAnswerInvalidEncodingAndOversizedOriginalFailClosed(t *testing.T) {
	t.Parallel()
	r, w, p, c, action, q := reportActionFixture(t)
	bad := Answer{Question: q.ID, Governing: q.Governing, Statement: string([]byte{0xff}), Interpretation: string([]byte{0xff}), Permit: true}
	if err := AnswerQuestion(context.Background(), w, r, bad); err == nil {
		t.Fatal("invalid UTF-8 acquired an original after lossy JSON encoding")
	}
	if _, err := os.Stat(answerPath(w, q)); !os.IsNotExist(err) {
		t.Fatal("invalid input persisted an original", err)
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}
	if err := AnswerQuestion(context.Background(), w, r, answer); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(answerPath(w, q), []byte(strings.Repeat("x", MaxAnswerBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(context.Background(), w); err == nil {
		t.Fatal("oversized damaged original accepted on restart")
	}
	if err := CheckAction(context.Background(), w, p, r, c, action); err == nil {
		t.Fatal("consumer bypassed oversized original")
	}
	if err := AnswerQuestion(context.Background(), w, r, answer); err == nil {
		t.Fatal("same answer rewrote damaged original")
	}
}
