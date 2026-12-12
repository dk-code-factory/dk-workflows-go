package decisions

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var ToolNames = []string{"search_decisions", "get_decision", "resolve_decision_context"}

// ToolSchema is shared verbatim by MCP and restricted worker tools.
func ToolSchema(name string) value.Map {
	str := value.Map{"type": "string"}
	list := value.Map{"type": "array", "items": str, "maxItems": 1000}
	props := value.Map{"directory": str, "snapshot": str}
	if name == "get_decision" {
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
func Open(ctx context.Context, loc storage.Locations, directory string) (*Store, error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("absolute checkout directory required")
	}
	repo, _, err := github.RepositoryContext(ctx, directory, "", "", "")
	if err != nil {
		return nil, err
	}
	return New(loc, repo, directory)
}
func ReadTool(ctx context.Context, loc storage.Locations, name string, raw json.RawMessage) (value.Map, error) {
	return ReadToolWithMatcher(ctx, loc, name, raw, nil)
}
func ReadToolWithMatcher(ctx context.Context, loc storage.Locations, name string, raw json.RawMessage, matcher func(*Store) SemanticMatcher) (value.Map, error) {
	var q Query
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	s, err := Open(ctx, loc, q.Directory)
	if err != nil {
		return nil, err
	}
	settings, err := (config.Loader{Locations: loc}).Effective(config.RepoDecisions, s.Repository, "", nil)
	if err != nil {
		return nil, err
	}
	policy, _ := json.Marshal(settings.Options["authority"])
	if err = json.Unmarshal(policy, &s.Policy); err != nil {
		return nil, err
	}
	if matcher != nil {
		s.Semantic = matcher(s)
	}
	if name == "get_decision" {
		var p struct{ ID, Snapshot, Continuation string }
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.Get(p.ID, p.Snapshot, p.Continuation)
	}
	switch name {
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
