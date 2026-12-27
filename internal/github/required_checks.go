package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const requiredChecksQuery = `query($owner:String!,$name:String!,$ref:String!){repository(owner:$owner,name:$name){ref(qualifiedName:$ref){name branchProtectionRule{requiresStatusChecks requiredStatusChecks{context app{databaseId}}}}}}`

// requiredChecks combines classic branch protection and active branch rulesets.
// Unavailable policy reads are incomplete evidence, never an empty requirement.
func requiredChecks(ctx context.Context, api API, p Pull) ([]any, error) {
	parts := strings.Split(p.Repository, "/")
	if len(parts) != 2 || p.BaseRef == "" {
		return nil, errors.New("CI requires the exact target branch")
	}
	data, err := graph(ctx, api, requiredChecksQuery, value.Map{"owner": parts[0], "name": parts[1], "ref": "refs/heads/" + p.BaseRef})
	if err != nil {
		return nil, err
	}
	ref := value.Obj(value.Obj(data["repository"])["ref"])
	if ref["name"] != p.BaseRef {
		return nil, errors.New("required-check target branch is unavailable")
	}
	result := []any{}
	add := func(context string, rawApp any) error {
		app := value.Int(rawApp)
		if context == "" || rawApp != nil && (app <= 0 || !value.Equal(rawApp, app)) {
			return errors.New("invalid required CI check policy")
		}
		row := value.Map{"name": context, "app_id": app}
		for _, old := range result {
			if value.Equal(old, row) {
				return nil
			}
		}
		result = append(result, row)
		return nil
	}
	if raw, exists := ref["branchProtectionRule"]; !exists {
		return nil, errors.New("branch protection evidence missing")
	} else if raw != nil {
		rule := value.Obj(raw)
		requires, ok := rule["requiresStatusChecks"].(bool)
		if !ok || requires && value.List(rule["requiredStatusChecks"]) == nil {
			return nil, errors.New("required branch-protection checks unavailable")
		}
		if requires {
			for _, raw := range value.List(rule["requiredStatusChecks"]) {
				check := value.Obj(raw)
				var id any
				if check["app"] != nil {
					id = value.Obj(check["app"])["databaseId"]
					if id == nil {
						return nil, errors.New("required CI app identity missing")
					}
				}
				if err := add(value.String(check["context"]), id); err != nil {
					return nil, err
				}
			}
		}
	}
	rules, err := Pages(ctx, api, fmt.Sprintf("repos/%s/rules/branches/%s", p.Repository, url.PathEscape(p.BaseRef)), "")
	if err != nil {
		return nil, err
	}
	for _, raw := range rules {
		rule := value.Obj(raw)
		if rule["type"] != "required_status_checks" {
			continue
		}
		checks := value.List(value.Obj(rule["parameters"])["required_status_checks"])
		if checks == nil {
			return nil, errors.New("required ruleset checks unavailable")
		}
		for _, raw := range checks {
			check := value.Obj(raw)
			if err := add(value.String(check["context"]), check["integration_id"]); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}
