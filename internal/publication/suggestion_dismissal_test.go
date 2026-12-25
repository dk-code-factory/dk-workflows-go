package publication

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type findingFixture struct {
	state  value.Map
	writes int
	lost   bool
}

func (f *findingFixture) Inspect(context.Context, github.Pull, github.Suggestion) (value.Map, error) {
	return value.Clone(f.state).(value.Map), nil
}
func (f *findingFixture) Dismiss(_ context.Context, _ github.Pull, _ github.Suggestion, expected value.Map, reason, note string) error {
	if !value.Equal(f.state, expected) || note == "" {
		return errors.New("finding changed")
	}
	f.writes++
	f.state["is_dismissed"] = true
	f.state["dismissal_reason"] = reason
	f.state["dismissed_by"] = "user7"
	if f.lost {
		return errors.New("lost response")
	}
	return nil
}
func newFinding() *findingFixture {
	return &findingFixture{state: value.Map{"automated_id": "255328639", "source": "code_quality", "is_dismissed": false, "viewer_can_dismiss": true, "dismissal_reason": nil, "dismissed_by": nil, "dismissal_options": []any{"WONT_FIX", "FALSE_POSITIVE"}, "actor": value.Map{"id": 7, "login": "user7"}}}
}
func TestDismissalRecoveryNeverResends(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint(lost), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newSuggestionFixture()
			p := f.publisher()
			w := newFinding()
			w.lost = lost
			p.Web = w
			j := journal(t)
			actions := SuggestionActions{Publisher: p, Journal: j}
			snapshot, err := p.InspectSuggestion(ctx, suggestionPR, 4902140698)
			if err != nil {
				t.Fatal(err)
			}
			input := value.Map{"comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "The existing contract is intentional.", "dismissal_reason": "WONT_FIX"}
			result, err := actions.Execute(ctx, "dismiss", suggestionPR, input)
			if lost && err == nil || !lost && err != nil {
				t.Fatal(result, err)
			}
			input["head"] = nil
			result, err = actions.Execute(ctx, "dismiss", suggestionPR, input)
			if err != nil || result["status"] != "verified" || value.Obj(result["receipt"])["dismissed"] != true || value.Obj(result["receipt"])["resolution_note_verified"] != false || w.writes != 1 || f.writes != 0 {
				t.Fatal(result, err, w.writes)
			}
			f.allowed = false
			if _, err = actions.Execute(ctx, "reconcile", suggestionPR, value.Map{"operation": result["operation"]}); err == nil {
				t.Fatal("permission withdrawal ignored")
			}
		})
	}
}
func TestDismissalRequiresOriginalFindingPermissionAndActor(t *testing.T) {
	t.Parallel()
	for _, change := range []func(*findingFixture){func(w *findingFixture) { w.state["actor"] = value.Map{"id": 8, "login": "user8"} }, func(w *findingFixture) { w.state["viewer_can_dismiss"] = false }, func(w *findingFixture) { w.state["is_dismissed"] = true }, func(w *findingFixture) { w.state["dismissal_options"] = []any{} }} {
		f := newSuggestionFixture()
		p := f.publisher()
		w := newFinding()
		change(w)
		p.Web = w
		snapshot, err := p.InspectSuggestion(context.Background(), suggestionPR, 4902140698)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = p.Prepare(context.Background(), value.Map{"kind": "dismiss-suggestion", "pr": suggestionPR, "comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "Reviewed."})
		if err == nil || w.writes != 0 {
			t.Fatal(err)
		}
	}
}
func TestDismissalPolicyIsExplicitOptIn(t *testing.T) {
	t.Parallel()
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	for _, owner := range []string{"dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review"} {
		if err := ConfigAuthorization(l, owner, "github.com/o/r", "", nil)(context.Background(), "dismiss-suggestion", nil); err == nil {
			t.Fatal("default allowed dismissal")
		}
		if err := ConfigAuthorization(l, owner, "github.com/o/r", "", value.Map{"permissions": value.Map{"dismiss_suggestions": true}})(context.Background(), "dismiss-suggestion", nil); err != nil {
			t.Fatal(err)
		}
	}
	path, _ := l.ScopePath("")
	if err := storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}}); err != nil {
		t.Fatal(err)
	}
	if err := SuggestionCIValidation(l, "github.com/o/r", "", nil)(context.Background(), value.Map{"validation": "ci"}); err == nil {
		t.Fatal("saved local validation bypassed")
	}
}

func TestSuggestionDispatchRefusalLeavesNoPendingIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, kind := range []string{"commit-suggestion", "dismiss-suggestion"} {
		f, j := newSuggestionFixture(), journal(t)
		p := f.publisher()
		web := newFinding()
		var path string
		if kind == "commit-suggestion" {
			p, path = prepareSuggestion(t, f, j, true)
		} else {
			p.Web = web
			snapshot, err := p.InspectSuggestion(ctx, suggestionPR, 4902140698)
			if err != nil {
				t.Fatal(err)
			}
			op, err := (SuggestionActions{Publisher: p, Journal: j}).Execute(ctx, "prepare-dismiss", suggestionPR, value.Map{"comment_id": 4902140698, "reason": "Reviewed.", "source_hash": snapshot["source_hash"]})
			if err != nil {
				t.Fatal(err)
			}
			path = value.String(op["operation"])
		}
		p.Authorize = func(context.Context, string, value.Map) error {
			op, err := j.Load(path)
			if err != nil {
				return err
			}
			if op["status"] == "pending" {
				return errors.New("permission changed before dispatch")
			}
			return nil
		}
		if _, err := j.Execute(ctx, path, p, false); err == nil {
			t.Fatal("permission change ignored")
		}
		op, err := j.Load(path)
		if err != nil || op["status"] != "not_applied" || op["pre_dispatch_stop"] != op["request_hash"] || f.writes != 0 || web.writes != 0 {
			t.Fatal("local refusal left uncertain effect", kind, op, err)
		}
	}
}
