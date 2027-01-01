package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CommitPreferenceRequest holds the run lock across validation and admission.
// Only the original controller proposal may reach the catalog writer.
func CommitPreferenceRequest(ctx context.Context, loader config.Loader, id, directory string, store preferences.Store, input value.Map, removal bool) (value.Map, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("preferences commit and remove require --request-id from a preference workflow")
	}
	root, err := loader.Locations.Path("tasks")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, "plugin-runs", id)
	unlock, err := storage.TryLockExisting(filepath.Join(path, ".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	raw, err := os.ReadFile(filepath.Join(path, "run.json"))
	if err != nil {
		return nil, err
	}
	var run record
	if decodeRecord(raw, &run) != nil || run.ID != id || run.ServicePolicy != "" || run.State != "blocked" || run.Input.Skill != "dk-workflows:dk-preferences" || run.Input.Inputs["action"] != "request" {
		return nil, errors.New("expected a blocked interactive preference request")
	}
	checkout, err := os.Stat(directory)
	if err != nil {
		return nil, err
	}
	original, err := os.Stat(run.Input.Directory)
	if err != nil || !os.SameFile(original, checkout) {
		return nil, errors.New("preference checkout changed")
	}
	repo, upstream, err := github.RepositoryContext(ctx, run.Input.Directory, "", run.Input.PR, "")
	if err != nil {
		return nil, err
	}
	w, err := tasks.OpenWorkflow(loader.Locations, id, run.Input.Directory)
	if err != nil {
		return nil, err
	}
	if err = w.ValidateLocalOriginals(ctx, loader.Locations); err != nil {
		return nil, err
	}
	var proposal value.Map
	err = w.InspectPolicies(ctx, func(state value.Map) error {
		rows := value.Obj(state["tasks"])
		task := value.Obj(rows[id])
		if state["state"] != "blocked" || task["state"] != "blocked" || value.Obj(state["go_plugin_admission"])["input_digest"] != value.MustDigest(run.Input) {
			return errors.New("preference workflow changed")
		}
		data, err := w.Outcome(task)
		if err != nil {
			return err
		}
		out, err := value.Object(data)
		if err != nil {
			return err
		}
		report := value.Obj(out["report"])
		proposal = value.Obj(report["proposal"])
		if out["id"] != id || out["complete"] != false || report["kind"] != "propose" || report["applied"] != false || proposal == nil || !value.Equal(proposal, value.Obj(run.Result["report"])["proposal"]) {
			return errors.New("missing or changed preference proposal")
		}
		dialog := ConfigurationDialog{ID: id, Skill: run.Input.Skill, Ask: run.Input.Request, Repository: repo, Upstream: upstream}
		prior, err := dialog.history(w, state)
		if err != nil {
			return err
		}
		review := value.Obj(proposal["review"])
		if review["request"] != value.MustDigest([]any{run.Input.Request, prior}) {
			return errors.New("preference request or clarifications changed")
		}
		suffix := ""
		if len(prior) > 0 {
			suffix = "-" + value.MustDigest(prior)
		}
		for _, stage := range []string{"assessment", "preference-conflicts"} {
			key := id + "/configuration/" + stage + suffix
			row := value.Obj(rows[key])
			if row["state"] != "succeeded" || value.Obj(row["consumed"])["native_receipt_required"] != true {
				return errors.New("missing native preference " + stage)
			}
			raw, err := w.Outcome(row)
			if err != nil {
				return err
			}
			child, err := value.Object(raw)
			if err != nil {
				return err
			}
			if child["id"] != key || child["complete"] != true {
				return errors.New("incomplete preference " + stage)
			}
			if review["assessment"] == value.MustDigest(child["report"]) {
				return nil
			}
		}
		return errors.New("preference review differs from the native assessment")
	})
	if err != nil {
		return nil, err
	}
	if removal {
		requested, err := store.RemovalProposal(input)
		if err != nil {
			return nil, err
		}
		changes := value.Obj(proposal["changes"])
		if !value.Equal(requested["revision"], proposal["revision"]) || len(value.List(changes["upsert"])) != 0 || !value.Equal(value.Obj(requested["changes"])["remove"], changes["remove"]) {
			return nil, errors.New("removal differs from reviewed preference IDs or revision")
		}
	} else if !value.Equal(input, proposal) {
		return nil, errors.New("preference commit differs from reviewed proposal")
	}
	return loader.CommitPreferences(ctx, id, run.Input.Directory, strings.TrimPrefix(repo, "remote:"), store, proposal)
}
