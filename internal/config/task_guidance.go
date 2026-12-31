package config

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// TaskGuidance is the selected repository guidance at one capture boundary.
// Paths name both excluded entries and their resolved targets.
type TaskGuidance struct {
	Binding  value.Map
	Excluded map[string]bool
}

func (l Loader) TaskGuidance(ctx context.Context, directory, repository string) (TaskGuidance, error) {
	var result TaskGuidance
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if err != nil {
		return result, err
	}
	defer release()
	root, err := guidanceRoot(ctx, directory)
	if err != nil {
		return result, err
	}
	path, err := l.admissionPath(repository, "instruction-sources")
	if err != nil {
		return result, err
	}
	inventory := SetupInventory{Policy: SourcePolicy{"all", []string{}, []string{}}, Complete: true}
	raw, err := storage.Read(path)
	if err == nil {
		inventory.Policy, err = decodeSourcePolicy(repository, raw)
		if err != nil {
			return result, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if err = inventory.discoverGuidance(ctx, root, false, &SetupWork{}); err != nil {
		return result, err
	}
	if len(inventory.Unresolved) > 0 {
		return result, errors.New("repository instruction sources unavailable")
	}
	if len(inventory.Sources) == 0 && raw["policy"] == nil {
		return result, nil
	}
	selected := value.Map{}
	result.Excluded = map[string]bool{}
	for _, source := range inventory.Sources {
		if source.Selected {
			selected[source.Path] = source.Fingerprint
			continue
		}
		name := filepath.Join(root, source.Path)
		result.Excluded[name] = true
		if resolved, e := filepath.EvalSymlinks(name); e == nil {
			result.Excluded[resolved] = true
		}
	}
	fingerprint, err := instructionDigest(inventory.Policy, selected)
	if err != nil {
		return TaskGuidance{}, err
	}
	result.Binding = value.Map{"checkout": root, "fingerprint": fingerprint}
	return result, nil
}

// The upstream instruction binding uses sorted json.dumps with its default
// separators, unlike compact task digests. Preserve punctuation inside strings.
func instructionDigest(policy SourcePolicy, selected value.Map) (string, error) {
	data, err := value.Canonical(value.Map{"policy": value.Map{"mode": policy.Mode, "include": policy.Include, "exclude": policy.Exclude}, "sources": selected})
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	quoted, escaped := false, false
	for _, b := range data {
		out.WriteByte(b)
		switch {
		case escaped:
			escaped = false
		case b == '\\' && quoted:
			escaped = true
		case b == '"':
			quoted = !quoted
		case !quoted && (b == ':' || b == ','):
			out.WriteByte(' ')
		}
	}
	return value.Hash(out.Bytes()), nil
}

// TaskCall preserves the presence of optional fields in upstream assignment
// records. Configured SDK invocations use a typed representation with defaults.
func (l Loader) TaskCall(raw any, repository, upstream string) (value.Map, error) {
	if name, ok := raw.(string); ok {
		raw = value.Map{"skill": CanonicalSkill(name)}
	}
	call := value.Obj(raw)
	parsed, err := ParseInvocation(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Skill == "" {
		return call, nil
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if err != nil {
		return nil, err
	}
	defer release()
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	result := value.Map{}
	for _, scope := range scopes {
		layer, _, err := l.readScope(scope)
		if err != nil {
			return nil, err
		}
		result = mergeTaskCall(result, value.Obj(value.Obj(layer["skill_defaults"])[parsed.Skill]))
	}
	result = mergeTaskCall(result, call)
	if _, err := ParseInvocation(result); err != nil {
		return nil, err
	}
	return result, nil
}

func mergeTaskCall(base, call value.Map) value.Map {
	merged := value.Merge(base, call)
	if opts, ok := call["options"]; ok {
		merged["options"] = mergeOptions(value.Obj(base["options"]), value.Obj(opts))
	}
	return merged
}
