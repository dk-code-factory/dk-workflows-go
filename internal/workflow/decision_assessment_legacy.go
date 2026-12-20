package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// RetainedReconciliations reads only completed native results for the immediate
// prior revision. It never asks the current runtime to reuse or rerun an old task.
func (w *DecisionInvestigator) RetainedReconciliations(ctx context.Context, prior decisions.Decision, commit string) ([]value.Map, bool, error) {
	store, err := tasks.NewRepository(w.Locations, w.Store.Repository, w.Directory)
	if err != nil {
		return nil, false, err
	}
	manifest, err := store.Read()
	if err != nil {
		return nil, false, err
	}
	entries := value.Obj(manifest["entries"])
	previousVerify := investigationID("verify", value.Map{"decision": prior})
	key := tasks.Key(store.Subject, previousVerify, config.RepoDecisions, value.Map{})
	originalActive := value.Obj(entries[key])["claim"] != nil
	priorBytes, err := json.Marshal(prior)
	if err != nil {
		return nil, false, err
	}
	priorInput, err := value.Object(priorBytes)
	if err != nil {
		return nil, false, err
	}
	var reports []value.Map
	for _, raw := range entries {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		entry := value.Obj(raw)
		components := value.Obj(entry["components"])
		task := value.String(value.Obj(components["task"])["id"])
		if !strings.HasPrefix(task, "repo-decisions/reconcile/") || value.Obj(components["skill"])["identity"] != config.RepoDecisions {
			continue
		}
		investigation := value.Obj(value.Obj(components["inputs"])["investigation"])
		hash := value.String(investigation["sha256"])
		if len(hash) != 64 || strings.Trim(hash, "0123456789abcdef") != "" {
			return nil, false, errors.New("invalid retained reconciliation input digest")
		}
		data, err := os.ReadFile(filepath.Join(store.Root, "inputs", hash+".json"))
		if err != nil || value.Hash(data) != hash {
			return nil, false, errors.New("missing or damaged original reconciliation input")
		}
		record, err := value.Object(data)
		if err != nil {
			return nil, false, err
		}
		input := value.Obj(record["input"])
		if record["phase"] != "reconcile" || input["current_commit"] != commit || !value.Equal(input["decision"], priorInput) {
			continue
		}
		if investigationID("reconcile", input) != task || tasks.Key(store.Subject, task, config.RepoDecisions, value.Map{}) != entry["key"] {
			return nil, false, errors.New("retained reconciliation does not match its assignment")
		}
		saved, err := store.CompletedNativeReport(entry)
		if err != nil {
			return nil, false, err
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil {
			return nil, false, err
		}
		decode := parseReport
		if value.Obj(components["native_review"])["skill_version"] == tasks.StructuredInvestigationVersion {
			decode = decodeClaudeCandidateReview
		}
		report, err := decode(string(original))
		if err != nil || !value.Equal(report, saved["normalized"]) {
			return nil, false, errors.New("retained reconciliation report differs from its original receipt")
		}
		reports = append(reports, report)
	}
	return reports, originalActive, nil
}
