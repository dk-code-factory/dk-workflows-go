// Package alternatives owns evidence contracts, scoring and hard selection rules.
package alternatives

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var criteria = []string{"edge_coverage", "quality", "simplicity", "low_intrusiveness", "low_loc", "low_operational_cost"}
var profiles = map[string][]int{"minimal_change_edge_coverage": {40, 15, 15, 15, 10, 5}, "quality": {25, 30, 20, 10, 5, 10}, "minimal_change": {15, 15, 20, 25, 20, 5}}

func integer(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case json.Number:
		i, e := strconv.Atoi(string(n))
		return i, e == nil
	default:
		return 0, false
	}
}
func text(v any) bool { return value.Text(v) && !strings.ContainsRune(value.String(v), 0) }
func Evidence(report value.Map) error {
	list := value.List(report["evidence"])
	if len(list) == 0 {
		return errors.New("alternatives requires source evidence")
	}
	for _, v := range list {
		if !text(v) {
			return errors.New("alternatives evidence must be nonempty text")
		}
	}
	return nil
}
func Rubric(report, scoring value.Map) (map[string]int, error) {
	profile, configured := value.String(report["profile"]), value.String(scoring["profile"])
	if configured != "auto" && profile != configured {
		return nil, errors.New("scoring profile differs from configuration")
	}
	if !text(report["profile_rationale"]) {
		return nil, errors.New("scoring profile needs circumstance rationale")
	}
	weights := map[string]int{}
	if profile == "custom" {
		if configured == "auto" || !text(scoring["custom_prompt"]) {
			return nil, errors.New("custom scoring requires configured custom prompt")
		}
		raw := value.Obj(report["weights"])
		if len(raw) == 0 {
			return nil, errors.New("custom weights required")
		}
		sum := 0
		for k, v := range raw {
			n, ok := integer(v)
			if !text(k) || !ok || n <= 0 || n > 100 {
				return nil, errors.New("weights must be positive integers")
			}
			weights[k] = n
			sum += n
		}
		if sum != 100 {
			return nil, errors.New("weights must sum to 100")
		}
	} else if p, ok := profiles[profile]; ok {
		for n, k := range criteria {
			weights[k] = p[n]
		}
		if raw, exists := report["weights"]; exists && !value.Equal(raw, weights) {
			return nil, errors.New("built-in weights cannot be overridden")
		}
	} else {
		return nil, errors.New("auto selects a built-in scoring profile")
	}
	anchors := value.Obj(report["anchors"])
	if len(anchors) != len(weights) {
		return nil, errors.New("shared anchors required for each criterion")
	}
	for k := range weights {
		if !text(anchors[k]) {
			return nil, errors.New("each criterion requires anchored rating guidance")
		}
	}
	return weights, nil
}
func Comparison(report, scoring value.Map, requirePR bool) (value.Map, error) {
	weights, e := Rubric(report, scoring)
	if e != nil {
		return nil, e
	}
	solutions := value.List(report["solutions"])
	if len(solutions) < 2 {
		return nil, errors.New("compare at least two distinct approaches")
	}
	ids, kinds := map[string]bool{}, map[string]bool{}
	calculated := []any{}
	for _, raw := range solutions {
		option := value.Obj(raw)
		id, kind := value.String(option["id"]), value.String(option["kind"])
		if !text(id) || ids[id] || (kind != "pr" && kind != "smallest" && kind != "alternative") {
			return nil, errors.New("solutions require distinct IDs and valid kind")
		}
		ids[id], kinds[kind] = true, true
		for _, k := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
			if !text(option[k]) {
				return nil, fmt.Errorf("solution requires %s", k)
			}
		}
		if e = Evidence(option); e != nil {
			return nil, e
		}
		loc := value.Obj(option["production_loc"])
		min, a := integer(loc["min"])
		expected, b := integer(loc["expected"])
		max, c := integer(loc["max"])
		if len(loc) != 4 || !a || !b || !c || min < 0 || min > expected || expected > max || !text(loc["reason"]) {
			return nil, errors.New("production LOC requires ordered min/expected/max and reason")
		}
		for _, k := range []string{"complexity", "intrusiveness"} {
			n, ok := integer(option[k])
			if !ok || n < 0 || n > 100 {
				return nil, errors.New("complexity and intrusiveness require explained integer scores 0..100")
			}
		}
		for _, k := range []string{"feasible", "recommended"} {
			if _, ok := option[k].(bool); !ok {
				return nil, errors.New("feasibility and recommendation booleans required")
			}
		}
		if value.List(option["material_doubts"]) == nil {
			return nil, errors.New("list material doubts explicitly")
		}
		for _, doubt := range value.List(option["material_doubts"]) {
			if !text(doubt) {
				return nil, errors.New("invalid material doubt")
			}
		}
		ratings, reasons := value.Obj(option["ratings"]), value.Obj(option["rating_evidence"])
		if len(ratings) != len(weights) || len(reasons) != len(weights) {
			return nil, errors.New("ratings and evidence must cover shared rubric")
		}
		total := 0
		for k, weight := range weights {
			rating, ok := integer(ratings[k])
			if !ok || rating < 0 || rating > 100 || !text(reasons[k]) {
				return nil, errors.New("evidence-backed integer ratings 0..100 required")
			}
			total += weight * rating
		}
		wanted := big.NewRat(int64(total), 100)
		if v, ok := option["total"]; ok {
			got, valid := decimal(v)
			if !valid || got.Cmp(wanted) != 0 {
				return nil, errors.New("agent total differs from Go arithmetic")
			}
		}
		copy := value.Clone(option).(value.Map)
		copy["total"] = float64(total) / 100
		calculated = append(calculated, copy)
	}
	if !kinds["smallest"] || (requirePR && !kinds["pr"]) || (!requirePR && !kinds["alternative"]) {
		return nil, errors.New("comparison lacks the PR or alternative and smallest viable approach")
	}
	if !text(report["alternative_coverage"]) {
		return nil, errors.New("reasonable alternative coverage explanation required")
	}
	result := value.Clone(report).(value.Map)
	result["weights"], result["solutions"] = weights, calculated
	return result, nil
}
func decimal(v any) (*big.Rat, bool) {
	var s string
	switch n := v.(type) {
	case json.Number:
		s = string(n)
	case int:
		s = strconv.Itoa(n)
	case float64:
		s = strconv.FormatFloat(n, 'f', -1, 64)
	default:
		return nil, false
	}
	return new(big.Rat).SetString(s)
}
func Choose(compared, policy, assessment value.Map) (any, error) {
	solutions := value.List(compared["solutions"])
	if assessment["mode"] == "manual" {
		for _, k := range []string{"choice", "user_source", "reason"} {
			if !text(assessment[k]) {
				return nil, errors.New("manual selection requires explicit sourced user choice")
			}
		}
		for _, raw := range solutions {
			m := value.Obj(raw)
			if m["id"] == assessment["choice"] && m["feasible"] == true {
				return m["id"], nil
			}
		}
		return nil, errors.New("manual choice must be feasible compared option")
	}
	if assessment["mode"] != "auto" {
		return nil, errors.New("selection requires auto or manual mode")
	}
	if policy["enabled"] != true {
		return nil, nil
	}
	feasible := []value.Map{}
	for _, raw := range solutions {
		m := value.Obj(raw)
		if len(value.List(m["material_doubts"])) > 0 {
			return nil, nil
		}
		if m["feasible"] == true {
			if _, ok := decimal(m["total"]); !ok {
				return nil, errors.New("comparison requires calculated totals")
			}
			feasible = append(feasible, m)
		}
	}
	if len(feasible) == 0 || assessment["confident"] != true || !text(assessment["sensitivity"]) {
		return nil, nil
	}
	sort.SliceStable(feasible, func(i, j int) bool {
		a, _ := decimal(feasible[i]["total"])
		b, _ := decimal(feasible[j]["total"])
		return a.Cmp(b) > 0
	})
	winner, _ := decimal(feasible[0]["total"])
	if len(feasible) > 1 {
		next, _ := decimal(feasible[1]["total"])
		gap, ok := decimal(policy["min_score_gap"])
		if !ok || gap.Sign() < 0 {
			return nil, errors.New("invalid minimum score gap")
		}
		difference := new(big.Rat).Sub(winner, next)
		if difference.Sign() == 0 || difference.Cmp(gap) < 0 {
			return nil, nil
		}
	}
	if len(feasible) == 1 && !text(assessment["rejected_alternatives"]) {
		return nil, nil
	}
	return feasible[0]["id"], nil
}
func ValidateStage(stage string, report, policy, compared value.Map, explicit bool) error {
	if report["complete"] != true {
		return nil
	}
	if e := Evidence(report); e != nil {
		return e
	}
	switch stage {
	case "assessment":
		if _, ok := report["required"].(bool); !ok || !text(report["reason"]) || (explicit && report["required"] != true) {
			return errors.New("applicability needs boolean requirement and supported reason; explicit review cannot skip comparison")
		}
	case "comparison":
		_, e := Comparison(report, value.Obj(policy["scoring"]), true)
		return e
	case "selection":
		selected, e := Choose(compared, value.Obj(policy["auto_pick"]), report)
		if e != nil {
			return e
		}
		if !value.Equal(report["choice"], selected) {
			return errors.New("selection disagrees with deterministic score and feasibility rules")
		}
		if selected != nil {
			reasons := value.Obj(report["rejection_reasons"])
			if !text(report["reason"]) || len(reasons) != len(value.List(compared["solutions"]))-1 {
				return errors.New("settled choice needs rejection rationale for every alternative")
			}
			for _, raw := range value.List(compared["solutions"]) {
				m := value.Obj(raw)
				if m["id"] != selected && !text(reasons[value.String(m["id"])]) {
					return errors.New("missing alternative rejection reason")
				}
			}
		}
	case "impact", "alignment", "verification":
		field, allowed := "impact", []string{"nonmaterial", "material", "uncertain"}
		if stage == "alignment" {
			field, allowed = "alignment", []string{"aligned", "mismatch", "uncertain"}
		} else if stage == "verification" {
			field, allowed = "disposition", []string{"confirmed", "rejected", "uncertain"}
		}
		ok := false
		for _, v := range allowed {
			ok = ok || report[field] == v
		}
		if !ok || !text(report["reason"]) {
			return errors.New("stage requires supported disposition and evidence")
		}
		if (report[field] == "mismatch" || report[field] == "confirmed") && !text(report["required_changes"]) {
			return errors.New("confirmed mismatch requires substantive design changes")
		}
	default:
		return errors.New("unknown alternatives stage")
	}
	return nil
}
