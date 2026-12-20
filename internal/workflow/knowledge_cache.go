package workflow

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/knowledgecache"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Cache delivery changes only the native prompt. The original request, selected
// records, consumed proof fingerprints and freshness checks stay intact.
func selectedCacheKnowledge(request Request) (value.Map, error) {
	raw, supplied := request.Inputs["knowledge_cache"]
	if !supplied {
		return nil, nil
	}
	enabled, ok := raw.(bool)
	if !ok {
		return nil, errors.New("inputs.knowledge_cache must be a boolean")
	}
	if !enabled || !decisionDependent(request) {
		return nil, nil
	}
	if !request.hasControllerEvidence("repository_decisions") {
		return nil, errors.New("knowledge cache requires a controller-validated repository knowledge selection")
	}
	projection := value.Obj(value.Obj(request.Inputs["repository_decisions"])["knowledge"])
	if projection == nil || !value.Text(projection["selection_fingerprint"]) {
		return nil, errors.New("knowledge cache requires a complete selected knowledge projection")
	}
	if len(value.List(projection["entries"])) == 0 {
		return nil, nil
	}
	return projection, nil
}

func (w *SDKWorker) openKnowledgeCache(ctx context.Context, request Request) (*knowledgecache.Handle, error) {
	projection, err := selectedCacheKnowledge(request)
	if err != nil || projection == nil {
		return nil, err
	}
	loc := w.Config.Locations
	if loc.Home == "" && loc.Env == nil {
		loc = storage.Default()
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	return knowledgecache.Open(ctx, filepath.Join(root, "knowledge-cache", "sdk-v1"), w.Repository, projection)
}

func (w *SDKWorker) deliverKnowledgeCache(request Request, cfg *agents.AgentConfig, payload value.Map, cache *knowledgecache.Handle) error {
	projection, err := selectedCacheKnowledge(request)
	if err != nil || projection == nil {
		return err
	}
	description, err := knowledgecache.Describe(w.Repository, projection)
	if err != nil {
		return err
	}
	tools := description.Tools()
	if cache != nil {
		if !value.Equal(cache.Identity(), description.Identity()) {
			return errors.New("knowledge cache does not match the selected projection")
		}
		tools = cache.Tools()
	}
	for _, tool := range tools {
		for _, existing := range cfg.Tools {
			if existing.Name == tool.Name {
				return errors.New("knowledge cache tool name conflicts with an assigned tool")
			}
		}
	}
	cfg.Tools = append(cfg.Tools, tools...)
	cfg.Instructions += " " + description.Instructions()
	inputs := value.Merge(request.Inputs, value.Map{})
	selected := value.Obj(inputs["repository_decisions"])
	knowledge := value.Obj(selected["knowledge"])
	delete(knowledge, "entries")
	knowledge["delivery"] = description.Identity()
	payload["inputs"] = inputs
	return nil
}
