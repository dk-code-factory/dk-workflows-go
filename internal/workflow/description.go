package workflow

import (
	"context"
	"errors"
	"regexp"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const descriptionSkill = "dk-workflows:dk-pr-description"

func descriptionContext(p github.Pull) string {
	return value.MustDigest(value.Map{"pr": p.URL, "head": p.Head, "base": p.Base, "target": p.BaseTip, "title": p.Title, "body": p.Body})
}

func (r *Runtime) descriptionInputs(ctx context.Context, options value.Map) (value.Map, error) {
	p, err := r.pull(ctx)
	if err != nil {
		return nil, err
	}
	return r.descriptionAssignment(ctx, p, options)
}

func (r *Runtime) descriptionAssignment(ctx context.Context, p github.Pull, options value.Map) (value.Map, error) {
	if p.State != "open" || p.Merged {
		return nil, errors.New("open PR required for description")
	}
	settings, err := r.Engine.Config.Effective(descriptionSkill, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	decisions, err := r.Engine.Config.Effective("dk-workflows:dk-pr-decisions", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	evidence, err := gitstate.DescriptionEvidence(ctx, r.Directory, p.BaseTip, p.Head, value.String(settings.Options["template"]))
	if err != nil {
		return nil, err
	}
	references := value.Map{}
	for label, path := range map[string]string{
		"fields":    "dk-pr-description/references/field-schema.md",
		"decisions": "dk-pr-description/references/decisions.md",
		"language":  "dk-pr-decisions/references/language.md",
	} {
		raw, err := workflows.Assets.ReadFile("upstream/runtime/" + path)
		if err != nil {
			return nil, err
		}
		references[label] = string(raw)
	}
	return value.Map{
		"pr": p.URL, "head": p.Head, "base": p.Base, "target": p.BaseTip,
		"title": p.Title, "body": p.Body, "context": descriptionContext(p),
		"source": evidence, "options": settings.Options, "references": references,
		"decision_heading": decisions.Options["section_heading"], "language_review_passes": decisions.Options["language_review_passes"],
	}, nil
}

var collapsedHistory = regexp.MustCompile(`(?is)<details(?:\s[^>]*)?>.*?</details\s*>`)

func descriptionHeading(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// Preserve the exact bytes of existing sections and count headings that
// cannot be introduced through the description workflow.
func protectedSections(body, decision string, editable map[string]bool) (map[string]int, int, error) {
	// Older PRs place a decision record directly after a collapsed block
	// without the blank line Markdown requires. Protect that record as well.
	// Change only the parsing view, leaving every original byte offset intact.
	view := collapsedHistory.ReplaceAllStringFunc(body, func(block string) string {
		line := strings.LastIndexAny(block, "\r\n") + 1
		if !strings.EqualFold(strings.TrimSpace(block[line:]), "</details>") {
			return block
		}
		return block[:line] + strings.Repeat(" ", len(block)-line)
	})
	sections, err := decisions.Sections(view)
	if err != nil {
		return nil, 0, err
	}
	protected := map[string]int{}
	restricted := 0
	seen := map[string]bool{}
	for _, s := range sections {
		title := descriptionHeading(s.Title)
		if title == "decisions" || title == decision {
			if seen[title] {
				return nil, 0, errors.New("ambiguous decision heading")
			}
			seen[title] = true
			restricted++
		} else if strings.Contains(title, "alternatives") {
			restricted++
		} else if editable[title] {
			continue
		}
		protected[strings.TrimRight(body[s.Start:s.End], "\r\n")]++
	}
	return protected, restricted, nil
}

func validateDraft(inputs, report value.Map) error {
	options := value.Obj(inputs["options"])
	if err := validateDescriptionFields(report, options); err != nil {
		return err
	}
	fields := value.Obj(report["fields"])
	if fields["body"] == nil {
		return nil
	}
	old, body := value.String(inputs["body"]), value.String(fields["body"])
	editable := map[string]bool{}
	for _, name := range value.List(options["fallback_sections"]) {
		editable[descriptionHeading(value.String(name))] = true
	}
	template := value.String(value.Obj(value.Obj(inputs["source"])["template"])["body"])
	headings, err := decisions.Sections(template)
	if err != nil {
		return err
	}
	for _, h := range headings {
		editable[descriptionHeading(h.Title)] = true
	}
	decision := descriptionHeading(value.String(inputs["decision_heading"]))
	before, oldCount, err := protectedSections(old, decision, editable)
	if err != nil {
		return err
	}
	after, newCount, err := protectedSections(body, decision, editable)
	if err != nil {
		return err
	}
	if oldCount != newCount {
		return errors.New("decision and alternatives sections require separate review")
	}
	for _, block := range collapsedHistory.FindAllString(old, -1) {
		if strings.Count(body, block) < strings.Count(old, block) {
			return errors.New("draft changed collapsed PR history")
		}
	}
	for section, count := range before {
		if after[section] < count {
			return errors.New("draft changed a protected PR section")
		}
	}
	return nil
}

func standaloneDescription(request Request) bool {
	return request.Invocation.Skill == descriptionSkill && request.ID != "" && request.ID == request.policyRoot && request.commitController == nil && !request.retainedCompletionCheck
}

func (r *Runtime) bindDescription(ctx context.Context, request Request) (Request, error) {
	inputs, err := r.descriptionInputs(ctx, request.Invocation.Options)
	if err != nil {
		return request, err
	}
	if request.lifecycle != nil {
		p := request.lifecycle.Pull
		if p.Head != inputs["head"] || p.Base != inputs["base"] || p.BaseTip != inputs["target"] {
			return request, errors.New("description source changed during capture")
		}
	}
	key := "pr_description"
	request.Inputs = value.Merge(request.Inputs, value.Map{})
	delete(request.Inputs, key)
	request = request.withControllerEvidence(key, inputs)
	request.Invocation.Instructions += " Draft locally from inputs.pr_description. Use the supplied field and decision references where repository conventions leave a choice. Return fields containing only enabled title and body fields. Preserve Decisions and unrelated sections verbatim. Keep alternatives analysis private. Do not publish."
	prior := request.Validate
	request.Validate = func(report value.Map) error {
		if prior != nil {
			if err := prior(report); err != nil {
				return err
			}
		}
		return validateDraft(inputs, report)
	}
	return request, nil
}
