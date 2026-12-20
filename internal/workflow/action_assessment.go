package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AssessWrite is a controller operation performed before assigning an edit. It
// starts one separate read-only semantic task through the existing engine; it is
// deliberately absent from editing workers' tool catalogs. A worker label or
// report cannot insert an assessment or supply the independent receipt.
func (r *Runtime) AssessWrite(ctx context.Context, request Request, path, content, expected, policy string, original bool) (*policies.Assessment, error) {
	if len(content) > 8<<20 {
		return nil, errors.New("source content exceeds limit")
	}
	if !sourceSelected(path, sourcePaths(request)) {
		return nil, errors.New("assessment outside assigned source scope")
	}
	if _, err := tasks.SelectSourcePaths(ctx, r.Directory, []string{path}); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(r.Directory)
	if err != nil {
		return nil, err
	}
	physical := filepath.Join(root, filepath.FromSlash(path))
	parent, err := storage.ResolveExisting(filepath.Dir(physical))
	if err != nil {
		return nil, err
	}
	physical = filepath.Join(parent, filepath.Base(physical))
	relative, err := filepath.Rel(root, physical)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, errors.New("assessment leaves source root")
	}
	if info, err := os.Lstat(physical); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("assessment requires regular source endpoint")
	}
	action, err := writeDecisionAction(physical, writeArguments{Path: path, Content: content, Expected: expected})
	if err != nil {
		return nil, err
	}
	if filepath.ToSlash(relative) != filepath.ToSlash(filepath.Clean(path)) {
		copy := action.Changes[0]
		copy.Path = filepath.ToSlash(relative)
		action.Changes = append(action.Changes, copy)
	}
	proposed := map[string]string{filepath.ToSlash(filepath.Clean(path)): content}
	proposed[filepath.ToSlash(relative)] = content
	return r.AssessDecisionAction(ctx, request, action, proposed, policy, original)
}

