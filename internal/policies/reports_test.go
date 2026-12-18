package policies

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func reportActionFixture(t *testing.T) (Resolver, *tasks.Workflow, *Profile, Context, Action, Question) {
	t.Helper()
	r, w := fixture(t)
	r.Directory = t.TempDir()
	if err := os.WriteFile(filepath.Join(r.Directory, "protected"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	policy := Policy{ID: "security", Instruction: "Ask before changing authentication behavior", Source: Source{Kind: "request", Quote: "Ask before changing authentication behavior"}, Scope: Scope{Paths: []decisions.Selector{{Kind: "file", Path: "protected"}}}, Interpretation: "structured"}
	p := admit(t, r, w, policy)
	var err error
	r, err = r.PinResources(context.Background(), w, p)
	if err != nil {
		t.Fatal(err)
	}
	c := Context{Task: "run/0", Evidence: value.Hash([]byte("selected original semantic inputs"))}
	a := Action{Boundary: "apply", Evidence: value.Hash([]byte("effect")), Changes: []Change{{Path: "protected", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}}
	if err := CheckAction(context.Background(), w, p, r, c, a); err == nil {
		t.Fatal("silence granted permission")
	}
	s, err := Read(context.Background(), w)
	if err != nil || len(s.Questions) != 1 {
		t.Fatal(s, err)
	}
	for _, q := range s.Questions {
		return r, w, p, c, a, q
	}
	panic("no question")
}

func TestDecisionReportsStableScopeAndOriginalAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, w, p, c, a, q := reportActionFixture(t)
	s, _ := Read(ctx, w)
	original := s.Reports()
	if len(original) != 1 || original[0].Question != q.ID || original[0].Rule.Policy.Source.Quote != p.Bindings[0].Policy.Source.Quote || original[0].Consequences == "" || len(original[0].Options) < 2 || !value.Equal(original[0].Scope.Effects, a.Changes) {
		t.Fatal(original)
	}
	for range []int{0, 1, 2} {
		reopened := &tasks.Workflow{Root: w.Root}
		if err := CheckAction(ctx, reopened, p, r, c, a); err == nil {
			t.Fatal("elapsed status/resume authorized an action")
		}
		s, err := Read(ctx, reopened)
		if err != nil || !value.Equal(s.Reports(), original) {
			t.Fatal("question/report duplicated or changed across sessions", s, err)
		}
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "I permit this exact protected-file change only.", Interpretation: "permit this exact protected-file change only", Permit: true}
	if err := AnswerQuestion(ctx, w, r, answer); err != nil {
		t.Fatal(err)
	}
	s, err := Read(ctx, w)
	if err != nil || s.Reports()[0].State != "answered" || s.Questions[q.ID].AnswerOriginal == "" {
		t.Fatal(s, err)
	}
	originalBytes, err := os.ReadFile(answerPath(w, q))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckAction(ctx, w, p, r, c, a); err != nil {
		t.Fatal("exact explicit permit unavailable", err)
	}
	broader := a
	broader.Changes = append(append([]Change{}, a.Changes...), Change{Path: "other", Kind: "add", After: value.Hash([]byte("other")), AfterMode: 0600})
	changed := a
	changed.Changes = append([]Change{}, a.Changes...)
	changed.Changes[0].After = value.Hash([]byte("different"))
	for _, other := range []Action{broader, changed, {Boundary: "ready", Evidence: a.Evidence, Changes: a.Changes}} {
		if err := CheckAction(ctx, w, p, r, c, other); err == nil {
			t.Fatal("answer expanded beyond exact effects/boundary", other)
		}
	}
	other := c
	other.Evidence = value.Hash([]byte("changed selected decision/knowledge"))
	if err := CheckAction(ctx, w, p, r, other, a); err == nil {
		t.Fatal("changed consumed evidence reused answer")
	}
	unrelated := Action{Boundary: "apply", Evidence: a.Evidence, Changes: []Change{{Path: "docs", Kind: "add", After: value.Hash([]byte("docs")), AfterMode: 0600}}}
	if err := CheckAction(ctx, w, p, r, c, unrelated); err != nil {
		t.Fatal("unrelated work blocked", err)
	}
	after, _ := os.ReadFile(answerPath(w, q))
	if string(after) != string(originalBytes) {
		t.Fatal("new obligations overwrote original user answer")
	}
}

func concurrentAnswers(t *testing.T, ctx context.Context, cancel context.CancelFunc, r Resolver, w *tasks.Workflow, answer Answer) func() []error {
	t.Helper()
	var group sync.WaitGroup
	results := make(chan error, 8)
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() { defer group.Done(); results <- AnswerQuestion(ctx, &tasks.Workflow{Root: w.Root}, r, answer) }()
	}
	go func() { group.Wait(); close(done) }()
	join := func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("answer workers did not join after cancellation")
		}
	}
	t.Cleanup(func() { cancel(); join() })
	return func() []error {
		select {
		case <-ctx.Done():
			cancel()
		case <-done:
		}
		join()
		answers := make([]error, 0, 8)
		for i := 0; i < 8; i++ {
			answers = append(answers, <-results)
		}
		return answers
	}
}

// Successful concurrent transactions can queue behind other race-enabled
// fixtures on CI. Cancellation and worker cleanup have their own shorter bounds.
const concurrentPolicyFixtureTimeout = 10 * time.Second

