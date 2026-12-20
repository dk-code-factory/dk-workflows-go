package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestBoundedDevelopmentReportIsScopedToManagedAlternatives(t *testing.T) {
	t.Parallel()
	assessment := Request{Role: "reviewer", BehaviorRole: "assessment", originalComparison: true, decisionDelivery: &decisionAssignmentDelivery{},
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"}}
	for _, provider := range []agents.Provider{agents.Claude, agents.Codex} {
		worker := &SDKWorker{Provider: provider}
		if got := worker.ExecutionIdentity(assessment, "fixture")["bounded_development_report"]; got != boundedDevelopmentReportVersion {
			t.Fatalf("%s did not pin bounded assessment report version: %v", provider, got)
		}
		if guide := boundedDevelopmentReportGuide(assessment); !strings.Contains(guide, "Leave competing approaches") || !strings.Contains(guide, "Omit introductory text") {
			t.Fatalf("%s assessment output still permits other stages' deliverables", provider)
		}
		for _, modify := range []func(*Request){
			func(r *Request) { r.decisionDelivery = nil },
			func(r *Request) { r.originalComparison = false },
			func(r *Request) { r.retainedCompletionCheck = true },
			func(r *Request) { r.Role = "implementation" },
			func(r *Request) { r.BehaviorRole = "other" },
			func(r *Request) { r.Invocation.Skill = "dk-workflows:dk-pr-alternatives" },
		} {
			other := assessment
			modify(&other)
			if boundedDevelopmentReportGuide(other) != "" || worker.ExecutionIdentity(other, "fixture")["bounded_development_report"] != nil {
				t.Fatalf("bounded report guidance changed an unrelated or under-budget assignment: %+v", other)
			}
		}
	}
	resolution := assessment
	resolution.BehaviorRole = "selection"
	resolution.Inputs = value.Map{"answer": value.Map{"choice": "a", "user_source": "exact-answer"}}
	if guide := boundedDevelopmentReportGuide(resolution); !strings.Contains(guide, "exact supplied choice and user_source") || strings.Contains(guide, "mode auto") {
		t.Fatal("bounded resolution lost its sourced manual selection contract")
	}
	worker := &SDKWorker{Provider: agents.Antigravity, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
	if _, _, err := worker.Prepare(context.Background(), assessment); err == nil || !strings.Contains(err.Error(), "requires verified native restrictions") {
		t.Fatalf("bounded report enabled an unsupported provider: %v", err)
	}
}
