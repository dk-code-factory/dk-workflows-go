package workflow

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const (
	publishedDevelopmentReviewVersion = 1
	publishedDevelopmentReviewInput   = "published_development_review"
)

type publishedReviewKey struct{}

type publishedReview struct {
	id, proof string
	evidence  value.Map
}

func (r *Runtime) publishedDevelopmentReview(id, original string, requirements, proof value.Map) (publishedReview, error) {
	scopes := slices.Sorted(maps.Keys(value.Obj(proof["choices"])))
	if len(scopes) == 0 || proof["request"] != id || proof["requirements"] != value.MustDigest(requirements) {
		return publishedReview{}, errors.New("published review requires the original approved requirements and design")
	}
	// The retained alternatives verifier already requires exact design equality
	// across rubrics. Read one verified choice rather than delivering it twice.
	scope := scopes[0]
	choice := value.String(value.Obj(proof["choices"])[scope])
	comparison, err := r.developmentComparison(proof, scope)
	if err != nil {
		return publishedReview{}, err
	}
	design, err := developmentMaterialDesign(comparison, choice)
	if err != nil {
		return publishedReview{}, err
	}
	evidence := value.Map{"requirements": requirements, "selected_design": design}
	if requirements["text"] != original {
		evidence["original_request"] = original
	}
	return publishedReview{id: id, proof: value.MustDigest(proof), evidence: evidence}, nil
}

func bindPublishedDevelopmentReview(ctx context.Context, request Request) (Request, error) {
	review, ok := ctx.Value(publishedReviewKey{}).(publishedReview)
	if !ok || !selectedFixReviewer(request) || request.Invocation.Skill != "" {
		return request, nil
	}
	slot, owned := strings.CutPrefix(request.ID, review.id+"/pr-iteration/own_pr/")
	n, err := strconv.Atoi(slot)
	if !owned || err != nil || n < 0 || strconv.Itoa(n) != slot {
		return request, nil
	}
	// A task that explicitly omits the PR head keeps its original source scope.
	if !request.hasControllerEvidence("head") {
		return request, nil
	}
	head := value.String(request.Inputs["head"])
	if head == "" || request.development == nil || request.development.ID != review.id ||
		request.lifecycle == nil || request.lifecycle.Pull.Head != head ||
		!request.hasControllerEvidence("development_alternatives") ||
		value.MustDigest(value.Obj(request.Inputs["development_alternatives"])["proof"]) != review.proof {
		return request, errors.New("published review head or original alternatives proof changed; needs-refresh")
	}
	// The source view is consumed evidence, like its head, so an explicitly
	// authorized refresh can replace it without changing governing controls.
	return request.withControllerEvidence(publishedDevelopmentReviewInput, value.Merge(review.evidence,
		value.Map{"head": head, "source_version": publishedReviewSourceVersion})), nil
}

func publishedDevelopmentReviewer(request Request) bool {
	return request.Role == "reviewer" && request.Invocation.Skill == "" && request.hasControllerEvidence(publishedDevelopmentReviewInput)
}

func publishedDevelopmentReviewGuide(request Request) string {
	guide := " This is a read-only review of the exact head in inputs.published_development_review. Source tools read that published Git tree. Use the approved requirements, criteria and selected design to evaluate which staged changes belong at that head. Historical baseline behavior or provisional interpretation alone does not override the admitted scope. Verify any applicable governing decision and leave genuine unresolved conflicts or unavailable required proof unfinished. Record expected intermediate states and deferred checkpoints in evidence. Use findings only for supported unexpected defects that require action; give the source location, discrepancy and supporting references. Use blockers or concerns for unresolved material barriers."
	guide += " For the validation checklist item, review the relevant test source, registered policy and any available execution receipt. Mark the review item complete when its assigned evidence has been assessed. Report actual execution as observed or deferred to the assigned implementation, validation controller or CI step. This review has no validation execution or refresh capability, and never substitutes for required selected tests, current-head CI or readiness. Never invent a receipt."
	if request.retainedCompletionCheck {
		guide += " Verify these boundaries in the existing captured work without repeating the primary review."
	}
	return guide + " Keep the result within 8192 bytes. Give each distinct finding and source reference once. Omit progress commentary, introductions and Markdown fences."
}

func publishedDevelopmentReviewOutputSchema() value.Map {
	schema := developmentCompletionOutputSchema()
	fields := value.Obj(schema["properties"])
	text := value.Map{"type": "string"}
	texts := value.Map{"type": "array", "items": text}
	finding := value.Map{"type": "object", "additionalProperties": false, "required": []string{"description", "evidence"}, "properties": value.Map{
		"description": text, "evidence": texts, "path": text, "line": value.Map{"type": "integer"},
		"severity": text, "details": texts,
	}}
	fields["findings"] = value.Map{"type": "array", "items": value.Map{"anyOf": []value.Map{text, finding}},
		"description": "Actionable supported unexpected source defects only. Include location and supporting proof; put nonblocking observations in evidence."}
	fields["blockers"], fields["concerns"] = texts, texts
	return schema
}
