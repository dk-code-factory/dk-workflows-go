package decisions

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var ToolNames = []string{"search_decisions", "get_decision", "resolve_decision_context", "search_knowledge", "get_knowledge", "resolve_knowledge_context"}

// ToolSchema is shared verbatim by MCP and restricted worker tools.
func ToolSchema(name string) value.Map {
	str := value.Map{"type": "string"}
	list := value.Map{"type": "array", "items": str, "maxItems": 1000}
	props := value.Map{"directory": str, "snapshot": str, "pr": str}
	if name == "get_decision" || name == "get_knowledge" {
		props["id"] = str
		props["continuation"] = str
	} else {
		for _, k := range []string{"paths", "old_paths", "directories", "areas", "area_assertions"} {
			props[k] = list
		}
		for _, k := range []string{"revision", "query", "branch", "version", "pr", "continuation"} {
			props[k] = str
		}
		props["intersection"] = value.Map{"type": "boolean"}
		props["conditions"] = value.Map{"type": "object", "additionalProperties": value.Map{"type": "boolean"}}
		props["semantic_budget"] = value.Map{"type": "integer", "minimum": 1, "maximum": 64}
	}
	return value.Map{"type": "object", "properties": props, "required": []string{"directory"}, "additionalProperties": false}
}

// ReadContext binds worker reads to their controller's catalog and policy.
// Standalone tools infer repository and upstream from the checkout and PR.
type ReadContext struct {
	Repository string
	Upstream   string
	PR         string
	Policy     *Policy
}

func Open(ctx context.Context, loc storage.Locations, directory string) (*Store, error) {
	return openContext(ctx, loc, directory, ReadContext{})
}
func openContext(ctx context.Context, loc storage.Locations, directory string, scope ReadContext) (*Store, error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("absolute checkout directory required")
	}
	repo, upstream, err := github.RepositoryContext(ctx, directory, scope.Repository, scope.PR, scope.Upstream)
	if err != nil {
		return nil, err
	}
	s, err := New(loc, repo, directory)
	if err != nil {
		return nil, err
	}
	s.Upstream = upstream
	settings, err := (config.Loader{Locations: loc}).Effective(config.RepoDecisions, s.Repository, upstream, nil)
	if err != nil {
		return nil, err
	}
	policy, err := json.Marshal(settings.Options["authority"])
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(policy, &s.Policy); err != nil {
		return nil, err
	}
	if scope.Policy != nil {
		s.Policy = *scope.Policy
	}
	return s, nil
}
func ReadTool(ctx context.Context, loc storage.Locations, name string, raw json.RawMessage) (value.Map, error) {
	return ReadToolWithMatcher(ctx, loc, name, raw, nil)
}
func ReadToolWithMatcher(ctx context.Context, loc storage.Locations, name string, raw json.RawMessage, matcher func(*Store) SemanticMatcher) (value.Map, error) {
	var q Query
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	return ReadToolInContext(ctx, loc, name, raw, ReadContext{PR: q.PR}, matcher)
}

func ReadToolInContext(ctx context.Context, loc storage.Locations, name string, raw json.RawMessage, scope ReadContext, matcher func(*Store) SemanticMatcher) (value.Map, error) {
	var q Query
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	q.PR = scope.PR
	s, err := openContext(ctx, loc, q.Directory, scope)
	if err != nil {
		return nil, err
	}
	if matcher != nil {
		s.Semantic = matcher(s)
	}
	if name == "get_decision" || name == "get_knowledge" {
		var p struct{ ID, Snapshot, Continuation string }
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if name == "get_knowledge" {
			return s.GetKnowledge(p.ID, p.Snapshot, p.Continuation, scope.PR)
		}
		return s.Get(p.ID, p.Snapshot, p.Continuation)
	}
	switch name {
	case "search_knowledge":
		return s.SearchKnowledge(q)
	case "resolve_knowledge_context":
		q, err = s.PopulateCommitContext(ctx, q.Directory, q)
		if err != nil {
			return nil, err
		}
		result, _, err := s.ConsumeKnowledge(q)
		return result, err
	case "search_decisions":
		return s.SearchContext(ctx, q)
	case "resolve_decision_context":
		q, err = s.PopulateCommitContext(ctx, q.Directory, q)
		if err != nil {
			return nil, err
		}
		return s.ResolveContext(ctx, q)
	}
	return nil, errors.New("unknown decision tool")
}
