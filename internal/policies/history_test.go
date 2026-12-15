package policies

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionQuestionHistoryDetectsPairedLossAndSealDamage(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{false, true} {
		for _, damage := range []string{"paired-one", "paired-all", "missing", "null", "partial", "newer", "count", "digest", "unknown"} {
			t.Run(fmt.Sprintf("answered=%t/%s", answered, damage), func(t *testing.T) {
				t.Parallel()
				r, w, p, c, action, q := reportActionFixture(t)
				answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}
				if answered {
					if err := AnswerQuestion(context.Background(), w, r, answer); err != nil {
						t.Fatal(err)
					}
				}
				stage := action
				stage.Boundary = "stage"
				if err := CheckAction(context.Background(), w, p, r, c, stage); err == nil {
					t.Fatal("stage acquired apply permission")
				}
				path := filepath.Join(w.Root, "control.json")
				record, err := storage.Read(path)
				if err != nil {
					t.Fatal(err)
				}
				s := value.Obj(record["go_decision_policies"])
				h := value.Obj(s["question_history"])
				switch damage {
				case "paired-one":
					delete(value.Obj(s["questions"]), q.ID)
					delete(value.Obj(s["question_authority"]), q.ID)
				case "paired-all":
					s["questions"], s["question_authority"] = value.Map{}, value.Map{}
				case "missing":
					delete(s, "question_history")
				case "null":
					s["question_history"] = nil
				case "partial":
					delete(h, "count")
				case "newer":
					h["version"] = 2
				case "count":
					h["count"] = 1
				case "digest":
					h["digest"] = value.Hash([]byte("other history"))
				case "unknown":
					h["extra"] = true
				}
				if err = storage.Write(path, record); err != nil {
					t.Fatal(err)
				}
				before, _ := os.ReadFile(path)
				original, _ := os.ReadFile(answerPath(w, q))
				if _, err = ReadReportState(context.Background(), w, false); err == nil {
					t.Fatal("damaged question set became a valid report")
				}
				if _, err = Read(context.Background(), w); err == nil {
					t.Fatal("damaged question set passed full audit")
				}
				if err = CheckAction(context.Background(), w, p, r, c, action); err == nil {
					t.Fatal("paired loss recreated or permitted action")
				}
				if err = AnswerQuestion(context.Background(), w, r, answer); err == nil {
					t.Fatal("answer repinned damaged history")
				}
				if err = Bind(context.Background(), w, p); err == nil {
					t.Fatal("bind repaired damaged history")
				}
				after, _ := os.ReadFile(path)
				afterOriginal, _ := os.ReadFile(answerPath(w, q))
				if string(before) != string(after) || string(original) != string(afterOriginal) {
					t.Fatal("denial changed damaged state, original or allowances")
				}
			})
		}
	}
}

func TestDecisionQuestionHistorySealsEmptyAdmissionAndPreservesLegacy(t *testing.T) {
	t.Parallel()
	r, w := fixture(t)
	p := admit(t, r, w, requestPolicy())
	record, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	s, err := Load(record)
	if err != nil || s.QuestionHistory == nil || s.QuestionHistory.Count != 0 {
		t.Fatal("initial known-empty question set was not sealed", s, err)
	}
	delete(value.Obj(value.Obj(record["go_decision_policies"])["question_history"]), "count")
	if _, err = Load(record); err == nil {
		t.Fatal("partial empty seal acquired implicit zero count")
	}
	// Genuine version0 history retains its existing inline original authority;
	// it is not automatically upgraded or given a newly reconstructed seal.
	r, w, p, c, action, q := reportActionFixture(t)
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}
	if err = AnswerQuestion(context.Background(), w, r, answer); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "control.json")
	record, _ = storage.Read(path)
	legacy := value.Obj(record["go_decision_policies"])
	delete(legacy, "version")
	delete(legacy, "question_authority")
	delete(legacy, "question_history")
	delete(value.Obj(value.Obj(legacy["questions"])[q.ID]), "answer_original")
	if err = storage.Write(path, record); err != nil {
		t.Fatal(err)
	}
	if err = CheckAction(context.Background(), w, p, r, c, action); err != nil {
		t.Fatal("legacy inline permit lost its supported consumption", err)
	}
	s, err = Read(context.Background(), w)
	if err != nil || s.Version != 0 || s.QuestionHistory != nil || s.Questions[q.ID].Answer.Source != value.Hash([]byte("Permit")) {
		t.Fatal("legacy original was migrated or lost", s, err)
	}
}

func TestDecisionQuestionHistoryAtomicFailureAndConcurrentUpdates(t *testing.T) {
	t.Parallel()
	r, w, p, c, action, q := reportActionFixture(t)
	path := filepath.Join(w.Root, "control.json")
	before, _ := os.ReadFile(path)
	sentinel := errors.New("fixture failure before control commit")
	stage := q
	stageAction := action
	stageAction.Boundary = "stage"
	var err error
	stage.Scope, err = r.scopedResourceContext(p.Bindings[0], actionContext(c, stageAction))
	if err != nil {
		t.Fatal(err)
	}
	stage.ID = questionID(stage.Policy, stage.Governing, stage.Scope)
	mutate := func(m value.Map) error {
		s, err := Load(m)
		if err != nil {
			return err
		}
		s.Questions[stage.ID] = stage
		saveState(m, s)
		return nil
	}
	if err := w.PolicyControl(context.Background(), func(m value.Map) error {
		if err := mutate(m); err != nil {
			return err
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("aborted transaction split question set and seal")
	}
	// Simulate a caller losing its success observation after atomic commit.
	commitThenLoseReply := func() error {
		if err := w.PolicyControl(context.Background(), mutate); err != nil {
			return err
		}
		return sentinel
	}
	if err := commitThenLoseReply(); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	reopened := &tasks.Workflow{Root: w.Root}
	s, err := Read(context.Background(), reopened)
	if err != nil || s.QuestionHistory.Count != 2 || s.Questions[stage.ID].ID != stage.ID {
		t.Fatal("committed state and seal did not recover together", s, err)
	}
	if err := CheckAction(context.Background(), reopened, p, r, c, stageAction); err == nil {
		t.Fatal("uncertain question commit granted permission")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	results, done := make(chan error, 8), make(chan struct{})
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			a := action
			a.Evidence = value.Hash([]byte(fmt.Sprint("independent proposal ", i)))
			results <- CheckAction(ctx, reopened, p, r, c, a)
		}(i)
	}
	go func() { workers.Wait(); close(done) }()
	join := func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("history writers did not join after cancellation")
		}
	}
	t.Cleanup(func() { cancel(); join() })
	select {
	case <-done:
	case <-ctx.Done():
		cancel()
	}
	join()
	for i := 0; i < 8; i++ {
		if err := <-results; err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("proposal was permitted or failed to finish under local bound", err)
		}
	}
	s, err = Read(context.Background(), reopened)
	if err != nil || len(s.Questions) != 10 || s.QuestionHistory.Count != 10 {
		t.Fatal("serialized writers lost a question or its seal", s, err)
	}
}
