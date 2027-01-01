package tasks

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func alternativeLabel(key string) string {
	suffix, ok := strings.CutPrefix(key, "architecture")
	if !ok {
		return key
	}
	switch suffix {
	case "", "_evidence", "_current_pr", "_request", "_contract", "_guidance", "_prompt", "_applicability", "_assessment", "_comparison", "_impact", "_selection", "_alignment", "_verification":
		return "alternatives" + suffix
	}
	if strings.HasPrefix(suffix, "_governing_") {
		return "alternatives" + suffix
	}
	return key
}

// Translate only exact paths under an explicitly identified distribution.
// Nothing is loaded or executed from that tree.
func bundledAlternativePaths(root, provider string) map[string]string {
	paths := map[string]string{}
	add := func(old, next string) { paths[filepath.Join(root, old)] = filepath.Join(root, next) }
	add("runtime/architecture.py", "runtime/alternatives.py")
	add("docs/architecture-review.md", "docs/alternatives-review.md")
	for _, host := range []string{"claude", "codex"} {
		base := host + "/skills/"
		for _, old := range []string{"dk-architecture-review", "dk-pr-review-architect", "dk-issue-implementation-alternatives", "dk-pr-assessment"} {
			current := config.CanonicalSkill("dk-workflows:" + old)
			if old == "dk-pr-assessment" {
				current = provider
			}
			for _, file := range []string{"", "SKILL.md", "config.json", "config.schema.json"} {
				target := filepath.Join(base, strings.TrimPrefix(current, "dk-workflows:"), file)
				if old == "dk-pr-assessment" && file == "SKILL.md" {
					target = "runtime/pr_assessment.py"
				}
				add(filepath.Join(base, old, file), target)
			}
		}
	}
	return paths
}

// CompatibleDescriptor projects a managed definition without changing the
// retained record, historical claims or any prose in its values.
func CompatibleDescriptor(item value.Map, root string) (value.Map, error) {
	if item == nil || value.Obj(item["definition"]) == nil {
		return nil, errors.New("task definition required")
	}
	if root != "" && (!filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) == root) {
		return nil, errors.New("expected a normalized absolute distribution directory")
	}
	result := value.Clone(item).(value.Map)
	if result["kind"] == "architecture" {
		result["kind"] = "alternatives"
	}
	if opts := value.Obj(result["options"]); opts != nil {
		normalized, err := config.AlternativeOwnerOptions(opts)
		if err != nil {
			return nil, err
		}
		result["options"] = normalized
	}
	d := value.Obj(result["definition"])
	provider := "dk-workflows:dk-pr-alternatives"
	if result["skill"] == fixOwner {
		provider = "dk-workflows:dk-issue-alternatives"
	}
	if identity, ok := d["skill_identity"].(string); ok {
		d["skill_identity"] = config.CanonicalSkill(identity)
		if result["kind"] == "assessed-alternatives" && result["stage"] == "assessment" && identity == "dk-workflows:dk-pr-assessment" {
			d["skill_identity"] = provider
		}
	}
	for _, field := range []string{"options", "inputs", "resources"} {
		m := value.Obj(d[field])
		for key, v := range m {
			next := alternativeLabel(key)
			if next == key {
				continue
			}
			if current, exists := m[next]; exists && !value.Equal(current, v) {
				return nil, errors.New("conflicting alternatives descriptor labels: " + key)
			}
			m[next] = v
			delete(m, key)
		}
	}
	if root != "" {
		paths := bundledAlternativePaths(root, provider)
		for _, field := range []string{"instructions", "resources"} {
			m := value.Obj(d[field])
			for k, v := range m {
				if replacement, ok := paths[value.String(v)]; ok {
					m[k] = replacement
				}
			}
		}
	}
	return result, nil
}
