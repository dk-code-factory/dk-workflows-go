package preferences

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (s Store) Show(id string) (value.Map, error) {
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, raw := range value.List(list["records"]) {
		if value.Obj(raw)["id"] == id {
			return value.Map{"revision": list["revision"], "record": raw}, nil
		}
	}
	return nil, errors.New("unknown preference in current repository")
}

// Render uses only the supplied persisted fields. No defaults are re-resolved.
func Render(input value.Map) (string, error) {
	rows := value.List(input["records"])
	if input["record"] != nil {
		rows = []any{input["record"]}
	}
	if rows == nil {
		return "", errors.New("expected saved preference records")
	}
	if len(rows) == 0 {
		return "No saved preferences.\n", nil
	}
	sections := []string{}
	for _, raw := range rows {
		if nested := value.Obj(raw)["record"]; nested != nil {
			raw = nested
		}
		record, err := Record(raw)
		if err != nil {
			return "", err
		}
		scope, owner := value.Obj(record["scope"]), value.Obj(record["owner"])
		identity := value.String(owner["repository"])
		if owner["type"] == "user" {
			identity = "user"
		}
		modes := []string{}
		for _, v := range value.List(record["applies_to"]) {
			modes = append(modes, value.String(v))
		}
		selectors := func(key, empty string) string {
			parts := []string{}
			for _, v := range value.List(scope[key]) {
				item := value.Obj(v)
				parts = append(parts, value.String(item["type"])+" `"+strings.ReplaceAll(value.String(item["path"]), "`", "&#96;")+"`")
			}
			if len(parts) == 0 {
				return empty
			}
			return strings.Join(parts, ", ")
		}
		condition := value.String(scope["condition"])
		if condition == "" {
			condition = "none"
		}
		sections = append(sections, strings.Join([]string{"### " + value.String(record["id"]), "", "- **Owner** " + identity, "- **Applies to** " + strings.Join(modes, ", "), "- **Include** " + selectors("include", "prompt-only"), "- **Exclude** " + selectors("exclude", "none"), "- **Condition** " + condition, "", "**Instruction**", "", value.String(record["prompt"])}, "\n"))
	}
	return strings.Join(sections, "\n\n") + "\n", nil
}

// confirmation reports only affected IDs from the verified catalog snapshot.
func confirmation(result value.Map) (value.Map, error) {
	changes := value.Obj(result["changes"])
	ids := map[string]bool{}
	for _, raw := range value.List(changes["upsert"]) {
		ids[value.String(value.Obj(raw)["id"])] = true
	}
	for _, raw := range value.List(result["reused"]) {
		ids[value.String(value.Obj(raw)["id"])] = true
	}
	records := []any{}
	for _, raw := range value.List(result["records"]) {
		if ids[value.String(value.Obj(raw)["id"])] {
			records = append(records, raw)
		}
	}
	markdown := ""
	if len(records) > 0 {
		var err error
		markdown, err = Render(value.Map{"records": records})
		if err != nil {
			return nil, err
		}
	}
	return value.Map{"revision": result["revision"], "markdown": markdown, "removed": append([]any{}, value.List(changes["remove"])...)}, nil
}