func TestDecisionAnswerConcurrentOriginalsAndCorruption(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, q := reportActionFixture(t)
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit precisely these bytes", Interpretation: "Permit precisely these bytes", Permit: true}
	ctx, cancel := context.WithTimeout(context.Background(), concurrentPolicyFixtureTimeout)
	defer cancel()
	for _, err := range concurrentAnswers(t, ctx, cancel, r, w, answer)() {
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(answerPath(w, q)))
	if err != nil || len(entries) != 1 {
		t.Fatal("concurrent answer duplicated originals", entries, err)
	}
	control, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
	if err = os.WriteFile(answerPath(w, q), []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Read(ctx, w); err == nil {
		t.Fatal("damaged/newer answer original accepted")
	}
	if err = CheckAction(ctx, w, p, r, c, a); err == nil {
		t.Fatal("action skipped original answer validation")
	}
	unrelated := Action{Boundary: "apply", Evidence: a.Evidence, Changes: []Change{{Path: "docs", Kind: "add", After: value.Hash([]byte("docs")), AfterMode: 0600}}}
	if err = CheckAction(ctx, w, p, r, c, unrelated); err != nil {
		t.Fatal("known disjoint damaged answer became a whole-workflow stop", err)
	}
	if err = AnswerQuestion(ctx, w, r, answer); err == nil {
		t.Fatal("answer retry repaired damaged original implicitly")
	}
	after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
	if string(after) != string(control) {
		t.Fatal("corrupt answer reset questions, tasks or budgets")
	}
}

func TestDecisionAnswerConcurrentContentionCancellationJoins(t *testing.T) {
	t.Parallel()
	r, w, _, _, _, q := reportActionFixture(t)
	unlock, err := storage.TryLockExisting(filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	before, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}
	for _, err := range concurrentAnswers(t, ctx, cancel, r, w, answer)() {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("contended answer did not honor its local cancellation bound", err)
		}
	}
	after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
	if string(before) != string(after) {
		t.Fatal("cancelled contention changed history or allowances")
	}
	if _, err := os.Stat(answerPath(w, q)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled workers persisted an original", err)
	}
}

func TestDecisionAnswerRejectsChangedCurrentSourceAndRetainsQuestion(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"bytes", "mode", "missing", "alias"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			r, w, _, _, _, q := reportActionFixture(t)
			before, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			path := filepath.Join(r.Directory, "protected")
			var err error
			switch change {
			case "bytes":
				err = os.WriteFile(path, []byte("changed"), 0600)
			case "mode":
				err = os.Chmod(path, 0644)
			case "missing":
				err = os.Remove(path)
			case "alias":
				if err = os.Rename(path, filepath.Join(r.Directory, "other")); err == nil {
					err = os.Symlink("other", path)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = AnswerQuestion(context.Background(), w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err == nil {
				t.Fatal("stale source accepted before answer", change)
			}
			after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			if string(before) != string(after) {
				t.Fatal("stale answer erased question/history")
			}
		})
	}
}

func TestDecisionAnswerInterruptedOriginalRequiresSameExplicitAnswer(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, q := reportActionFixture(t)
	ctx := context.Background()
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit this exact action", Interpretation: "Permit this exact action", Permit: true}
	answer.Source = value.Hash([]byte(answer.Statement))
	// Simulate interruption after immutable original persistence and before the
	// accepted control reference. Its presence alone cannot grant permission.
	if _, err := retainAnswer(w, q, answer); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(answerPath(w, q))
	if err := CheckAction(ctx, &tasks.Workflow{Root: w.Root}, p, r, c, a); err == nil {
		t.Fatal("uncommitted original authorized work")
	}
	other := answer
	other.Statement, other.Interpretation, other.Source = "Another answer", "Another answer", ""
	if err := AnswerQuestion(ctx, w, r, other); err == nil {
		t.Fatal("interrupted original replaced by unrelated answer")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := AnswerQuestion(cancelled, w, r, answer); err == nil {
		t.Fatal("cancelled answer accepted")
	}
	if err := AnswerQuestion(ctx, &tasks.Workflow{Root: w.Root}, r, answer); err != nil {
		t.Fatal("same explicit answer could not reconcile original", err)
	}
	after, _ := os.ReadFile(answerPath(w, q))
	if string(before) != string(after) {
		t.Fatal("reconciliation rewrote original")
	}
	if err := CheckAction(ctx, w, p, r, c, a); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionReportPartialHistoryCannotRecreateQuestions(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"questions", "authority", "version", "newer", "null"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			r, w, p, c, a, q := reportActionFixture(t)
			path := filepath.Join(w.Root, "control.json")
			raw, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			state := value.Obj(raw["go_decision_policies"])
			switch damage {
			case "questions":
				delete(value.Obj(state["questions"]), q.ID)
			case "authority":
				delete(state, "question_authority")
			case "version":
				delete(state, "version")
			case "newer":
				state["version"] = 2
			case "null":
				state["question_authority"] = nil
			}
			if err = storage.Write(path, raw); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if err = CheckAction(context.Background(), w, p, r, c, a); err == nil {
				t.Fatal("damaged history initialized as fresh absence", damage)
			}
			if _, err = Read(context.Background(), w); err == nil {
				t.Fatal("damaged history became a valid empty report", damage)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("damaged history was rewritten")
			}
		})
	}
}

func TestDecisionAnswerRejectsOccupiedRenameTarget(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, _ := reportActionFixture(t)
	a.Changes[0].Kind, a.Changes[0].PreviousPath, a.Changes[0].Path = "rename", "protected", "renamed"
	a.Changes[0].After = a.Changes[0].Before
	if err := CheckAction(context.Background(), w, p, r, c, a); err == nil {
		t.Fatal("rename lacked its own question")
	}
	state, err := Read(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "renamed"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, q := range state.Questions {
		if len(q.Scope.Effects) != 1 || q.Scope.Effects[0].Kind != "rename" {
			continue
		}
		if err = AnswerQuestion(context.Background(), w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit this exact rename", Interpretation: "Permit this exact rename", Permit: true}); err == nil {
			t.Fatal("changed destination accepted as the original rename scope")
		}
	}
}
