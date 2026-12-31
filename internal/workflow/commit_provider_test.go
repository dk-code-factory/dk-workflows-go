package workflow

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitPolicyProvider(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"literal", "provider", "blocked", "missing digest"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.implement, f.bound = true, true
			f.policy = implementationUnrelatedPolicy()
			f.implementationEffects = []fileEffect{{Kind: "add", Path: "one", Content: "one\n", Mode: 0644}}
			const prompt = "Use one short imperative subject."
			f.beforeDevelop = func(r *Runtime) {
				path, err := r.Engine.Config.ScopePath(r.Repository)
				if err != nil {
					t.Fatal(err)
				}
				policy := value.Map{"skill": "dk-workflows:dk-plain-english", "instructions": "Return the local message policy."}
				if mode == "literal" {
					policy = value.Map{"prompt": prompt}
				}
				if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{splitSkill: value.Map{"options": value.Map{"policy": policy}}}}); err != nil {
					t.Fatal(err)
				}
			}
			f.semanticReport = func(id string, report value.Map) value.Map {
				if strings.HasSuffix(id, "/commit-preparation/policy") {
					report["policy_prompt"] = prompt
					report["blockers"] = []any{}
					if mode == "blocked" {
						report["blockers"] = []any{"needs clarification"}
					}
				}
				return report
			}
			f.commitReport = func(inputs value.Map) value.Map {
				if inputs["policy_prompt"] != prompt || !value.Text(inputs["policy_digest"]) {
					t.Error("policy absent from commit assessment")
				}
				if mode == "missing digest" {
					return value.Map{}
				}
				return value.Map{"policy_digest": inputs["policy_digest"]}
			}
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			report := value.Obj(value.Obj(status["result"])["report"])
			if mode == "blocked" || mode == "missing digest" {
				if h, err := gitstate.Resolve(t.Context(), f.last.Directory, "HEAD", "commit"); err != nil || h != f.tip || report["prerequisite"] != "commit-preparation" {
					t.Fatal("unsupported policy permitted commit", h, err, report["prerequisite"])
				}
				if mode == "blocked" && f.calls[f.id+"/commit-preparation"] != 0 {
					t.Fatal("blocked provider allowed assessment")
				}
				return
			}
			p, state, err := f.last.Workspace.ReconcileCommits(t.Context())
			if err != nil || state != "applied" || p.PolicyProof == nil || p.PolicyProof.Prompt != prompt || (mode == "provider") != (p.PolicyProof.Receipt != nil) {
				t.Fatal(state, err, report["prerequisite"], status["error"], report["reason"], f.calls)
			}
			if err := f.last.verifyCommitAssessment(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if mode == "provider" {
				p.PolicyProof.Receipt = value.Map{"damaged": true}
				if err := p.PolicyProof.Verify(t.Context(), f.last.Locations, p.Task); err == nil {
					t.Fatal("accepted changed policy receipt")
				}
			}
			p.PolicyProof.Prompt = "changed"
			if err := f.last.verifyCommitAssessment(t.Context(), p); err == nil {
				t.Fatal("accepted changed prompt")
			}
		})
	}
}
