package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func unicodeAnswerRunner(loc storage.Locations) Runner {
	return func(ctx context.Context, id string, in Input) (value.Map, error) {
		w, err := tasks.OpenWorkflow(loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = w.Admit(ctx, "original-unicode-answer-authority"); err != nil {
			return nil, err
		}
		_, gate := policies.Evaluate(ctx, w, in.SelectedPolicies, policies.Resolver{Locations: loc, Repository: in.SelectedPolicies.Repository}, policies.Context{Task: id, Evidence: value.Hash([]byte("same-selected-source"))})
		state := "succeeded"
		if gate != nil {
			state = "blocked"
		}
		out := value.Map{"complete": gate == nil, "report": value.Map{"workflow_state": state}}
		raw, _ := json.Marshal(out)
		return out, w.FinishRun(ctx, state, raw)
	}
}

// Raw frames must bypass json.Encoder: it would repair the very bytes under test.
func rawMCPAnswer(t *testing.T, c *protocolClient, id string, q policies.Question, token string) value.Map {
	t.Helper()
	callID := "answer-" + value.Hash([]byte(token))[:16]
	frame := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"tools/call","params":{"name":"answer_workflow","arguments":{"id":%q,"question":%q,"governing":%q,"statement":%s,"interpretation":%s}}}`+"\n", callID, id, q.ID, q.Governing, token, token))
	c.mu.Lock()
	_, err := c.in.Write(frame)
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reply := c.reply(t)
	if reply["id"] != callID {
		t.Fatal("response identity changed", reply)
	}
	return reply
}

func pendingUnicodeMCPAnswer(t *testing.T, ctx context.Context) (*Manager, *protocolClient, string, *tasks.Workflow, policies.Question) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	m, err := New(ctx, loc, unicodeAnswerRunner(loc))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if err := m.Close(shutdown); err != nil {
			t.Error(err)
		}
	})
	c := clientFixture(t, m)
	c.initialize(t)
	in := policyInput(t)
	c.send(t, "start", "tools/call", toolParams("start_workflow", in))
	id := value.String(structured(t, c.reply(t))["id"])
	status, err := baseManagerTerminal(ctx, m, id)
	if err != nil || status["state"] != "blocked" {
		t.Fatal(status, err)
	}
	awaitWorkflowOwnerRelease(t, m, id)
	w, err := tasks.OpenWorkflow(loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	s, err := policies.Read(ctx, w)
	if err != nil || len(s.Questions) != 1 {
		t.Fatal(s, err)
	}
	var q policies.Question
	for _, q = range s.Questions {
	}
	return m, c, id, w, q
}

func TestMCPAnswerRejectsLossyUnicodeBeforeOriginal(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, token string }{{"oversized", `"` + strings.Repeat("x", 4097) + `"`}, {"invalid-utf8", string([]byte{'"', 0xff, '"'})}, {"high", `"\ud800"`}, {"low", `"\udc00"`}, {"reversed", `"\udc00\ud800"`}, {"high-then-text", `"\ud800x"`}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			m, c, id, w, q := pendingUnicodeMCPAnswer(t, ctx)
			control := filepath.Join(w.Root, "control.json")
			run := filepath.Join(w.Root, "run.json")
			before, err := os.ReadFile(control)
			if err != nil {
				t.Fatal(err)
			}
			beforeRun, err := os.ReadFile(run)
			if err != nil {
				t.Fatal(err)
			}
			reply := rawMCPAnswer(t, c, id, q, test.token)
			if reply["error"] == nil && value.Obj(reply["result"])["isError"] != true {
				t.Fatal("MCP normalized malformed original into accepted evidence", reply)
			}
			after, _ := os.ReadFile(control)
			afterRun, _ := os.ReadFile(run)
			if string(before) != string(after) || string(beforeRun) != string(afterRun) {
				t.Fatal("malformed transport changed original control, source, history or budgets")
			}
			entries, err := os.ReadDir(filepath.Join(w.Root, "decision-answers"))
			if !os.IsNotExist(err) && (err != nil || len(entries) != 0) {
				t.Fatal("malformed answer wrote immutable evidence", entries, err)
			}
			// The same real session remains usable. Silence/error never resolves the
			// report, and a subsequent explicit valid statement keeps exact provenance.
			c.send(t, "status", "tools/call", toolParams("workflow_status", value.Map{"id": id}))
			reports := value.List(structured(t, c.reply(t))["decision_reports"])
			if len(reports) != 1 || value.Obj(reports[0])["question"] != q.ID || value.Obj(reports[0])["state"] != "unresolved" {
				t.Fatal("rejection lost unresolved decision", reports)
			}
			rawMCPAnswer(t, c, id, q, `"Exact valid original"`)
			s, err := policies.Read(ctx, w)
			if err != nil || s.Questions[q.ID].Answer == nil || s.Questions[q.ID].Answer.Source != value.Hash([]byte("Exact valid original")) {
				t.Fatal("valid follow-up lost exact original", s, err)
			}
			if _, err = m.StatusContext(ctx, id); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMCPAnswerPreservesExactUnicodeAcrossSessions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, token, text string }{{"encoded-max", `"` + strings.Repeat(`\u0001`, 4096) + `"`, strings.Repeat("\x01", 4096)}, {"literal-replacement", `"�"`, "�"}, {"escaped-replacement", `"\ufffd"`, "�"}, {"supplementary", `"\ud83d\ude80"`, "🚀"}, {"escaped-backslash-u", `"\\ud800"`, `\ud800`}, {"quotes-controls", `"Quote \" slash \\ tab\t line\n\u0001"`, "Quote \" slash \\ tab\t line\n\x01"}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			m, c, id, w, q := pendingUnicodeMCPAnswer(t, ctx)
			structured(t, rawMCPAnswer(t, c, id, q, test.token))
			s, err := policies.Read(ctx, w)
			if err != nil {
				t.Fatal(err)
			}
			accepted := s.Questions[q.ID]
			if accepted.Answer == nil || accepted.Answer.Statement != test.text || accepted.Answer.Interpretation != test.text || accepted.Answer.Source != value.Hash([]byte(test.text)) || accepted.AnswerOriginal == "" {
				t.Fatal("MCP original text was normalized or lost", accepted)
			}
			originalPath := filepath.Join(w.Root, "decision-answers", q.ID+".json")
			original, err := os.ReadFile(originalPath)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := value.Object(original)
			if err != nil || value.Obj(raw["answer"])["statement"] != test.text || value.Obj(raw["answer"])["source"] != value.Hash([]byte(test.text)) {
				t.Fatal("immutable original differs from decoded exact Unicode text", raw, err)
			}
			before, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			beforeRun, _ := storage.Read(filepath.Join(w.Root, "run.json"))
			// Close the real transport/manager before opening a fresh stdio session on
			// the same accepted state. Keep c.done for clientFixture's bounded join.
			if err = c.in.Close(); err != nil {
				t.Fatal(err)
			}
			if err = m.Close(ctx); err != nil {
				t.Fatal(err)
			}
			next, err := New(ctx, m.locations, unicodeAnswerRunner(m.locations))
			if err != nil {
				t.Fatal(err)
			}
			nextClient := clientFixture(t, next)
			nextClient.initialize(t)
			structured(t, rawMCPAnswer(t, nextClient, id, q, test.token))
			nextClient.send(t, "status", "tools/call", toolParams("workflow_status", value.Map{"id": id}))
			reports := value.List(structured(t, nextClient.reply(t))["decision_reports"])
			if len(reports) != 1 || value.Obj(reports[0])["question"] != q.ID || value.Obj(reports[0])["state"] != "answered" {
				t.Fatal("fresh session lost exact answered decision", reports)
			}
			after, _ := os.ReadFile(filepath.Join(w.Root, "control.json"))
			afterOriginal, _ := os.ReadFile(originalPath)
			afterRun, _ := storage.Read(filepath.Join(w.Root, "run.json"))
			if string(before) != string(after) || string(original) != string(afterOriginal) || !value.Equal(beforeRun["input"], afterRun["input"]) {
				t.Fatal("new session reinterpreted original authority or reset retained history")
			}
		})
	}
}
