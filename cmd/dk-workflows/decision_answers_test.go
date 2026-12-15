package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentCLIAnswerAndReportsAcrossProcesses(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	directory := developmentCheckout(t, root)
	policy := cliPolicy()
	input := filepath.Join(root, "request.json")
	if err := storage.Write(input, plugin.Input{Directory: directory, Request: policy.Source.Quote, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}}); err != nil {
		t.Fatal(err)
	}
	accepted := developmentCLI(t, root, "start", "--input", input)
	id := value.String(accepted["id"])
	loc := storage.Locations{Home: filepath.Join(root, "private")}
	control, err := tasks.OpenWorkflow(loc, id, directory)
	if err != nil {
		t.Fatal(err)
	}
	state, err := policies.Read(context.Background(), control)
	if err != nil {
		t.Fatal(err)
	}
	// The actual development controller is stopped at its explicit missing-model
	// prerequisite. Supply a bounded action gate as a controller would do before
	// an enabled effect; no model quota or external mutation is used.
	resolver := policies.Resolver{Locations: loc, Directory: directory, Repository: state.Profile.Repository}
	scope := policies.Context{Task: id, Evidence: value.Hash([]byte("same accepted evidence"))}
	if _, err = policies.Evaluate(context.Background(), control, state.Profile, resolver, scope); err == nil {
		t.Fatal("missing question")
	}
	first := developmentCLI(t, root, "status", "--id", id)
	reports := value.List(first["decision_reports"])
	if len(reports) != 1 || value.Obj(reports[0])["state"] != "unresolved" {
		t.Fatal(first)
	}
	repeated := developmentCLI(t, root, "resume", "--id", id)
	if !value.Equal(repeated["decision_reports"], first["decision_reports"]) {
		t.Fatal("process restart/resume duplicated report", repeated)
	}
	q := value.Obj(reports[0])
	answer := policies.Answer{Question: value.String(q["question"]), Governing: value.String(q["governing"]), Statement: "Yes, includes this task", Interpretation: "includes this task"}
	answerFile := filepath.Join(root, "answer.json")
	if err = storage.Write(answerFile, answer); err != nil {
		t.Fatal(err)
	}
	answered := developmentCLI(t, root, "answer", "--id", id, "--input", answerFile)
	if answered["state"] != "blocked" || value.Obj(value.List(answered["decision_reports"])[0])["state"] != "answered" {
		t.Fatal("CLI answer implicitly resumed or lost source", answered)
	}
	original := filepath.Join(control.Root, "decision-answers", answer.Question+".json")
	before, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	again := developmentCLI(t, root, "answer", "--id", id, "--input", answerFile)
	status := developmentCLI(t, root, "status", "--id", id)
	if !value.Equal(again["decision_reports"], status["decision_reports"]) {
		t.Fatal("separate CLI sessions changed answer report", again, status)
	}
	after, _ := os.ReadFile(original)
	if string(before) != string(after) {
		t.Fatal("CLI answer replay changed original evidence")
	}
}

func TestDevelopmentCLIAnswerLiteralAndEscapedUnicodeBoundary(t *testing.T) {
	t.Parallel()
	for _, encoding := range []string{"literal", "escaped"} {
		t.Run(encoding, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			directory := developmentCheckout(t, root)
			policy := cliPolicy()
			input := filepath.Join(root, "request.json")
			if err := storage.Write(input, plugin.Input{Directory: directory, Request: policy.Source.Quote, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}}); err != nil {
				t.Fatal(err)
			}
			accepted := developmentCLI(t, root, "start", "--input", input)
			id := value.String(accepted["id"])
			loc := storage.Locations{Home: filepath.Join(root, "private")}
			control, err := tasks.OpenWorkflow(loc, id, directory)
			if err != nil {
				t.Fatal(err)
			}
			state, err := policies.Read(context.Background(), control)
			if err != nil {
				t.Fatal(err)
			}
			resolver := policies.Resolver{Locations: loc, Directory: directory, Repository: state.Profile.Repository}
			if _, err = policies.Evaluate(context.Background(), control, state.Profile, resolver, policies.Context{Task: id, Evidence: value.Hash([]byte("same semantic evidence"))}); err == nil {
				t.Fatal("missing clarification")
			}
			status := developmentCLI(t, root, "status", "--id", id)
			report := value.Obj(value.List(status["decision_reports"])[0])
			text := strings.Repeat("é", 2048)
			answer := policies.Answer{Question: value.String(report["question"]), Governing: value.String(report["governing"]), Statement: text, Interpretation: text}
			var raw []byte
			if encoding == "literal" {
				raw, err = json.Marshal(answer)
			} else {
				raw, err = value.Canonical(answer)
			}
			if err != nil || len(raw) > policies.MaxAnswerBytes || (encoding == "escaped" && len(raw) <= 16<<10) {
				t.Fatal("fixture did not reach the admitted encoded boundary", len(raw), err)
			}
			answerFile := filepath.Join(root, "answer.json")
			if err = os.WriteFile(answerFile, raw, 0600); err != nil {
				t.Fatal(err)
			}
			answered := developmentCLI(t, root, "answer", "--id", id, "--input", answerFile)
			acceptedAnswer := value.Obj(value.Obj(value.List(answered["decision_reports"])[0])["answer"])
			if acceptedAnswer["statement"] != text || acceptedAnswer["source"] != value.Hash([]byte(text)) || answered["state"] != "blocked" {
				t.Fatal("CLI lost exact original user bytes or resumed implicitly")
			}
			state, err = policies.Read(context.Background(), &tasks.Workflow{Root: control.Root})
			if err != nil || len(state.Questions) != 1 {
				t.Fatal("separate session could not read encoded original", err)
			}
		})
	}
}
