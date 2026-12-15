package main

import (
	"context"
	"os"
	"path/filepath"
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
