package tasks

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var checklistItemID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]*$")

// TaskChecklist builds the upstream task contract independently of the analysis
// fingerprint. Managed SDK assignments retain their stricter Go-only contract.
func TaskChecklist(components, definition value.Map) (value.Map, error) {
	custom := value.Map{}
	if raw, ok := definition["checklist"]; ok {
		custom = value.Obj(raw)
		if custom == nil {
			return nil, errors.New("checklist object required")
		}
	}
	for k := range custom {
		if k != "required" && k != "max_checks" && k != "items" {
			return nil, errors.New("unknown checklist field")
		}
	}
	options := value.Obj(components["options"])
	required := true
	for _, fields := range []value.Map{value.Obj(options["invocation"]), definition, custom} {
		if v, present := fields["required"]; present {
			var ok bool
			required, ok = v.(bool)
			if !ok {
				return nil, errors.New("boolean required flag expected")
			}
		}
	}
	maxChecks := 3
	if v, ok := custom["max_checks"]; ok {
		maxChecks = value.Int(v)
		if maxChecks < 1 || !value.Equal(maxChecks, v) {
			return nil, errors.New("positive checklist limit required")
		}
	}
	items := []any{}
	add := func(id, text string) { items = append(items, value.Map{"id": id, "text": text}) }
	include := func(ids ...string) {
		for _, id := range ids {
			name := id
			if strings.HasPrefix(id, "decision-reconciliation") {
				name = "decision-reconciliation"
			}
			add(name, checklistText[id])
		}
	}
	include("scope", "evidence", "validation", "deliverables")
	role, _, _ := strings.Cut(value.String(value.Obj(components["task"])["id"]), ":")
	skill := value.String(value.Obj(components["skill"])["identity"])
	skill = skill[strings.LastIndex(skill, ":")+1:]
	decisions := skill == "dk-pr-decisions"
	if decisions {
		include("decision-reconciliation0")
	}
	alternatives, assessed := value.Obj(options["alternatives"]), value.Obj(options["assessed_alternatives"])
	if len(alternatives) == 0 && len(assessed) == 0 && (strings.Contains(role, "fix") || role == "feedback" || role == "ci-repair" || skill == "dk-pr-feedback-address") {
		include("dispositions", "tests")
		if !decisions {
			include("decision-reconciliation1")
		}
	}
	if alternatives["stage"] == "comparison" {
		for _, pair := range comparisonChecks {
			add(pair[0], pair[1])
		}
	}
	if len(assessed) > 0 {
		include("assessment-rubric")
		if assessed["stage"] == "comparison" {
			include("target-estimates")
		}
	}
	fix, initial := false, false
	for k := range value.Obj(components["inputs"]) {
		fix = fix || strings.HasPrefix(k, "alternatives_fix_governing_")
		initial = initial || k == "alternatives_applicability" || strings.HasPrefix(k, "alternatives_governing_")
	}
	if fix {
		include("alternatives-plan")
	}
	if initial {
		include("alternatives-initial-plan")
	}
	if role == "finding-verification" {
		include("verification")
	}
	if _, present := components["native_review"]; present {
		native, err := NativeRequired(components)
		if err != nil {
			return nil, err
		}
		if native {
			include("native-evidence")
		}
	}
	execution := options
	if v, ok := options["execution"]; ok {
		execution = value.Obj(v)
	}
	if pub := value.Obj(execution["publication"]); pub["assigned"] == true && pub["authorized"] == true {
		include("publication")
	}
	if role == "workflow-completion" {
		plan := options["completion_plan"]
		if _, err := config.Groups(plan); err != nil {
			return nil, fmt.Errorf("invalid completion_plan: %w", err)
		}
		include("live-inputs", "decision-reconciliation2", "coverage", "report")
		index := 0
		for _, raw := range value.List(plan) {
			group := value.List(raw)
			if group == nil {
				group = value.List(value.Obj(raw)["parallel"])
			}
			if group == nil {
				group = []any{raw}
			}
			for _, call := range group {
				text := value.String(call)
				if text == "" {
					data, err := value.Canonical(call)
					if err != nil {
						return nil, err
					}
					text = string(data)
				}
				add(fmt.Sprintf("finalizer-%d-%s", index, value.MustDigest(call)[:16]), "Verify selected finalizer completion and evidence: "+text)
				index++
			}
		}
	}
	if supplied, ok := custom["items"]; ok {
		if value.List(supplied) == nil {
			return nil, errors.New("checklist items must be an array")
		}
		items = append(items, value.List(value.Clone(supplied))...)
	}
	contract := value.Map{"required": required, "max_checks": maxChecks, "items": items}
	return contract, validateTaskContract(contract)
}

func validateTaskContract(contract value.Map) error {
	_, required := contract["required"].(bool)
	max := value.Int(contract["max_checks"])
	if len(contract) != 3 || !required || max < 1 || !value.Equal(max, contract["max_checks"]) {
		return errors.New("invalid task checklist contract")
	}
	seen := map[string]bool{}
	for _, raw := range value.List(contract["items"]) {
		item := value.Obj(raw)
		id := value.String(item["id"])
		if len(item) != 2 || !checklistItemID.MatchString(id) || seen[id] || !value.Text(item["text"]) {
			return errors.New("invalid or duplicate task checklist item")
		}
		seen[id] = true
	}
	for _, key := range []string{"scope", "evidence", "validation", "deliverables"} {
		if !seen[key] {
			return errors.New("missing task checklist item")
		}
	}
	return nil
}
