package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func incomingRequest() Request {
	request := scheduledRequest()
	request.Invocation.Skill = "dk-workflows:dk-pr-review"
	request.Invocation.Behavior = value.Map{"finding-verification": value.Map{"override": "Inspect competing evidence independently."}}
	request.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"execution": "sequential", "reviewers": []any{"test:first", "test:second"}}}, value.Map{"instructions": incomingVerification}}
	request.Invocation.Options["finalizers"] = []any{}
	return request
}

func TestIncomingVerification(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"clean", "conflict", "uncertain", "rejected", "duplicate", "incomplete", "missing proof", "same receipt", "bad line", "unavailable", "no reviewers"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			verified := 0
			var originals []value.Map
			e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				report := value.Map{"complete": true, "findings": []any{}}
				out := Outcome{Complete: true, Report: report, NativeEvidence: value.Map{"receipt": r.ID}}
				if r.Invocation.Skill != "" {
					if mode == "unavailable" && r.Invocation.Skill == "test:second" {
						return Outcome{}, errors.New("reviewer unavailable")
					}
					if mode != "clean" {
						report["findings"] = []any{value.Map{"claim": r.Invocation.Skill}}
					}
					originals = append(originals, report)
					return out, nil
				}
				verified++
				if r.Role != "reviewer" || !strings.HasPrefix(r.Invocation.Instructions, "Inspect competing evidence independently.") || !r.hasControllerEvidence("review_context") || r.Validate == nil {
					return Outcome{}, errors.New("wrong verifier assignment")
				}
				candidates := value.List(value.Obj(r.Inputs["review_context"])["candidates"])
				if len(candidates) != 2 {
					return Outcome{}, errors.New("missing discovery")
				}
				var rows []any
				for i, raw := range candidates {
					row := value.Map{"id": value.Obj(raw)["id"], "severity": "high", "status": "rejected", "reason": "contradicted by test", "references": []any{"file:5"}}
					if i == 1 {
						switch mode {
						case "duplicate":
							row["id"] = value.Obj(rows[0])["id"]
						case "uncertain":
							row["status"] = "uncertain"
						case "conflict", "bad line":
							row["status"] = "confirmed"
							row["path"] = "file"
							row["line"] = 5
							if mode == "bad line" {
								row["line"] = 0
							}
						case "incomplete":
							continue
						case "same receipt":
							out.NativeEvidence = value.Obj(value.Obj(raw)["native"])
						case "missing proof":
							out.NativeEvidence = nil
						}
					}
					rows = append(rows, row)
				}
				report["dispositions"] = rows
				return out, nil
			}))
			req := incomingRequest()
			if mode == "no reviewers" {
				value.Obj(value.Obj(value.List(req.Invocation.Options["tasks"])[0])["options"])["reviewers"] = []any{}
			}
			out, err := e.Execute(context.Background(), req)
			wantCalls := 1
			if mode == "unavailable" || mode == "clean" || mode == "no reviewers" {
				wantCalls = 0
			}
			if verified != wantCalls {
				t.Fatal("invocations", verified, err)
			}
			switch mode {
			case "conflict", "uncertain", "rejected", "clean":
				if err != nil || !out.Complete {
					t.Fatal(err, out)
				}
				unresolved := mode == "conflict" || mode == "uncertain"
				if (cleanIncomingReview(out.Report["tasks"].([]Outcome)) != nil) != unresolved {
					t.Fatal("incorrect approval gate", out)
				}
				remaining := value.List(out.Report["findings"])
				if unresolved && (len(remaining) != 1 || value.Obj(remaining[0])["claim"] != "test:second") {
					t.Fatal(remaining)
				}
				if mode != "clean" && len(value.List(originals[0]["findings"])) != 1 {
					t.Fatal("native report overwritten")
				}
			default:
				if err == nil || out.Complete {
					t.Fatal("invalid pass accepted", out)
				}
			}
		})
	}
}

func TestIncomingVerificationRole(t *testing.T) {
	t.Parallel()
	request := incomingRequest()
	value.Obj(value.List(request.Invocation.Options["tasks"])[1])["role"] = "implementation"
	e := reviewerEngine(t, workerFunc(func(context.Context, Request) (Outcome, error) { return Outcome{}, nil }))
	if e.Preflight(request) == nil {
		t.Fatal("verification could edit")
	}
	if verificationSlot(request, config.Invocation{Instructions: incomingVerification + " extra"}) {
		t.Fatal("custom task classified as verifier")
	}
}
