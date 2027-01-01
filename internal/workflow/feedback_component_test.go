package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func feedbackReport(id, disposition string) value.Map {
	report := value.Map{"complete": true, "feedback_id": id, "disposition": disposition, "reason": "Checked the current scoped parser.", "references": []any{"parser.go"}, "evidence": []any{"parser.go"}, "findings": []any{}, "concerns": []any{}}
	switch disposition {
	case "actionable":
		report["findings"] = []any{value.Map{"path": "parser.go", "description": "Preserve bytes"}}
	case "answered", "non_actionable":
		report["answer"] = "The parser preserves the original bytes."
	}
	return report
}

func TestFeedbackAssessment(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, disposition string
		change            func(value.Map)
		wantError         bool
	}{
		{"actionable", "actionable", nil, false},
		{"answered", "answered", nil, false},
		{"non actionable", "non_actionable", nil, false},
		{"private omission", "no_reply", nil, false},
		{"unknown", "unknown", nil, true},
		{"another source", "answered", func(m value.Map) { m["feedback_id"] = "another" }, true},
		{"no reason", "answered", func(m value.Map) { delete(m, "reason") }, true},
		{"no source", "answered", func(m value.Map) { delete(m, "references") }, true},
		{"unresolved concerns", "answered", func(m value.Map) { m["concerns"] = []any{"Unverified"} }, true},
		{"missing findings", "actionable", func(m value.Map) { m["findings"] = []any{} }, true},
		{"unanswered", "answered", func(m value.Map) { delete(m, "answer") }, true},
		{"remaining finding", "answered", func(m value.Map) { m["findings"] = []any{"Unfixed"} }, true},
		{"public omission", "no_reply", func(m value.Map) { m["answer"] = "Unrequested response" }, true},
		{"actionable omission", "no_reply", func(m value.Map) { m["findings"] = []any{"Unfixed"} }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			report := feedbackReport("comments:101", test.disposition)
			if test.change != nil {
				test.change(report)
			}
			if err := feedbackAssessment(report, value.Map{"id": "comments:101"}); (err != nil) != test.wantError {
				t.Fatalf("assessment error = %v, want error %t", err, test.wantError)
			}
		})
	}
}

func TestFeedbackCoordinatorAssignmentsAndAnswers(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows:dk-pr-feedback-address", "dk-workflows:dk-pr-feedback-reply"} {
		t.Run(skill, func(t *testing.T) {
			t.Parallel()
			paths := []string{"parser.go"}
			request := Request{ID: "selected-finalizer", Invocation: config.Invocation{Skill: skill, Instructions: "Answer the author directly.", Options: value.Map{"reply_prompt": "Reply criteria"}, Behavior: value.Map{"default": value.Map{"override": "Selected reply behavior"}}}, Binding: &StageBinding{Paths: &paths}, Inputs: value.Map{"feedback_bindings": value.Map{"comments:101": value.Map{"paths": []any{"other.go"}}}}}
			policy := value.Map{"additional_instructions": request.Invocation.Instructions, "reply_instructions": "Selected reply behavior"}
			items := []value.Map{{"id": "thread:TH1"}, {"id": "reviews:201"}, {"id": "comments:101"}}
			dispositions := map[string]string{"thread:TH1": "answered", "reviews:201": "no_reply", "comments:101": "non_actionable"}
			seen, verified := map[string]bool{}, map[string]bool{}
			coordinator := feedbackCoordinator{
				execute: func(_ context.Context, child Request) (Outcome, error) {
					item := value.Obj(child.Inputs["feedback_item"])
					id := value.String(item["id"])
					wantPaths := paths
					if id == "comments:101" {
						wantPaths = []string{"other.go"}
					}
					if child.ID != request.ID+"/feedback-item/"+value.MustDigest(id) || seen[child.ID] || !child.feedbackSemantic || child.Role != "feedback-assessor" || child.Invocation.Skill != skill || !value.Equal(child.Invocation.Options, request.Invocation.Options) || !value.Equal(child.Invocation.Behavior, request.Invocation.Behavior) || !strings.Contains(child.Invocation.Instructions, request.Invocation.Instructions) || !value.Equal(child.Inputs["feedback_policy"], policy) || !value.Equal(*child.Binding.Paths, wantPaths) || !value.Equal(*child.Binding.Inputs, []string{"feedback_item", "feedback_policy"}) {
						t.Fatal("lost selected assignment or scope", child)
					}
					seen[child.ID] = true
					report := feedbackReport(id, dispositions[id])
					if id == "thread:TH1" {
						report["requests"] = []any{value.Map{"excerpt": "private original excerpt"}}
					}
					if err := child.Validate(report); err != nil {
						return Outcome{}, err
					}
					return Outcome{ID: child.ID, Complete: true, Report: report, NativeEvidence: value.Map{"receipt": child.ID}}, nil
				},
				verify: func(_ context.Context, child Request, work Outcome, instruction string) (value.Map, Outcome, error) {
					if !seen[child.ID] || work.ID != child.ID || !strings.Contains(instruction, "no_reply") {
						t.Fatal("verification lost its producer", child, work)
					}
					if work.Report["feedback_id"] == "thread:TH1" && len(value.List(work.Report["requests"])) != 1 {
						t.Fatal("verifier lost full request evidence")
					}
					verified[child.ID] = true
					return value.Map{"producer": child.ID}, Outcome{ID: child.ID + "/finalizer-verification", Complete: true}, nil
				},
			}
			out, err := coordinator.run(context.Background(), request, skill == "dk-workflows:dk-pr-feedback-reply", policy, items)
			if err != nil || !out.Complete || len(seen) != 3 || len(verified) != 3 || len(value.List(out.Report["feedback_answers"])) != 2 || len(value.List(out.Report["feedback_assessments"])) != 3 {
				t.Fatal(out, err, seen, verified)
			}
			for _, raw := range value.List(value.Clone(out.Report["tasks"])) {
				if value.Obj(value.Obj(raw)["report"])["requests"] != nil {
					t.Fatal("duplicated request evidence")
				}
			}
			for _, raw := range value.List(out.Report["feedback_answers"]) {
				if value.Obj(value.Obj(raw)["proof"])["producer"] == request.ID+"/feedback-item/"+value.MustDigest("reviews:201") {
					t.Fatal("private omission became a publication answer")
				}
			}
		})
	}
}

