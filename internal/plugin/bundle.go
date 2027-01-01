package plugin

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Bundle contains only host entry points. Worker role prompts and workflow
// contracts remain embedded in the Go executable, not in host-facing skills.
func Bundle() (map[string][]byte, error) {
	files := map[string][]byte{}
	put := func(path string, v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err == nil {
			files[path] = append(b, '\n')
		}
		return err
	}
	for _, host := range []string{"codex", "claude"} {
		manifest := value.Map{"name": "dk-workflows-go", "version": Version, "description": "Thin workflow entry points; the Go runner owns configuration, state, orchestration and native workers.", "author": value.Map{"name": "Dmitry Kropachev"}, "license": "MIT", "repository": "https://github.com/dk-code-factory/dk-workflows-go", "skills": "./skills/", "mcpServers": "./.mcp." + host + ".json"}
		if err := put("."+host+"-plugin/plugin.json", manifest); err != nil {
			return nil, err
		}
		if err := put(".mcp."+host+".json", value.Map{"mcpServers": value.Map{"dk_workflows_go": value.Map{"type": "stdio", "command": "dk-workflows", "args": []string{"plugin", "serve", "--provider", host}}}}); err != nil {
			return nil, err
		}
	}
	if err := put(".claude-plugin/marketplace.json", value.Map{"name": "dk-workflows-go", "owner": value.Map{"name": "dk-code-factory"}, "plugins": []any{value.Map{"name": "dk-workflows-go", "source": "./", "version": Version, "description": "Go-managed workflows with thin entry-point skills"}}}); err != nil {
		return nil, err
	}
	if err := put(".agents/plugins/marketplace.json", value.Map{"name": "dk-workflows-go", "interface": value.Map{"displayName": "dk-workflows-go"}, "plugins": []any{value.Map{"name": "dk-workflows-go", "source": value.Map{"source": "local", "path": "./"}, "policy": value.Map{"installation": "AVAILABLE", "authentication": "ON_INSTALL"}, "category": "Developer Tools"}}}); err != nil {
		return nil, err
	}
	for _, skill := range config.Catalog() {
		name := strings.SplitN(skill, ":", 2)[1]
		description := "Start the Go-managed " + strings.TrimPrefix(name, "dk-") + " workflow; Go reports any unsupported controller."
		if raw, err := workflows.Assets.ReadFile("upstream/codex/skills/" + name + "/SKILL.md"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "description: ") {
					description = "Start Go to handle: " + strings.TrimPrefix(line, "description: ")
					break
				}
			}
		}
		if skill == config.DevelopSkill {
			description = "Admit an issue or plain-language development request before a PR exists; Go preserves its identity, source criteria and original scoped authority."
		}
		quoted, _ := json.Marshal(description)
		files["skills/"+name+"/SKILL.md"] = []byte(fmt.Sprintf(`---
name: %s
description: %s
---

Call the Go MCP server `+"`dk_workflows_go`"+` tool `+"`start_workflow`"+` with `+"`skill: %q`"+`.
Forward the user's original request verbatim, the absolute current checkout directory, and any explicit PR URL, options, agent settings, an explicit reuse contract, explicit structured validation profile/test selections and structured inputs. Go preserves the existing `+"`dk-workflows`"+` configuration and state namespace.

For a queued or running result, use `+"`wait_workflow`"+` with the same run ID (up to 20 seconds per wait) until terminal. This retrieves a result; it does not select or advance workflow stages. Use `+"`cancel_workflow`"+` if the user cancels. After an uncertain start response, inspect `+"`list_workflows`"+` rather than submitting again.

For an explicit continuation, inspect the retained run with `+"`workflow_status`"+` or `+"`list_workflows`"+` and call `+"`resume_workflow`"+` with its existing ID. Forward an explicit retry or recovery claim only when supplied by the user. Resume preserves the accepted request and permissions; never submit another start to resume work.

Relay the Go result or blocker. Go owns routing, configuration, state, budgets, task order, native workers, validation and publication gates. Do not perform these operations in the host agent, invoke workflow scripts, or replace a missing Go controller with host-managed work. If the MCP server is unavailable, report the installation problem; do not substitute another workflow plugin.
`, name, quoted, skill))
		if skill == config.DevelopSkill {
			path := "skills/" + name + "/SKILL.md"
			body := strings.Replace(string(files[path]), " and structured inputs.", ", structured inputs, scoped integrations, decision_policies and development options. Forward an issue URL or caller admission_key when supplied. Forward link_pr, initial_publication and manage_readiness only with the user's explicit authorization for those actions. See ../../docs/development-workflow.md.", 1)
			body = strings.Replace(body, "and any explicit PR URL, options", "and explicit options", 1)
			body = strings.Replace(body, "For a queued or running result,", "Keep the caller admission_key for this intent; a deliberately new request uses a new key. Leave pr empty at admission. Associate an eventual actual PR with link_development_pr and the existing ID only when the original request explicitly authorized local link_pr; an originless admission also needs an explicit canonical repository binding. Follow list_workflows next_before with before until the original request is found.\n\nFor a retained decision, use answer_workflow with the original user statement and the exact reported question and governing fingerprint. Record an action permit only when explicitly granted. Resume separately.\n\nFor a queued or running result,", 1)
			files[path] = []byte(body)
		}
		if name == "dk-ci-flakes" {
			path := "skills/" + name + "/SKILL.md"
			guidance := "Use inputs.flakes.mode registry for the PR base repository. Set action to discover for an explicitly requested history scan, status for offline pages, list or sync to refresh linked issues, or show with one exact target. Use targets to narrow discovery and offset and limit for paging. Set compact to false for original proof details. For a current PR failure use mode inspect. For issue declarations use mode discover with explicit issues. See ../../docs/ci-flakes.md. These actions grant no rerun permission.\n\n"
			files[path] = []byte(strings.Replace(string(files[path]), "For a queued or running result,", guidance+"For a queued or running result,", 1))
		}
		if name == "dk-pr-publish" || name == "dk-pr-review-post" {
			path := "skills/" + name + "/SKILL.md"
			guidance := "Forward one explicit action in inputs.publication. Use the canonical PR URL, full reviewed head and base SHA, and current target branch tip. Forward the exact authorized payload. Merge requires its own explicit user authorization. Review posting accepts the post-review action. See ../../docs/pr-publication.md for action fields and recovery.\n\n"
			files[path] = []byte(strings.Replace(string(files[path]), "For a queued or running result,", guidance+"For a queued or running result,", 1))
		}
	}
	return files, nil
}

func WriteBundle(directory string) error {
	files, err := Bundle()
	if err != nil {
		return err
	}
	for name, b := range files {
		if err := storage.Atomic(filepath.Join(directory, filepath.FromSlash(name)), b); err != nil {
			return err
		}
	}
	return nil
}
