package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPRDecisionReconciliation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unchanged", "reword", "limit", "override", "question", "changed", "fabricated", "scope", "receipt", "empty", "false-change"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			loc := storage.Locations{Home: t.TempDir()}
			engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
			head := strings.Repeat("a", 40)
			pull := handlerPull(head)
			pull["title"], pull["body"] = "Plan", "## Agreements\n- Keep API.\n\n## Tests\nUnit"
			pr := value.String(pull["html_url"])
			const quote = "Keep the interface stable."
			comment := value.Map{"id": 101, "html_url": pr + "#issuecomment-101", "body": quote, "user": value.Map{"login": "author", "id": 1}}
			r := Runtime{Directory: t.TempDir(), Locations: loc, Repository: engine.Repository, PR: pr, Engine: engine, API: decisionAPI(func(_ context.Context, method, path string, input value.Map) (any, error) {
				switch method + " " + path {
				case "GET repos/o/r/pulls/1":
					return value.Clone(pull), nil
				case "GET repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case "GET repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case "GET repos/o/r/issues/1/comments?per_page=100&page=1":
					return []any{value.Clone(comment)}, nil
				case "GET repos/o/r/pulls/1/reviews?per_page=100&page=1", "GET repos/o/r/pulls/1/comments?per_page=100&page=1":
					return []any{}, nil
				case "POST graphql":
					connection := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": head, "reviewThreads": connection}}}}, nil
				}
				return nil, fmt.Errorf("unexpected decision call %s %s", method, path)
			})}
			req := Request{ID: "decision", Invocation: config.Invocation{Skill: prDecisionSkill, Instructions: "Apply the compatibility agreement.", Options: value.Map{"section_heading": "Agreements", "reconciliation_prompt": "Custom reconciliation."}}}
			if mode == "override" {
				req.Invocation.Behavior = value.Map{"default": value.Map{"override": "Replacement."}, "language-review": value.Map{"override": "Use familiar words."}}
				req.Invocation.Options["language_review_passes"] = 1
			}
			if mode == "unchanged" {
				_, edit := decisionExample(pr)
				req.Inputs = value.Map{"public_decisions": edit["entries"]}
			}
			calls := 0
			engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				calls++
				choice := value.Map{"choice": "Keep API.", "scope": "Client", "disposition": "settled", "sources": []any{value.Map{"source": "comments:101", "quote": quote}}}
				report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{pr}, "decisions": []any{choice}, "open_questions": []any{}}
				if child.Role != "reviewer" {
					t.Fatal(child.Role)
				}
				if calls == 1 {
					snapshot := value.Obj(child.Inputs["discussion"])
					if snapshot["section"] != "## Agreements\n- Keep API.\n\n" || !strings.Contains(child.Invocation.Instructions, req.Invocation.Instructions) || strings.Contains(child.Invocation.Instructions, "Custom reconciliation.") == (mode == "override") {
						t.Fatal(snapshot["section"], child.Invocation.Instructions)
					}
					switch mode {
					case "question":
						report["open_questions"] = []any{"How long must compatibility last?"}
					case "fabricated":
						value.Obj(value.List(choice["sources"])[0])["quote"] = "Invented"
					case "empty":
						report["decisions"] = []any{}
					case "changed":
						comment["body"] = "New scope"
					}
				} else {
					if mode == "override" && !strings.Contains(child.Invocation.Instructions, "Use familiar words.") {
						t.Fatal(child.Invocation.Instructions)
					}
					report["decisions"] = value.Clone(child.Inputs["decisions"])
					current := value.Obj(value.List(report["decisions"])[0])
					report["changed"] = false
					if mode == "scope" {
						current["scope"] = "Everything"
					}
					if mode == "false-change" {
						report["changed"] = true
					}
					if mode == "limit" || mode == "override" || mode == "reword" && calls == 2 {
						current["choice"] = fmt.Sprintf("Keep interface %d.", calls)
						report["changed"] = true
					}
				}
				data, err := value.Canonical(report)
				if err != nil {
					t.Fatal(err)
				}
				id := tasks.ID()
				native := value.Map{"taskId": id, "text": string(data), "cost": value.Map{"status": "completed"}}
				if err := tasks.SaveNativeReceipt(ctx, loc, child.ID, native); err != nil {
					t.Fatal(err)
				}
				ref, err := tasks.NativeReceiptReference(ctx, loc, child.ID, id, data, native)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "receipt" {
					choice["choice"] = "Substitution"
				}
				out := complete(child, report)
				out.NativeEvidence = ref
				return out, nil
			})
			r.Bind()
			// Repository catalogue maintenance is covered independently.
			engine.BeforeLeaf, engine.AfterLeaf = nil, nil
			out, err := engine.Execute(ctx, req)
			if mode == "unchanged" && value.Obj(out.Report["proposed_publication"])["kind"] != "edit-pr" {
				t.Fatal(err, out)
			}
			expected := map[string]int{"unchanged": 2, "reword": 3, "limit": 4, "override": 2, "empty": 1}[mode]
			if expected == 0 {
				if err == nil || out.Complete {
					t.Fatal("accepted", out)
				}
				if mode == "question" && len(value.List(out.Report["open_questions"])) != 1 {
					t.Fatal(out, err)
				}
				if mode == "changed" && out.Report["freshness"] != "needs-refresh" {
					t.Fatal(out, err)
				}
				return
			}
			if err != nil || !out.Complete || calls != expected || len(value.List(out.Report["decision_receipts"])) != expected || out.Report["original_instructions"] != req.Invocation.Instructions || validateControllerFinalizer(prDecisionSkill, out) != nil {
				t.Fatal(err, calls, out)
			}
		})
	}
}
