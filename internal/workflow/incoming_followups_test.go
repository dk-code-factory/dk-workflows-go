package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIncomingFollowupEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"confirmed", "new", "missing evidence", "moved", "override", "uncertain", "stale"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			discussion := value.Map{"pr": "https://github.com/o/r/pull/1"}
			req := incomingRequest()
			req.Inputs = value.Map{"analysis_only": true}
			calls := 0
			e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				report := value.Map{"complete": true, "findings": []any{}}
				if r.Invocation.Skill == "" {
					review := value.Obj(r.Inputs["review_context"])
					if value.Obj(review["followups"])["context"] != "original" {
						return Outcome{}, errors.New("missing inspection")
					}
					rows := []any{}
					for _, raw := range value.List(review["candidates"]) {
						follow := value.Map{"source": "issuecomment-1"}
						row := value.Map{"id": value.Obj(raw)["id"], "status": "confirmed", "reason": "reproduced", "severity": "high", "references": []any{"file:8"}, "path": "file", "line": 8, "previouslyReported": true, "discussionEvidence": "prior report", "followup": follow}
						switch mode {
						case "new":
							row["previouslyReported"] = false
							delete(row, "followup")
						case "missing evidence":
							delete(row, "discussionEvidence")
						case "override":
							follow["location"] = value.Map{"line": 10}
						case "uncertain":
							row["status"] = "uncertain"
						}
						rows = append(rows, row)
					}
					report["dispositions"] = rows
				} else {
					report["findings"] = []any{value.Map{"title": "changed"}}
				}
				return Outcome{ID: r.ID, Complete: true, NativeEvidence: value.Map{"id": r.ID}, Report: report}, nil
			}))
			runtime := Runtime{Engine: &e}
			runtime.Bind()
			e.BeforeLeaf, e.AfterLeaf = nil, nil
			e.Handlers["dk-workflows:dk-pr-feedback-read"] = func(_ context.Context, r Request) (Outcome, error) {
				o := complete(r, value.Map{"conversation": discussion})
				o.LiveCheck = "feedback"
				return o, nil
			}
			e.IncomingFollowups = func(_ context.Context, action string, input, opts value.Map) (value.Map, error) {
				calls++
				if action == "verify-discussion" {
					digest := value.MustDigest(discussion)
					if mode == "moved" {
						digest = "changed"
					}
					return value.Map{"discussion": digest, "context": "original", "head": "head"}, nil
				}
				if mode == "stale" {
					return nil, errors.New("journal changed")
				}
				findings := value.List(input["findings"])
				if input["context"] != "original" || input["head"] != "head" || (mode == "new") != (len(findings) == 0) {
					return nil, errors.New("incorrect assessment")
				}
				for _, raw := range findings {
					f := value.Obj(raw)
					if !value.Text(f["key"]) || f["disposition"] != "confirmed" || value.Int(value.Obj(f["location"])["line"]) != 8 {
						return nil, errors.New("unbound proposal")
					}
				}
				return value.Map{"publicationAuthority": false, "head": "head"}, nil
			}
			tasks := append([]any{"dk-workflows:dk-pr-feedback-read"}, value.List(req.Invocation.Options["tasks"])...)
			req.Invocation.Options = value.Merge(req.Invocation.Options, value.Map{"tasks": append(tasks, postReviewSkill), "finalizers": []any{publishSkill}})
			out, err := e.Execute(t.Context(), req)
			if mode == "confirmed" || mode == "new" {
				if err != nil || !out.Complete || calls != 2 {
					t.Fatal(err, calls, out.Error)
				}
				post := out.Report["tasks"].([]Outcome)[3].Report
				if value.Obj(post["followups"])["publicationAuthority"] != false || post["publication"] != "withheld" {
					t.Fatal(post)
				}
			} else if err == nil || out.Complete || calls == 0 {
				t.Fatal(mode, err, calls, out.Error)
			}
		})
	}
}

func TestFollowupSummary(t *testing.T) {
	t.Parallel()
	plan := value.Map{"head": "head", "findings": []any{value.Map{"key": "one", "status": "review_candidate", "comment": value.Map{"body": "private proposal"}, "operations": []any{"private file"}}}}
	summary := followupSummary(plan)
	if summary["digest"] != value.MustDigest(plan) || !value.Equal(summary["outcomes"], []any{value.Map{"key": "one", "status": "review_candidate"}}) {
		t.Fatal(summary)
	}
}
