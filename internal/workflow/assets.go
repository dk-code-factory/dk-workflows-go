package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// InstallAssignment exposes the resolved consumed role through the provider's
// native filesystem/plugin mechanism. Each prompt digest has a distinct name,
// so concurrent assignments cannot overwrite each other's selected guidance.
func InstallAssignment(ctx context.Context, directory string, provider agents.Provider, request Request, loader config.Loader, repository, upstream string) (map[string]any, string, error) {
	if provider != agents.Codex && provider != agents.Claude {
		return nil, "", errors.New("unsupported native leaf provider")
	}
	if request.Invocation.Skill == "" {
		return map[string]any{}, "", nil
	}
	selected, err := loader.Behavior(request.Invocation.Skill, request.BehaviorRole, repository, upstream, request.Invocation.Behavior, request.Invocation.Options)
	if err != nil {
		return nil, "", err
	}
	root, err := filepath.Abs(directory)
	if err != nil {
		return nil, "", err
	}
	marker, err := os.ReadFile(filepath.Join(root, ".universal-runtime"))
	if err != nil || string(marker) != "universal-ai-sdk-native-v2\n" {
		return nil, "", errors.New("prepare private native runtime before installing assignments")
	}
	unlock, err := storage.Lock(ctx, filepath.Join(root, ".workflow-skills.lock"))
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	name := "go-" + strings.SplitN(selected.Skill, ":", 2)[1] + "-" + selected.Fingerprint[:12]
	body := "---\nname: " + name + "\ndescription: Assigned semantic " + selected.Role + " responsibility managed by the Go workflow controller.\n---\n\n" +
		"The Go controller owns task order, helper collection, configuration, budgets, validation and publication. Perform only the assigned semantic responsibility. Do not execute workflow helper scripts, shells or model subprocesses. Report incomplete if required source evidence is missing.\n\n" + selected.Prompt + "\n"
	plugin := filepath.Join(root, "workflow-assets", "assignments", selected.Fingerprint)
	if err = storage.Write(filepath.Join(plugin, ".claude-plugin", "plugin.json"), value.Map{"name": "dk-workflows-go", "version": "0.1.0", "description": "Go-controlled semantic assignment"}); err != nil {
		return nil, "", err
	}
	for _, target := range []string{filepath.Join(root, "state", "codex", "skills", name, "SKILL.md"), filepath.Join(plugin, "skills", name, "SKILL.md")} {
		if err = storage.Atomic(target, []byte(body)); err != nil {
			return nil, "", err
		}
	}
	if provider == agents.Claude {
		return map[string]any{"plugins": []string{plugin}, "settingSources": []string{}}, "dk-workflows-go:" + name, nil
	}
	return map[string]any{}, name, nil
}

// AssignmentReader exposes only the selected installed native SKILL.md.
func AssignmentReader(directory, name string) (agents.Tool, error) {
	name = strings.TrimPrefix(name, "dk-workflows-go:")
	if !strings.HasPrefix(name, "go-dk-") || strings.ContainsAny(name, "/\\\x00") {
		return agents.Tool{}, errors.New("invalid selected native assignment")
	}
	path := filepath.Join(directory, "state", "codex", "skills", name, "SKILL.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return agents.Tool{}, err
	}
	digest := value.Hash(data)
	return agents.Tool{Name: "read_assignment", Description: "Read the installed selected native skill SKILL.md; call this before performing the assigned semantic task.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, Execute: func(ctx context.Context, _ json.RawMessage) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if value.Hash(current) != digest {
			return nil, errors.New("selected assignment file changed")
		}
		return value.Map{"path": path, "content": string(current), "sha256": digest}, nil
	}}, nil
}
