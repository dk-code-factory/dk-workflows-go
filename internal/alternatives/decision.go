package alternatives

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DraftDecision uses only accepted reports from one retained review. It
// produces proposed text without creating an edit operation.
func DraftDecision(ctx context.Context, store *tasks.Store, loader config.Loader, upstream string, req value.Map, api github.API) (value.Map, error) {
	repo := value.String(store.Subject["repository"])
	settings, err := loader.Effective("dk-workflows:dk-pr-decisions", repo, upstream, nil)
	if err != nil {
		return nil, err
	}
	snapshot, err := store.LegacyAlternativeStages(reviewOwner)
	if err != nil {
		return nil, err
	}
	if snapshot["owner"] != reviewOwner {
		return nil, errors.New("incoming alternatives review required")
	}
	stages := value.Obj(snapshot["stages"])
	var plan value.Map
	if req["impact"] != nil || value.Obj(legacyAssignment(value.Obj(stages["selection"]))["dependencies"])["impact"] != nil {
		policy, e := loader.Effective(reviewOwner, repo, upstream, nil)
		if e != nil {
			return nil, e
		}
		live, e := github.FetchPull(ctx, api, repo, value.String(store.Subject["pr"]))
		if e != nil {
			return nil, e
		}
		if live.Body != req["body"] {
			return nil, errors.New("impact requires the current PR body")
		}
		plan, err = impactPlan(ctx, stages, value.Obj(policy.Options["alternatives"]), live)
	} else {
		plan, err = legacyPlan(ctx, reviewOwner, reviewOwner, stages)
	}
	if err != nil {
		return nil, err
	}
	return decisionDraft(stages, plan, req, value.String(settings.Options["section_heading"]))
}

func decisionDraft(stages, plan, req value.Map, heading string) (value.Map, error) {
	body, ok := req["body"].(string)
	if !ok || plan["outcome"] == "recovery_required" || plan["outcome"] == "choice_pending" {
		return nil, errors.New("body and settled selection required")
	}
	refs := value.Obj(plan["references"])
	for _, key := range []string{"comparison", "selection", "impact"} {
		if key == "impact" && req[key] == nil {
			continue
		}
		if !value.Text(req[key]) || refs[key] != req[key] {
			return nil, fmt.Errorf("unverified %s reference", key)
		}
	}
	comparison := value.Obj(stages["comparison"])
	scoring := value.Obj(value.Obj(legacyAssignment(comparison)["policy"])["scoring"])
	compared, err := Comparison(value.Obj(value.Obj(comparison["record"])["report"]), scoring, true)
	if err != nil {
		return nil, err
	}
	selected := value.Obj(value.Obj(value.Obj(stages["selection"])["record"])["report"])
	rendered, err := renderDecision(compared, selected)
	if err != nil {
		return nil, err
	}
	result, err := replaceDecision(body, heading, rendered)
	if err != nil {
		return nil, err
	}
	return value.Map{"body": result, "decision_type": "alternatives"}, nil
}

func renderDecision(compared, selected value.Map) (string, error) {
	inline := func(v any) string { return strings.Join(strings.Fields(value.String(v)), " ") }
	rationale := inline(selected["reason"])
	chosen := ""
	var lines []string
	for _, raw := range value.List(compared["solutions"]) {
		option := value.Obj(raw)
		id := value.String(option["id"])
		status, reason := "Rejected", inline(value.Obj(selected["rejection_reasons"])[id])
		if id == selected["choice"] && option["feasible"] == true {
			chosen = inline(option["approach"])
			status, reason = "Chosen", rationale
		}
		if reason == "" {
			return "", errors.New("missing decision rationale")
		}
		score := fmt.Sprint(option["total"])
		if !strings.Contains(score, ".") {
			score += ".0"
		}
		lines = append(lines, fmt.Sprintf("Approach: %s — %s/100. %s. %s", inline(option["approach"]), score, status, reason))
	}
	if chosen == "" {
		return "", errors.New("feasible choice required")
	}
	return "Chosen approach: " + chosen + "\n\nRationale: " + rationale + "\n\nConsidered alternatives (scores out of 100):\n\n" + strings.Join(lines, "\n\n"), nil
}

func replaceDecision(body, heading, rendered string) (string, error) {
	return replaceNamedDecision(body, heading, rendered, "Alternatives decisions")
}

func replaceNamedDecision(body, heading, rendered, name string) (string, error) {
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", errors.New("invalid PR text")
	}
	parent, err := decisions.DecisionSection(body, heading)
	if err != nil {
		return "", err
	}
	if parent == nil {
		if body != "" && !strings.HasSuffix(body, "\n\n") {
			body += "\n\n"
		}
		body += "## " + strings.TrimSpace(heading) + "\n"
		parent, err = decisions.DecisionSection(body, heading)
		if err != nil || parent == nil {
			return "", errors.New("cannot append Decisions heading")
		}
	}
	if parent.Level >= 6 {
		return "", errors.New("no depth available for alternatives")
	}
	existing, err := subsection(body, parent)
	if err != nil {
		return "", err
	}
	start, end := parent.End, parent.End
	prefix := strings.Repeat("#", parent.Level+1) + " " + name + "\n\n"
	if existing != nil {
		start, end = existing.Content, existing.End
		prefix = ""
	}
	separator := "\n"
	if !strings.HasSuffix(body[:start], "\n") {
		separator = "\n\n"
	}
	result := body[:start] + separator + prefix + rendered + "\n\n" + body[end:]
	if _, err := decisions.Sections(result); err != nil {
		return "", err
	}
	return result, nil
}
func subsection(body string, parent *decisions.Section) (*decisions.Section, error) {
	sections, err := decisions.Sections(body)
	if err != nil {
		return nil, err
	}
	var existing *decisions.Section
	for i, s := range sections {
		if s.Start < parent.Content || s.Start >= parent.End || s.Level != parent.Level+1 {
			continue
		}
		title := strings.Join(strings.Fields(s.Title), " ")
		if title != "Alternatives decisions" && title != "Architecture decisions" {
			continue
		}
		if existing != nil {
			return nil, errors.New("ambiguous alternatives subsection")
		}
		existing = &sections[i]
	}
	return existing, nil
}
