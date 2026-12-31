package tasks

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// answerAssessedChoice adds caller input to a saved pending selection. A
// worker's report alone can never change the requested option.
func answerAssessedChoice(item, answer value.Map) error {
	definition := value.Obj(item["definition"])
	inputs := value.Obj(definition["inputs"])
	if taskKind(item) != "assessed-alternatives" || item["stage"] != "selection" || inputs == nil || inputs["user_choice"] != nil || len(answer) != 3 || !value.Text(answer["path"]) || !value.Text(answer["choice"]) || !value.Text(answer["comparison_sha256"]) {
		return errors.New("expected pending selection, choice, path and comparison_sha256")
	}
	inputs["user_choice"] = answer["path"]
	item["answer"] = value.Map{"choice": answer["choice"], "comparison_sha256": answer["comparison_sha256"]}
	return nil
}

func (s *Store) pendingChoice(entry, item value.Map, c Capture) error {
	if item["stage"] != "selection" || value.Obj(item["answer"]) == nil || entry["claim"] != nil {
		return errors.New("retained assessed stage changed; explicit reassessment required")
	}
	original, err := s.historicalAlternative(entry)
	if err != nil {
		return err
	}
	if value.Obj(original["report"])["choice"] != nil {
		return errors.New("settled selection requires explicit reassessment")
	}
	prior := value.Clone(item).(value.Map)
	delete(prior, "answer")
	delete(value.Obj(value.Obj(prior["definition"])["inputs"]), "user_choice")
	components := value.Clone(c.Components).(value.Map)
	delete(value.Obj(components["inputs"]), "user_choice")
	delete(value.Obj(value.Obj(components["options"])["assessed_alternatives"]), "answer")
	if !value.Equal(prior, entry["managed"]) || !value.Equal(components, entry["components"]) {
		return errors.New("pending answer changed original assignment")
	}
	return nil
}

func (s *Store) checkAssessedAnswer(entries value.Map, item value.Map, c Capture) error {
	inputs := value.Obj(c.Components["inputs"])
	answer := value.Obj(item["answer"])
	if inputs["user_choice"] == nil && item["answer"] == nil {
		return nil
	}
	if item["stage"] != "selection" || len(answer) != 2 || !value.Text(answer["choice"]) || value.Obj(inputs["user_choice"])["kind"] != "file" || answer["comparison_sha256"] != value.Obj(inputs["assessed_comparison"])["sha256"] {
		return errors.New("selection answer must match original comparison and user file")
	}
	policy := value.Obj(value.Obj(value.Obj(c.Components["options"])["assessed_alternatives"])["policy"])
	if value.Obj(policy["selection"])["mode"] == "automatic" {
		return errors.New("automatic mode does not accept a manual answer")
	}
	key := value.String(value.Obj(item["dependencies"])["comparison"])
	record, err := s.historicalAlternative(value.Obj(entries[key]))
	if err != nil {
		return err
	}
	for _, raw := range value.List(value.Obj(record["report"])["solutions"]) {
		solution := value.Obj(raw)
		if solution["id"] == answer["choice"] && solution["feasible"] == true {
			return nil
		}
	}
	return errors.New("manual choice must be a feasible compared option")
}