// AssessDecisionAction uses the existing native task/claim/allowance boundary.
// Its immutable original and SDK receipt are checked again on every gate use.
// It assesses applicability; even an applicable completed result grants no permit.
func (r *Runtime) AssessDecisionAction(ctx context.Context, request Request, action policies.Action, proposed map[string]string, policy string, original bool) (*policies.Assessment, error) {
	if r.Engine == nil || r.Engine.Worker == nil {
		return nil, errors.New("independent semantic worker unavailable; action remains pending")
	}
	var err error
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		return nil, err
	}
	request = r.bindActionGate(request, ctx)
	g := request.actionGate
	evidence, err := g.evidence(ctx, request)
	if err != nil {
		return nil, err
	}
	action.Evidence = value.MustDigest(value.Map{"effect": action.Evidence, "consumed": evidence})
	control, resolver, profile := g.control, g.resolver, request.DecisionPolicies
	candidate := request
	if original {
		a := request.development
		if a == nil || a.Current == nil {
			return nil, errors.New("original decision authority unavailable")
		}
		if err = a.Current(ctx); err != nil {
			return nil, err
		}
		candidate = a.request(request)
		control, resolver, profile = a.Control, *g.originalResolver, a.Original.SelectedPolicies
	}
	if profile == nil {
		return nil, errors.New("unknown semantic policy authority")
	}
	if err = validateProposedAction(action, proposed); err != nil {
		return nil, err
	}
	if err = action.Validate(); err != nil {
		return nil, err
	}
	c := policyWriteContext(candidate, nil)
	c.Evidence = evidence
	selected, err := policies.SelectedAssessment(ctx, control, profile, resolver, c, action, policy)
	if err != nil || selected != nil {
		return selected, err
	}
	var binding *policies.Binding
	for _, b := range profile.Bindings {
		if b.Policy.ID == policy {
			copy := b
			binding = &copy
			break
		}
	}
	if binding == nil {
		return nil, errors.New("unknown semantic policy")
	}
	if !policies.SemanticAssessmentRequired(binding.Policy) {
		return nil, errors.New("deterministic path/change rules cannot be waived by semantic assessment")
	}
	if err = resolver.Current(profile.Request, *binding); err != nil {
		return nil, err
	}
	governingEvidence, err := resolver.AssessmentEvidence(profile.Request, *binding)
	if err != nil {
		return nil, err
	}
	resourceEvidence, err := resolver.ResourceEvidence(ctx, *binding)
	if err != nil {
		return nil, err
	}
	governingEvidence["resource_scope"] = resourceEvidence
	encodedGoverning, err := value.Canonical(governingEvidence)
	if err != nil || len(encodedGoverning) > 16<<10 {
		return nil, errors.New("governing evidence including resource identity exceeds bounded assessment context")
	}
	scope, err := resolver.AssessmentActionScope(ctx, control, c, action, *binding)
	if err != nil {
		return nil, err
	}
	assessment := candidate
	// Policy identity separates native receipts and retry allowances even when
	// selectors coincide. Fresh consumed evidence changes the retained assignment,
	// not its task identity: the existing engine must authorize any refresh.
	identityContext, identityAction := c, action
	identityContext.Evidence, identityAction.Evidence = "", ""
	identity := value.MustDigest(value.Map{"policy": policy, "authority": binding.Authority, "original": original, "scope": policies.AssessmentScope(identityContext, identityAction, binding.Policy)})
	assessment.ID = request.ID + "/decision-assessment/" + identity[:24]
	assessment.decisionAssessment = true
	assessment.Contract = candidate.Contract + "/decision-action-semantic-v1"
	assessment.Role = "reviewer"
	assessment.BehaviorRole = ""
	assessment.Checklist = nil
	assessment.Validate = nil
	assessment.Invocation = config.Invocation{Instructions: "Independently assess ONLY whether the supplied binding human-decision rule applies to the exact proposed action. Read relevant source evidence using read-only tools. Do not edit, publish, infer permission or treat the editing worker's safe/correct labels as evidence. Return complete, findings, evidence, summary, and exact top-level policy, scope, applicability (applicable, not_applicable, unknown), reason. Unknown/unresolved evidence must be unknown. A completed assessment never grants action permission.", Agent: request.Invocation.Agent}
	selectedCandidate, err := bindStageInputs(candidate)
	if err != nil {
		return nil, err
	}
	assessment.Inputs = value.Map{"policy": governingEvidence, "policy_id": policy, "scope": scope, "action": action, "consumed_evidence": evidence, "proposed_changes": proposed, "selected_inputs": selectedCandidate.Inputs}
	// This child has its own explicit input contract. Preserve source selection,
	// while admitting only controller-generated fields, including the already
	// projected original evidence; never broaden the editing assignment itself.
	if selectedCandidate.Binding != nil {
		childBinding := *selectedCandidate.Binding
		keys := []string{"policy", "policy_id", "scope", "action", "consumed_evidence", "proposed_changes", "selected_inputs"}
		childBinding.Inputs = &keys
		assessment.Binding = &childBinding
	}
	// Preserve the original role/task applicability while the new worker receives
	// only read-only capabilities from its explicit reviewer role.
	assessment.policyOrigins = appendPolicyOrigins(assessment.policyOrigins, request.ID)
	engine := *r.Engine
	engine.Lifecycle = control
	out, err := engine.execute(ctx, assessment, []string{"decision-action-controller"})
	if err != nil {
		return nil, err
	}
	if err = validateDecisionAssessment(out, policy, scope); err != nil {
		return nil, err
	}
	after, err := g.evidence(ctx, request)
	if err != nil {
		return nil, err
	}
	if after != evidence {
		return nil, errors.New("consumed action evidence changed during independent assessment; needs-refresh")
	}
	reference := out.NativeEvidence
	if reference == nil {
		reference, err = tasks.NativeReceiptReference(ctx, r.Locations, assessment.ID, out.Evidence, out.Original, out.NativeReceipt)
		if err != nil {
			return nil, err
		}
	}
	if err = policies.RecordAssessment(ctx, control, profile, resolver, c, action, policy, assessment.ID, reference, value.String(out.Report["applicability"]), value.String(out.Report["reason"])); err != nil {
		return nil, err
	}
	return policies.SelectedAssessment(ctx, control, profile, resolver, c, action, policy)
}

func validateDecisionAssessment(out Outcome, policy, scope string) error {
	if !out.Complete || (out.NativeEvidence == nil && (out.Evidence == "" || out.NativeReceipt == nil || len(out.Original) == 0)) {
		return errors.New("independent assessment requires complete native original and SDK receipt")
	}
	if out.Report["policy"] != policy || out.Report["scope"] != scope {
		return errors.New("independent assessment changed assigned policy/scope")
	}
	return nil
}

func validateProposedAction(action policies.Action, proposed map[string]string) error {
	total := 0
	for _, change := range action.Changes {
		if change.After == "" {
			continue
		}
		content, ok := proposed[change.Path]
		if !ok && change.Kind == "rename" {
			content, ok = proposed[change.PreviousPath]
		}
		if !ok || value.Hash([]byte(content)) != change.After {
			return errors.New("semantic assessment requires exact proposed bytes, not content hashes or worker safety claims")
		}
		total += len(content)
		if total > 32<<10 {
			return errors.New("semantic candidate exceeds bounded assessment context; subdivide the action")
		}
	}
	return nil
}
