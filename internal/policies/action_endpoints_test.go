package policies

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestUnknownEffectsStayUnknownWithIntermediateSteps(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, _ := reportActionFixture(t)
	a.Paths, a.Changes = []string{"protected"}, nil
	for _, step := range [][]Change{{}, {{Path: "other", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}}} {
		a.Steps = [][]Change{step}
		if err := a.Validate(); err != nil {
			t.Fatal(err)
		}
		if a.Effects() != nil || CheckAction(t.Context(), w, p, r, c, a) == nil {
			t.Fatal("partial steps replaced unknown final effects")
		}
	}
}

func TestRequiredActionPermitChecksSelectedOriginal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, w, p, c, a, first := reportActionFixture(t)
	other := a
	other.Evidence = value.Hash([]byte("different action"))
	if err := CheckAction(ctx, w, p, r, c, other); err == nil {
		t.Fatal("missing second question")
	}
	state, err := Read(ctx, w)
	if err != nil || len(state.Questions) != 2 {
		t.Fatal(state, err)
	}
	for _, q := range state.Questions {
		if err = AnswerQuestion(ctx, w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit these bytes", Interpretation: "Permit these bytes", Permit: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Remove(answerPath(w, first)); err != nil {
		t.Fatal(err)
	}
	if _, err = RequiredActionPermit(ctx, w, p, r, c, other, first.Policy); err != nil {
		t.Fatal("unrelated original revoked permit", err)
	}
	if _, err = RequiredActionPermit(ctx, w, p, r, c, a, first.Policy); err == nil {
		t.Fatal("missing selected original allowed action")
	}
}

func TestRenameTransitionsPreserveExactEndpoints(t *testing.T) {
	t.Parallel()
	h := value.Hash([]byte("old"))
	next := value.Hash([]byte("new"))
	for _, scenario := range []string{"file-to-directory", "directory-to-file", "rename-and-replace"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			r := Resolver{Directory: t.TempDir()}
			path := func(name string) string { return filepath.Join(r.Directory, name) }
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			from, to := "file", "file/index"
			if scenario == "directory-to-file" {
				from, to = to, from
				check(os.Mkdir(path("file"), 0755))
			} else if scenario == "rename-and-replace" {
				to = "other"
			}
			check(os.WriteFile(path(from), []byte("old"), 0600))
			effects := []Change{{Kind: "rename", PreviousPath: from, Path: to, Before: h, After: h, BeforeMode: 0600, AfterMode: 0600}}
			if scenario == "rename-and-replace" {
				effects = append(effects, Change{Kind: "add", Path: from, After: next, AfterMode: 0600})
			}
			c := Context{Effects: effects}
			before, err := r.observeActionSources(c)
			check(err)
			b := Binding{Policy: Policy{ID: "gate"}}
			transition := &ActionTransition{effects: effects, original: map[string]*SourceObservations{"gate": before}}
			r.actionTransition = transition
			verify := func() error {
				now, err := r.observeActionSources(c)
				if err != nil {
					return err
				}
				_, err = transition.observed(b, now)
				return err
			}
			check(os.Remove(path(from)))
			switch scenario {
			case "directory-to-file":
				check(verify())
				check(os.Remove(path("file")))
			case "file-to-directory":
				check(os.Mkdir(path("file"), 0755))
				check(os.Chmod(path("file"), 0755))
			case "rename-and-replace":
				check(os.WriteFile(path(from), []byte("new"), 0600))
			}
			check(os.WriteFile(path(to), []byte("old"), 0600))
			check(verify())
			check(os.WriteFile(path(to), []byte("foreign"), 0600))
			if err := verify(); err == nil {
				t.Fatal("unauthorized postimage accepted")
			}
		})
	}
}

func TestRecursiveGlobRetainsPhysicalDescendants(t *testing.T) {
	t.Parallel()
	r := Resolver{Directory: t.TempDir()}
	for _, dir := range []string{"src", "real/sub"} {
		if err := os.MkdirAll(filepath.Join(r.Directory, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../real", filepath.Join(r.Directory, "src/link")); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"src/**", "src/**/*.go", "src/**/sub/*.go"} {
		selectors, err := r.resolveSelectors(t.Context(), []decisions.Selector{{Kind: "glob", Path: pattern}}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		c := Context{Paths: []string{"real/deep/sub/file.go"}}
		if !Matches(Policy{Scope: Scope{Paths: selectors}}, c) || Matches(Policy{Scope: Scope{Exclusions: selectors}}, c) {
			t.Fatal("lost physical match", pattern, selectors)
		}
		if Matches(Policy{Scope: Scope{Paths: selectors}}, Context{Paths: []string{"unrelated/file.go"}}) {
			t.Fatal("broadened selector", pattern, selectors)
		}
	}
}
