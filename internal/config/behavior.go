package config

import (
	"errors"
	"io/fs"
	"path"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Behavior struct {
	Skill       string            `json:"skill"`
	Role        string            `json:"role"`
	Prompt      string            `json:"effective"`
	Overridden  bool              `json:"overridden"`
	Sources     map[string]string `json:"sources"`
	Fingerprint string            `json:"fingerprint"`
}

func Roles(skill string) (map[string]string, error) {
	skill = CanonicalSkill(skill)
	if !bundled(skill) {
		return nil, errors.New("behavior is owned only for bundled skills")
	}
	root := "upstream/codex/skills/" + strings.SplitN(skill, ":", 2)[1] + "/prompts"
	entries, err := fs.ReadDir(workflows.Assets, root)
	if err != nil {
		return nil, err
	}
	roles := map[string]string{}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			roles[strings.TrimSuffix(entry.Name(), ".md")] = path.Join(root, entry.Name())
		}
	}
	return roles, nil
}

func validateBehavior(skill string, m value.Map) error {
	roles, err := Roles(skill)
	if err != nil {
		return err
	}
	for role, raw := range m {
		if roles[role] == "" {
			return errors.New("unknown behavior role: " + role)
		}
		fields := value.Obj(raw)
		if fields == nil {
			return errors.New("behavior role must be object")
		}
		for key, v := range fields {
			if key != "override" && key != "append" {
				return errors.New("behavior roles accept override and append")
			}
			if v != nil && (!value.Text(v) || strings.ContainsRune(value.String(v), 0)) {
				return errors.New("behavior text must be nonblank without NUL, or null")
			}
		}
	}
	return nil
}

func (l Loader) Behavior(skill, role, repository, upstream string, local, options value.Map) (Behavior, error) {
	return l.resolveBehavior(skill, role, repository, upstream, local, options, true)
}

func (l Loader) resolveBehavior(skill, role, repository, upstream string, local, options value.Map, render bool) (Behavior, error) {
	releaseHistory, layoutErr := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if layoutErr != nil {
		return Behavior{}, layoutErr
	}
	defer releaseHistory()
	skill = CanonicalSkill(skill)
	if role == "" {
		role = "default"
	}
	result := Behavior{Skill: skill, Role: role, Sources: map[string]string{"override": "default", "append": "default"}}
	roles, err := Roles(skill)
	if err != nil {
		return result, err
	}
	if roles[role] == "" {
		return result, errors.New("unknown behavior role: " + role)
	}
	if err = validateBehavior(skill, local); err != nil {
		return result, err
	}
	if options != nil {
		normalized, err := normalizedOptions(skill, options)
		if err != nil {
			return result, err
		}
		if err := ValidateOptions(skill, normalized); err != nil {
			return result, err
		}
		options = normalized
	}
	fields := value.Map{"override": nil, "append": nil}
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	for _, scope := range scopes {
		raw, path, err := l.readScope(scope)
		if err != nil {
			return result, err
		}
		behavior := value.Obj(value.Obj(value.Obj(raw["skill_defaults"])[skill])["behavior"])
		if err = validateBehavior(skill, behavior); err != nil {
			return result, err
		}
		for key, v := range value.Obj(behavior[role]) {
			fields[key] = v
			result.Sources[key] = path
		}
	}
	for key, v := range value.Obj(local[role]) {
		fields[key] = v
		result.Sources[key] = "invocation"
	}
	if !render {
		return result, nil
	}
	if fields["override"] != nil {
		result.Prompt = value.String(fields["override"])
		result.Overridden = true
	} else {
		b, err := workflows.Assets.ReadFile(roles[role])
		if err != nil {
			return result, err
		}
		result.Prompt = string(b)
		settings, err := l.Effective(skill, repository, upstream, options)
		if err != nil {
			return result, err
		}
		if extra := specialized(skill, role, settings.Options); extra != "" {
			result.Prompt += "\n\n" + extra
		}
	}
	if fields["append"] != nil {
		result.Prompt += "\n\n" + value.String(fields["append"])
	}
	result.Fingerprint = value.Hash([]byte(result.Prompt))
	return result, nil
}

func specialized(skill, role string, options value.Map) string {
	if role == "default" && (skill == "dk-workflows:dk-issue-alternatives" || skill == "dk-workflows:dk-pr-alternatives") {
		return specialized(skill, "assessment", options) + "\n\n" + specialized(skill, "selection", options)
	}
	if role == "default" || role == "completion" {
		key := map[string]string{"dk-workflows:dk-pr-feedback-reply": "reply_prompt", "dk-workflows:dk-pr-decisions": "reconciliation_prompt", "dk-workflows:dk-pr-fix": "completion_instructions"}[skill]
		return value.String(options[key])
	}
	if strings.HasPrefix(role, "alternatives-") {
		policy := value.Obj(options["alternatives"])
		if role == "alternatives-comparison" {
			scoring := value.Obj(policy["scoring"])
			if scoring["profile"] == "auto" {
				return value.String(scoring["profile_selection_prompt"])
			}
			if scoring["profile"] == "custom" {
				return value.String(scoring["custom_prompt"])
			}
		}
		if role == "alternatives-selection" {
			return value.String(value.Obj(policy["auto_pick"])["prompt"])
		}
	}
	if skill == "dk-workflows:dk-issue-alternatives" || skill == "dk-workflows:dk-pr-alternatives" {
		parts := []string{}
		if role == "assessment" {
			b, _ := value.Canonical(options["scoring"])
			parts = append(parts, value.String(options["assessment_prompt"]), "Scoring compatibility guidance: "+string(b))
		}
		if role == "assessment" || role == "inventory" || role == "comparison" {
			parts = append(parts, "Evaluation guidance: "+value.String(options["evaluation_prompt"]))
		}
		if role == "selection" {
			selection := value.Obj(options["selection"])
			mode := value.String(selection["mode"])
			parts = append(parts, "Selection mode: "+mode+". "+value.String(selection["prompt"]))
			switch mode {
			case "automatic":
				parts = append(parts, "Never prompt the user; return an unresolved choice when checks fail.")
			case "manual":
				parts = append(parts, "Require an explicit sourced user choice.")
			default:
				parts = append(parts, "Select a qualifying clear winner; otherwise request an explicit user choice.")
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// InspectBehavior reads only the requested sections. The default path names
// an embedded asset and remains stable across checkout moves.
func (l Loader) InspectBehavior(skill, role, repository, upstream string, local, options value.Map, section string) (value.Map, error) {
	if section != "" && section != "default" && section != "effective" && section != "sources" {
		return nil, errors.New("unknown behavior section")
	}
	effective := section == "" || section == "effective"
	b, err := l.resolveBehavior(skill, role, repository, upstream, local, options, effective)
	if err != nil {
		return nil, err
	}
	out := value.Map{"skill": b.Skill, "role": b.Role}
	if section == "" || section == "default" {
		roles, err := Roles(b.Skill)
		if err != nil {
			return nil, err
		}
		raw, err := workflows.Assets.ReadFile(roles[b.Role])
		if err != nil {
			return nil, err
		}
		defaults, err := Defaults(b.Skill)
		if err != nil {
			return nil, err
		}
		prompt := string(raw)
		if extra := specialized(b.Skill, b.Role, defaults); extra != "" {
			prompt += "\n\n" + extra
		}
		out["default"], out["default_path"] = prompt, roles[b.Role]
	}
	if effective {
		out["effective"], out["overridden"] = b.Prompt, b.Overridden
	}
	if section == "" || section == "sources" {
		out["sources"] = value.Clone(b.Sources)
	}
	return out, nil
}
