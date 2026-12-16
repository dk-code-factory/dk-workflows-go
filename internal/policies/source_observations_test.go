package policies

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionSourceObservationsRejectPartialHistoryWithoutRepinning(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing", "partial", "null", "newer"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			r, w, p, c, a, q := reportActionFixture(t)
			path := filepath.Join(w.Root, "control.json")
			record, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			scope := value.Obj(value.Obj(value.Obj(value.Obj(record["go_decision_policies"])["questions"])[q.ID])["scope"])
			switch damage {
			case "missing":
				delete(scope, "observed_sources")
			case "partial":
				delete(value.Obj(scope["observed_sources"]), "entries")
			case "null":
				value.Obj(scope["observed_sources"])["entries"] = nil
			case "newer":
				value.Obj(scope["observed_sources"])["version"] = 2
			}
			if err = storage.Write(path, record); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if _, err = Read(context.Background(), w); err == nil {
				t.Fatal("partial/newer observations became known current evidence")
			}
			if err = CheckAction(context.Background(), w, p, r, c, a); err == nil {
				t.Fatal("effect repinned lost observations")
			}
			if err = AnswerQuestion(context.Background(), w, r, Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err == nil {
				t.Fatal("answer repaired lost observation authority")
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("failed read/admission rewrote original history")
			}
		})
	}
}

func TestDecisionSourceObservationsAreCurrentControllerFacts(t *testing.T) {
	t.Parallel()
	r, w, p, c, a, q := reportActionFixture(t)
	c.ObservedSources = &SourceObservations{Version: 99, Entries: []SourceObservation{{Path: "foreign", Physical: "foreign", Hash: value.Hash([]byte("forged")), Exists: true, Mode: 0777}}}
	if err := CheckAction(context.Background(), w, p, r, c, a); err == nil {
		t.Fatal("caller observation granted permission")
	}
	state, err := Read(context.Background(), w)
	if err != nil || len(state.Questions) != 1 || !value.Equal(state.Questions[q.ID].Scope.ObservedSources, q.Scope.ObservedSources) {
		t.Fatal("caller evidence replaced controller observations", state, err)
	}
	answer := Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}
	if err = AnswerQuestion(context.Background(), w, r, answer); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "protected"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	// Identical historical submissions still recheck governing authority, while
	// preserving idempotence after the accepted effect changed its before-state.
	if err = AnswerQuestion(context.Background(), w, r, answer); err != nil {
		t.Fatal("post-effect original answer lost idempotence", err)
	}
	if err = CheckAction(context.Background(), w, p, r, c, a); err == nil {
		t.Fatal("changed local facts reused historical permission")
	}
	state, err = Read(context.Background(), w)
	if err != nil || len(state.Questions) != 2 || !value.Equal(state.Questions[q.ID].Scope.ObservedSources, q.Scope.ObservedSources) {
		t.Fatal("changed source repinned or deleted original question", state, err)
	}
}

func TestDecisionSourceObservationsTopologyRequiresOriginalAncestor(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"exact", "missing-deletion", "unrelated-deletion", "alias"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "a")
			if kind == "alias" {
				if e := os.WriteFile(filepath.Join(dir, "real"), []byte("actual current parent"), 0600); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink("real", path); e != nil {
					t.Fatal(e)
				}
			} else {
				if e := os.WriteFile(path, []byte("actual current parent"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			effects := []Change{{Path: "a", Kind: "delete", Before: value.Hash([]byte("remote committed preimage")), BeforeMode: 0644}, {Path: "a/b", Kind: "add", After: value.Hash([]byte("future child")), AfterMode: 0644}}
			if kind == "missing-deletion" {
				effects = effects[1:]
			}
			if kind == "unrelated-deletion" {
				effects[0].Path = "elsewhere"
			}
			observed, e := (Resolver{Directory: dir}).observeActionSources(Context{Boundary: "stage", Effects: effects})
			if kind != "exact" {
				if e == nil {
					t.Fatal("unproven/aliased file parent became empty source", kind, observed)
				}
				return
			}
			if e != nil || len(observed.Entries) != 2 || observed.Entries[0].Hash != value.Hash([]byte("actual current parent")) || observed.Entries[0].Mode != 0600 || observed.Entries[1].Exists {
				t.Fatal("remote intended content replaced actual ancestor attribution", observed, e)
			}
		})
	}
}
