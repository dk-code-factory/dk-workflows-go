package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFinalizerVerification(t *testing.T) {
	t.Parallel()
	candidate := value.Map{"answer": "The parser now preserves bytes."}
	for _, test := range []struct {
		name      string
		change    func(value.Map)
		wantError bool
	}{
		{"verified", func(value.Map) {}, false},
		{"negative", func(m value.Map) { m["verified"] = false }, true},
		{"missing verification", func(m value.Map) { delete(m, "verified") }, true},
		{"another candidate", func(m value.Map) { m["candidate_digest"] = "another-report" }, true},
		{"missing references", func(m value.Map) { delete(m, "references") }, true},
		{"empty references", func(m value.Map) { m["references"] = []any{} }, true},
		{"blank reference", func(m value.Map) { m["references"] = []any{"source", " "} }, true},
		{"untyped references", func(m value.Map) { m["references"] = "source" }, true},
		{"finding", func(m value.Map) { m["findings"] = []any{value.Map{"description": "Unfixed"}} }, true},
		{"concern", func(m value.Map) { m["concerns"] = []any{"Unverified"} }, true},
		{"malformed concerns", func(m value.Map) { m["concerns"] = "Unverified" }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			report := value.Map{"verified": true, "candidate_digest": value.MustDigest(candidate), "references": []any{"parser.go"}, "findings": []any{}, "concerns": []any{}}
			test.change(report)
			if err := validateFinalizerVerification(report, candidate); (err != nil) != test.wantError {
				t.Fatalf("verification error = %v, want error %t", err, test.wantError)
			}
		})
	}
}

func TestDescriptionFields(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		fields      any
		title, body bool
		wantError   string
	}{
		{"both", value.Map{"title": "Fix parser", "body": "Fixes #7\n"}, true, true, ""},
		{"title only", value.Map{"title": "Fix parser"}, true, false, ""},
		{"empty body", value.Map{"body": ""}, false, true, ""},
		{"neither", value.Map{}, false, false, ""},
		{"missing fields", nil, true, true, "actual selected fields"},
		{"missing title", value.Map{"body": "Description"}, true, true, "field missing"},
		{"missing body", value.Map{"title": "Title"}, true, true, "field missing"},
		{"disabled title", value.Map{"title": "Title"}, false, false, "disabled field"},
		{"disabled body", value.Map{"body": "Body"}, false, false, "disabled field"},
		{"unknown field", value.Map{"labels": "bug"}, false, false, "disabled field"},
		{"empty title", value.Map{"title": ""}, true, false, "invalid proposed"},
		{"blank title", value.Map{"title": " "}, true, false, "invalid proposed"},
		{"multiline title", value.Map{"title": "Title\nExtra"}, true, false, "invalid proposed"},
		{"carriage return", value.Map{"title": "Title\rExtra"}, true, false, "invalid proposed"},
		{"nontext title", value.Map{"title": 7}, true, false, "invalid proposed"},
		{"null body", value.Map{"body": nil}, false, true, "invalid proposed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateDescriptionFields(value.Map{"fields": test.fields}, value.Map{"update_title": test.title, "update_body": test.body})
			if test.wantError == "" && err != nil || test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("description error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestControllerFinalizerProof(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, skill string
		out         Outcome
		wantError   bool
	}{
		{"current validation", config.ValidationSkill, Outcome{Report: value.Map{"validation": value.Map{"inputs_current": true}}}, false},
		{"stale validation", config.ValidationSkill, Outcome{Complete: true}, true},
		{"live CI", "dk-workflows:dk-ci", Outcome{LiveCheck: "ci"}, false},
		{"cached CI success", "dk-workflows:dk-ci", Outcome{Complete: true, Reused: true}, true},
		{"catalogue alone cannot settle PR decisions", "dk-workflows:dk-pr-decisions", Outcome{Report: value.Map{"coverage_complete": true, "catalog_snapshot": "catalog"}}, true},
		{"partial decisions", "dk-workflows:dk-pr-decisions", Outcome{Report: value.Map{"catalog_snapshot": "catalog"}}, true},
		{"missing catalogue", "dk-workflows:dk-pr-decisions", Outcome{Report: value.Map{"coverage_complete": true}}, true},
		{"unknown controller", "dk-workflows:dk-config", Outcome{Complete: true}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := validateControllerFinalizer(test.skill, test.out); (err != nil) != test.wantError {
				t.Fatalf("controller proof error = %v, want error %t", err, test.wantError)
			}
		})
	}
}

func TestUnknownFinalizerStopsBeforeDependencies(t *testing.T) {
	t.Parallel()
	// Deliberately empty dependencies: rejecting this selection must not start
	// a worker, inspect Git or fetch feedback, even when an earlier task succeeded.
	r := Runtime{Effects: &tasks.Store{}, Workspace: &gitstate.Workspace{}}
	request := Request{ID: "unknown", development: &developmentAuthority{}, Invocation: config.Invocation{Skill: "dk-workflows:dk-config"}}
	out, err := r.selectedFinalizer(context.Background(), request)
	if err == nil || out.Complete || !strings.Contains(err.Error(), "no verified finalizer completion contract") {
		t.Fatal(out, err)
	}
}
