package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/issues"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) issueContext(ctx context.Context, req Request) (value.Map, error) {
	controller := issues.Controller{Loader: r.Engine.Config, API: r.API, Repository: r.Repository, Upstream: r.Engine.Upstream, Directory: r.Directory}
	selector := value.Obj(req.Inputs["issue"])
	if req.Inputs["issue"] != nil && selector == nil {
		return nil, errors.New("issue selector must be an object")
	}
	return controller.Context(ctx, selector, req.Invocation.Options)
}

func (r *Runtime) bindIssue(ctx context.Context, req Request) (Request, error) {
	snapshot, err := r.issueContext(ctx, req)
	if err != nil {
		return req, err
	}
	req.Inputs = value.Merge(req.Inputs, value.Map{})
	delete(req.Inputs, "issue_draft")
	req = req.withControllerEvidence("issue_draft", snapshot)
	req.Invocation.Instructions += " Draft locally using inputs.issue_draft and the original constraints. Return fields with only title and body. Use the selected repository template and maintainer conventions first. Where they leave a choice, apply issue_draft.field_conventions and the configured fallback_sections. Explain the observed problem and expected behavior. Include only supported triggers, reproduction steps and validation. Preserve unrelated content on edits. Omit placeholders, internal reports, tool attribution and speculative claims. Do not publish."
	prior := req.Validate
	req.Validate = func(report value.Map) error {
		if prior != nil {
			if err := prior(report); err != nil {
				return err
			}
		}
		return issues.ValidateFields(value.Obj(report["fields"]))
	}
	return req, nil
}
