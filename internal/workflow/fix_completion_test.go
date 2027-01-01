package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConfiguredFixCompletion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "custom", "override", "remaining", "drift"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newFinalizerProofFixture(t)
			r := f.runtime
			r.PR = "https://github.com/o/r/pull/9"
			head := strings.Repeat("a", 40)
			r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					return nil, errors.New("unexpected write")
				}
				switch path {
				case "repos/o/r/pulls/9":
					pull := handlerPull(head)
					pull["number"] = 9
					pull["html_url"] = r.PR
					return pull, nil
				case "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				}
				return nil, errors.New(path)
			})
			opts := value.Map{"tasks": []any{}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}
			req := Request{ID: "fix", Invocation: config.Invocation{Skill: fixOwner, Instructions: "Keep existing scope.", Options: opts}}
			if mode != "default" {
				opts["completion_instructions"] = "Check parser coverage."
			}
			if mode == "override" {
				req.Invocation.Behavior = value.Map{"completion": value.Map{"override": "Check storage usage.", "append": "Include limits."}}
			}
			f.inspect = func(child Request, report value.Map) {
				review := value.Obj(child.Inputs["review_context"])
				if child.Role != "reviewer" || review["assignment"] != req.Invocation.Instructions || len(value.List(review["results"])) != 1 || !value.Equal(review["finalizers"], []any{}) {
					t.Fatal(child)
				}
				prompt := child.Invocation.Instructions
				if mode == "override" {
					if strings.Contains(prompt, "Check parser coverage.") || !strings.Contains(prompt, "Check storage usage.\n\nInclude limits.") {
						t.Fatal(prompt)
					}
				} else if !strings.Contains(prompt, "Check parser coverage.") {
					t.Fatal(prompt)
				}
				report["selected_plan_complete"] = true
				report["summary"] = "The selected plan is complete. CI remains unchecked."
				report["remaining"] = []any{}
				if mode == "remaining" {
					report["remaining"] = []any{"verify parser"}
				}
				if mode == "drift" {
					head = strings.Repeat("c", 40)
				}
			}
			r.Engine.finishFix = r.finishFix
			out, err := r.Engine.Execute(t.Context(), req)
			if mode == "default" {
				if err != nil || len(f.calls) != 0 {
					t.Fatal(out, err, f.calls)
				}
				return
			}
			if mode == "remaining" || mode == "drift" {
				if err == nil || out.Complete {
					t.Fatal(out, err)
				}
				return
			}
			proof := value.Obj(out.Report["fix_completion"])
			if err != nil || !out.Complete || proof["selected_plan_complete"] != true || proof["receipt"] == nil || out.Report["ready"] != nil || f.calls["fix/completion"] != 1 {
				t.Fatal(out, err, f.calls)
			}
		})
	}
}
