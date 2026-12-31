package workflow

import (
	"context"
	"errors"
	"regexp"
	"strings"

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
	return value.Map{"pr": p.URL, "head": p.Head, "base": p.Base, "target": p.BaseTip, "title": p.Title, "body": p.Body, "context": descriptionContext(p), "source": evidence, "options": settings.Options, "decision_heading": decisions.Options["section_heading"]}, nil
}

var bodyHeading = regexp.MustCompile("(?m)^ {0,3}(#{1,6})[ \\t]+([^\\n]+)")

// Preserve sections outside the drafting contract, including superseded
// decision history. A separate decision reconciliation can authorize edits.
func protectedSections(body string, editable map[string]bool) []string {
	headings := bodyHeading.FindAllStringSubmatchIndex(body, -1)
	var result []string
	for i, h := range headings {
		title := strings.ToLower(strings.TrimSpace(strings.TrimRight(body[h[4]:h[5]], "#")))
		if editable[title] {
			continue
		}
		end := len(body)
		for _, next := range headings[i+1:] {
			if next[3]-next[2] <= h[3]-h[2] {
				end = next[0]
				break
			}
		}
		result = append(result, strings.TrimRight(body[h[0]:end], "\r\n"))
	}
	return result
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
		editable[strings.ToLower(value.String(name))] = true
	}
	template := value.String(value.Obj(value.Obj(inputs["source"])["template"])["body"])
	for _, h := range bodyHeading.FindAllStringSubmatch(template, -1) {
		editable[strings.ToLower(strings.TrimSpace(h[2]))] = true
	}
	delete(editable, "decisions")
	delete(editable, strings.ToLower(value.String(inputs["decision_heading"])))
	remaining := map[string]int{}
	for _, section := range protectedSections(body, editable) {
		remaining[section]++
	}
	for _, section := range protectedSections(old, editable) {
		remaining[section]--
		if remaining[section] < 0 {
			return errors.New("draft changed a protected PR section")
		}
	}
	for _, h := range bodyHeading.FindAllStringSubmatch(body, -1) {
		if strings.Contains(strings.ToLower(h[2]), "alternatives") && !strings.Contains(old, h[0]) {
			return errors.New("keep alternatives analysis private")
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
	request.Invocation.Instructions += " Draft locally from inputs.pr_description. Return fields containing only enabled title and body fields. Preserve Decisions and unrelated sections verbatim. Keep alternatives analysis private. Do not publish."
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