func TestFeedbackCoordinatorBlocksIncompleteWork(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"execution", "incomplete", "missing receipt", "verification", "actionable reply", "invalid binding"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			request := Request{ID: "selected-reply", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-reply"}, Inputs: value.Map{}}
			if failure == "invalid binding" {
				request.Inputs["feedback_bindings"] = value.Map{"comments:101": value.Map{"inputs": []any{"unrelated"}}}
			}
			calls, verifications := 0, 0
			coordinator := feedbackCoordinator{
				execute: func(_ context.Context, child Request) (Outcome, error) {
					calls++
					if failure == "execution" {
						return Outcome{}, errors.New("worker failed")
					}
					disposition := "answered"
					if failure == "actionable reply" {
						disposition = "actionable"
					}
					out := Outcome{ID: child.ID, Complete: failure != "incomplete", Report: feedbackReport("comments:101", disposition), NativeEvidence: value.Map{"receipt": "original"}}
					if failure == "missing receipt" {
						out.NativeEvidence = nil
					}
					return out, nil
				},
				verify: func(context.Context, Request, Outcome, string) (value.Map, Outcome, error) {
					verifications++
					return nil, Outcome{}, errors.New("independent answer verification failed")
				},
			}
			out, err := coordinator.run(context.Background(), request, true, nil, []value.Map{{"id": "comments:101"}, {"id": "comments:102"}})
			if err == nil || len(value.List(out.Report["feedback_answers"])) != 0 || calls > 1 || failure != "verification" && verifications != 0 || failure == "verification" && verifications != 1 || failure == "invalid binding" && calls != 0 {
				t.Fatal("failed source released publication or later work", out, err, calls, verifications)
			}
		})
	}
}

func TestFeedbackCoordinatorAddressSuccessCannotSatisfyReply(t *testing.T) {
	t.Parallel()
	verified := []string{}
	coordinator := feedbackCoordinator{
		execute: func(_ context.Context, child Request) (Outcome, error) {
			return Outcome{ID: child.ID, Complete: true, Report: feedbackReport("comments:101", "answered"), NativeEvidence: value.Map{"receipt": child.ID}}, nil
		},
		verify: func(_ context.Context, child Request, _ Outcome, _ string) (value.Map, Outcome, error) {
			verified = append(verified, child.ID)
			if strings.HasPrefix(child.ID, "reply/") {
				return nil, Outcome{}, errors.New("reply verification failed")
			}
			return value.Map{"producer": child.ID}, Outcome{Complete: true}, nil
		},
	}
	for _, id := range []string{"address", "reply"} {
		out, err := coordinator.run(context.Background(), Request{ID: id}, id == "reply", nil, []value.Map{{"id": "comments:101"}})
		if id == "address" && (err != nil || len(value.List(out.Report["feedback_answers"])) != 1) || id == "reply" && (err == nil || len(value.List(out.Report["feedback_answers"])) != 0) {
			t.Fatal(out, err)
		}
	}
	if len(verified) != 2 || verified[0] == verified[1] {
		t.Fatal("selected reply borrowed an addressing proof", verified)
	}
}

func TestFeedbackCoordinatorRetainsActionableFindingsForRepair(t *testing.T) {
	t.Parallel()
	verified := 0
	coordinator := feedbackCoordinator{
		execute: func(_ context.Context, child Request) (Outcome, error) {
			id := value.String(value.Obj(child.Inputs["feedback_item"])["id"])
			disposition := "actionable"
			if id == "comments:102" {
				disposition = "answered"
			}
			return Outcome{ID: child.ID, Complete: true, Report: feedbackReport(id, disposition), NativeEvidence: value.Map{"receipt": child.ID}}, nil
		},
		verify: func(_ context.Context, child Request, _ Outcome, _ string) (value.Map, Outcome, error) {
			verified++
			return value.Map{"producer": child.ID}, Outcome{Complete: true}, nil
		},
	}
	out, err := coordinator.run(context.Background(), Request{ID: "address"}, false, nil, []value.Map{{"id": "comments:101"}, {"id": "comments:102"}})
	if err != nil || verified != 1 || len(fixFindings(out)) != 1 || len(value.List(out.Report["feedback_answers"])) != 1 {
		t.Fatal("actionable feedback was lost or treated as an answer", out, err, verified)
	}
}
