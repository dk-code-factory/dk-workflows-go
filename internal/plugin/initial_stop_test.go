package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInitialPublicationStopInspectsEveryErrorBranch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"terminal-last", "terminal-first", "wrapped-join", "unavailable", "ordinary-text"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			id := tasks.ID()
			control, err := tasks.CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, id, "")
			if err != nil {
				t.Fatal(err)
			}
			publication := &InitialPublication{Version: 1, Base: "main", Title: "Repair parser", Body: "Fixes #7"}
			unavailable := &github.LifecycleError{Code: "lifecycle_unavailable", Err: errors.New("read failed")}
			terminal := &github.LifecycleError{Code: "pr_closed"}
			var cause error
			switch scenario {
			case "terminal-last":
				cause = errors.Join(unavailable, terminal)
			case "terminal-first":
				cause = errors.Join(terminal, unavailable)
			case "wrapped-join":
				cause = fmt.Errorf("selected stage: %w", errors.Join(unavailable, fmt.Errorf("child: %w", terminal)))
			case "unavailable":
				cause = unavailable
			case "ordinary-text":
				cause = errors.New("pr_closed: ordinary diagnostic is not lifecycle evidence")
			}
			observed := InitialPublicationStop(ctx, control, id, publication, cause)
			if !errors.Is(observed, cause) {
				t.Fatal("observation lost original failure", observed)
			}
			if scenario != "ordinary-text" && !errors.Is(observed, unavailable) {
				t.Fatal("observation lost unavailable failure", observed)
			}
			stop := CheckInitialPublicationStop(ctx, control, id, publication)
			want := scenario != "unavailable" && scenario != "ordinary-text"
			if want && (stop == nil || !strings.Contains(stop.Error(), "original initial publication stopped")) || !want && stop != nil {
				t.Fatal("terminal evidence classification changed", scenario, stop)
			}
		})
	}
}

func TestManualDevelopmentStopPreservesAuthorityAndLegacyBinding(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"same", "permission", "admission", "association", "legacy", "damaged", "missing-admission", "missing-profile"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			id := tasks.ID()
			control, err := tasks.CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, id, "")
			if err != nil {
				t.Fatal(err)
			}
			original := Input{Development: &DevelopmentOptions{LinkPR: true}, SelectedDevelopment: &DevelopmentAdmission{Version: 1, InputDigest: strings.Repeat("a", 64)}, LinkedRepository: "github.com/o/r", LinkedPR: "https://github.com/o/r/pull/9"}
			if change == "missing-profile" {
				original.DecisionPolicies = &policies.Admission{}
				if err := CheckDevelopmentIterationStop(ctx, control, id, original); err == nil || !strings.Contains(err.Error(), "permission profile unavailable") {
					t.Fatal("missing original profile manufactured first-continuation authority", err)
				}
				return
			}
			if err := CheckDevelopmentIterationStop(ctx, control, id, original); err != nil {
				t.Fatal("valid manual association required initial publication opt-in", err)
			}
			terminal := &github.LifecycleError{Code: "pr_closed"}
			if !errors.Is(DevelopmentIterationStop(ctx, control, id, original, terminal), terminal) {
				t.Fatal("manual stop lost actual typed terminal cause")
			}
			var before value.Map
			if err := control.InspectPolicies(ctx, func(m value.Map) error {
				before = value.Obj(value.Clone(m["go_initial_publication_stop"]))
				return nil
			}); err != nil || !value.Equal(before["version"], 2) {
				t.Fatal(before, err)
			}
			switch change {
			case "permission":
				original.Development.LinkPR = false
			case "admission":
				original.SelectedDevelopment.InputDigest = strings.Repeat("b", 64)
			case "association":
				original.LinkedPR = "https://github.com/o/r/pull/10"
			case "legacy":
				original.Development.InitialPublication = &InitialPublication{Version: 1, Base: "main", Title: "Parser", Body: "Fixes #7"}
			case "damaged":
				if err := control.PolicyControl(ctx, func(m value.Map) error {
					value.Obj(m["go_initial_publication_stop"])["foreign"] = "preserve"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			case "missing-admission":
				original.SelectedDevelopment = nil
			}
			stop := CheckDevelopmentIterationStop(ctx, control, id, original)
			if stop == nil || change == "same" && !strings.Contains(stop.Error(), "original development iteration stopped") {
				t.Fatal("restoration or changed authority erased manual stop", change, stop)
			}
			if err := control.InspectPolicies(ctx, func(m value.Map) error {
				after := value.Obj(value.Clone(m["go_initial_publication_stop"]))
				if change == "damaged" {
					delete(after, "foreign")
				}
				if !value.Equal(before, after) {
					return errors.New("stop inspection normalized original binding")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
