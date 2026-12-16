package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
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
