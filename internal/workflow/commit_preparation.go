package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// commitSettings consumes the existing scoped commit-policy/message settings.
// Semantic prompts and selected providers are additional mandatory guidance.
// JSON rules remain deterministic and malformed JSON cannot select a fallback.
func (r *Runtime) commitSettings() (gitstate.CommitRules, string, error) {
	return r.scopedCommitSettings(nil)
}

func (r *Runtime) scopedCommitSettings(local value.Map) (gitstate.CommitRules, string, error) {
	var rules gitstate.CommitRules
	if r.Engine == nil {
		return rules, "", errors.New("commit preparation needs its owning engine")
	}
	split, e := r.Engine.Config.Effective(splitSkill, r.Repository, r.Engine.Upstream, local)
	if e != nil {
		return rules, "", e
	}
	message, e := r.Engine.Config.Effective("dk-workflows:dk-commit-message", r.Repository, r.Engine.Upstream, nil)
	if e != nil {
		return rules, "", e
	}
	raw := split.Options["policy"]
	selection, e := r.selectCommitPolicy(raw)
	if e != nil {
		return rules, "", e
	}
	if selection.call != nil || selection.prompt != "" {
		raw = nil
	}
	rules, e = parseCommitRules(raw, value.Int(message.Options["max_line_length"]))
	if e != nil {
		return rules, "", e
	}
	settings := value.Map{"split": split, "message": message, "rules": rules}
	if selection.call != nil {
		settings["provider"] = selection.call
	}
	return rules, value.MustDigest(settings), nil
}

func parseCommitRules(raw any, maxMessageLine int) (gitstate.CommitRules, error) {
	rules := gitstate.CommitRules{MaxMessageLine: maxMessageLine, RequiredTrailers: []string{}, Grouping: "semantic"}
	if raw != nil {
		policy := value.Obj(raw)
		text := value.String(policy["prompt"])
		if len(policy) != 1 || text == "" || len(text) > 64<<10 {
			return rules, errors.New("commit policy requires supported bounded deterministic rules; provider/prose policy unresolved")
		}
		// JSON null leaves an initialized struct unchanged. Only an explicit
		// object may select deterministic rules; raw absent/null policy above
		// remains the separate default-selection case.
		trimmed := strings.TrimSpace(text)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return rules, errors.New("commit policy rules require a JSON object root")
		}
		d := json.NewDecoder(strings.NewReader(text))
		d.DisallowUnknownFields()
		if e := d.Decode(&rules); e != nil {
			return rules, fmt.Errorf("unsupported commit policy rules: %w", e)
		}
		if d.Decode(new(any)) != io.EOF {
			return rules, errors.New("commit policy trailing/unknown data")
		}
	}
	return rules, rules.Validate()
}
func (r *Runtime) commitPreparationGate(request Request, scope gitstate.CommitScope) gitstate.CommitGate {
	return func(ctx context.Context, p gitstate.CommitPlan, boundary string) error {
		if request.ciFailureRound != nil {
			if err := r.inspectCIRound(ctx, request); err != nil {
				return err
			}
		}
		if e := r.verifyCommitAssessment(ctx, p); e != nil {
			return e
		}
		rules, governing, e := r.commitSettings()
		if e != nil {
			return e
		}
		if !value.Equal(rules, scope.Rules) || governing != scope.Governing {
			return errors.New("configured commit policy changed before effect; needs-refresh")
		}
		if r.Engine.DevelopmentGate != nil {
			if e = r.Engine.DevelopmentGate(ctx, request); e != nil {
				return e
			}
		}
		if r.PR == "" {
			if e = r.checkCommitRepository(ctx, scope.Base); e != nil {
				return e
			}
		}
		if r.PR != "" {
			pin, err := r.ReconcileExternal(context.WithValue(ctx, sourceEffectLockedKey{}, true), "editing", request)
			if err != nil {
				return err
			}
			if p.PublishedHead != "" && (pin.Pull.Head != p.PublishedHead || pin.Pull.BaseTip != p.Base || p.PullRequest != r.PR) {
				return errors.New("associated PR changed before authorized rewrite")
			}
		}
		candidate, action, e := r.commitAction(ctx, request, scope, p, boundary)
		if e != nil {
			return e
		}
		if e = r.CheckDecisionAction(ctx, candidate, action); e != nil {
			return e
		}

		if len(p.RewriteGroups) > 0 {
			source, e := r.commitRewritePermit(ctx, candidate, action)
			if e != nil {
				return e
			}
			expected := p.RewriteSources[boundary]
			if expected == "" && boundary == "commit" {
				expected = p.RewriteSource
			}
			if expected != "" && expected != source {
				return errors.New("rewrite source answer changed")
			}
		}
		return nil
	}
}

// PrepareDevelopmentCommits is reached after verified implementation, using a
// read-only semantic child to propose groups/messages. Go owns every Git effect.
func (r *Runtime) PrepareDevelopmentCommits(ctx context.Context, request Request) (gitstate.CommitPlan, error) {
	var plan gitstate.CommitPlan
	if len(request.commitImplementation) == 0 {
		return plan, errors.New("commit preparation requires current completed implementation evidence")
	}
	if r.Workspace == nil || r.Engine == nil || r.Engine.Lifecycle == nil {
		return plan, errors.New("owned retained workspace required for commit preparation")
	}
	retained, state, e := r.Workspace.ReconcileCommits(ctx)
	if e != nil {
		return plan, e
	}
	rules, governing, e := r.commitSettings()
	if e != nil {
		return plan, e
	}
	base, e := r.Workspace.CommitBase()
	if e != nil {
		return plan, e
	}
	if r.PR == "" && r.API != nil && !strings.HasPrefix(r.Repository, "path:") {
		base, e = r.defaultRevision(ctx)
		if e != nil {
			return plan, e
		}
	}
	publishedHead := ""
	if r.PR != "" {
		pin, e := r.ReconcileExternal(ctx, "editing", request)
		if e != nil {
			return plan, e
		}
		base = pin.Pull.BaseTip
		publishedHead = pin.Pull.Head
	}
	scope := gitstate.CommitScope{Implementation: request.commitImplementation, Task: request.ID + "/commit-preparation", Base: base, Governing: governing, Rules: rules, PublishedHead: publishedHead, PullRequest: r.PR, PlanningFault: r.commitPlanningFault}
	if retained.Task == scope.Task && value.Equal(retained.Implementation, scope.Implementation) && (state == "applied" || state == "prepared" || state == "not-applied") {
		if retained.Governing != governing || !value.Equal(retained.Rules, rules) || retained.Base != base {
			return plan, errors.New("retained commit policy/base changed; needs-refresh")
		}
		if state == "applied" {
			if e = r.verifyCommitAssessment(ctx, retained); e != nil {
				return plan, e
			}
			if e = r.Workspace.Check(ctx, "staging"); e != nil {
				return plan, e
			}
			_, e = gitstate.ValidateCommitSeries(ctx, r.Directory, base, retained.After.Head, rules)
			if e != nil {
				return retained, e
			}
			return retained, r.checkPreparedCommitResult(ctx, request, scope, retained)
		}
		return r.applyPreparedCommits(ctx, request, scope, retained.ID)
	}
	before, paths, e := r.Workspace.CommitChanges(ctx)
	if e != nil {
		return plan, e
	}
	if serviceIssue(ctx) && request.Invocation.Skill == config.DevelopSkill && r.PR == "" {
		if _, err := r.acceptedIssueImplementation(ctx, request.ID, request.commitImplementation, before); err != nil {
			return plan, err
		}
	}
	if len(paths) == 0 && base == before.Head {
		return plan, nil
	}
	series := value.Map{"base": base, "head": before.Head, "commits": []any{}}
	if base != before.Head {
		series, e = gitstate.Series(ctx, r.Directory, base, before.Head)
		if e != nil {
			return plan, e
		}
	}
	inputs := value.Map{"owned_changes": paths, "workspace": before, "whole_series": series, "commit_rules": rules, "configuration": governing, "implementation": scope.Implementation}
	if request.commitFirstDraft != nil {
		inputs["first_draft"] = request.commitFirstDraft
		if selection, supplied := request.Inputs["decision_scope"]; supplied {
			inputs["decision_scope"] = selection
		}
	}
	validation, err := r.commitImplementationValidation(ctx, request)
	if err != nil {
		return plan, err
	}
	if len(validation) > 0 {
		inputs["implementation_validation"] = validation
	}
	child := Request{ID: scope.Task, Role: "reviewer", commitAssessment: true, commitFirstDraft: request.commitFirstDraft, Invocation: config.Invocation{Skill: commitAssessmentSkill, Instructions: "Assess the complete supplied existing commit series and exact accepted owned paths. Return complete groups [{paths:[exact owned paths],message:string}] covering each owned path exactly once. Apply every configured grouping/size/message/trailer rule, preserve authorship/trailers and inherited commits. If the existing whole series needs splitting/grouping/message repair, return rewrite_groups [{sources:[original commit IDs],changes:[{path,content,mode,delete}],message}] covering every original author/date/trailer and identical intended final tree. Use source accepted-owned for current accepted uncommitted changes; preserve all original source mappings as well. This requires separate sourced history-rewrite permission. Do not execute Git or modify files. Return evidence, concerns and required completion checklist. Unsupported or contradictory rules must remain incomplete.", Agent: request.Invocation.Agent, Required: true}, Inputs: inputs, Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, Binding: request.Binding, Checklist: tasks.CompletionChecklist(), policyRoot: request.ID, policyOrigins: []string{request.ID, scope.Task}}
	if request.ciCommitReview {
		child, e = r.bindCIRepairCommitReview(ctx, child, request, publishedHead, before, series)
		if e != nil {
			return plan, e
		}
	}
	scope.PolicyProof, e = r.commitGuidance(ctx, request, scope.Task, governing, inputs, nil)
	if e != nil {
		return plan, e
	}
	bindCommitGuidance(&child, scope.PolicyProof)
	child.firstDraftCompletion, e = r.pinFirstDraftCompletion(ctx, child)
	if e != nil {
		return plan, e
	}
	var groups []gitstate.CommitGroup
	var rewrite []gitstate.RewriteGroup
	child.Validate = func(report value.Map) error {
		if scope.PolicyProof != nil && report["policy_digest"] != value.MustDigest(scope.PolicyProof) {
			return errors.New("assessment did not acknowledge selected commit policy")
		}
		if len(value.List(report["concerns"])) > 0 {
			return errors.New("commit assessment has unresolved concerns")
		}
		if raw, ok := report["rewrite_groups"]; ok {
			proposal, e := gitstate.RewriteProposal(raw)
			if e != nil {
				return e
			}
			if len(proposal) > 0 {
				rewrite = proposal
				return nil
			}
			// An explicit empty array can accompany an ordinary group plan.
			if proposal == nil || len(paths) > 0 && len(value.List(report["groups"])) == 0 {
				return errors.New("empty rewrite proposal")
			}
		}
		if len(paths) == 0 && value.List(report["groups"]) != nil && len(value.List(report["groups"])) == 0 {
			return nil
		}
		if len(value.List(report["groups"])) == 0 {
			return errors.New("commit assessment requires groups")
		}
		raw, e := json.Marshal(report["groups"])
		if e != nil {
			return e
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		return d.Decode(&groups)
	}
	out, e := r.Engine.execute(ctx, child, []string{config.DevelopSkill})
	if e != nil || !outcomeSatisfied(out) {
		return plan, errors.Join(e, errors.New("whole-series commit assessment unfinished"))
	}
	if e = child.Validate(out.Report); e != nil {
		return plan, e
	}
	current, e := r.Workspace.Snapshot(ctx)
	if e != nil || !value.Equal(before, current) {
		return plan, errors.New("consumed commit evidence changed during assessment")
	}
	scope.Assessment = value.Obj(value.Clone(out.NativeEvidence))
	if len(scope.Assessment) == 0 {
		return plan, errors.New("commit assessment lacks original native evidence")
	}
	if child.firstDraftCompletion && tasks.ValidateChecklistReport(child.Checklist, out.Report) != nil {
		scope.AssessmentCompletion, e = r.firstDraftCompletionProof(ctx, scope.Task, scope.Assessment)
		if e != nil {
			return plan, e
		}
	}
	if len(rewrite) > 0 {
		rewrite, scope.RewritePasses, e = r.reviewRewrite(ctx, request, scope, inputs, rewrite)
		if e != nil {
			return plan, e
		}
	}
	preview := gitstate.CommitPlan{RewritePasses: scope.RewritePasses, PolicyProof: scope.PolicyProof, Implementation: scope.Implementation, Assessment: scope.Assessment, AssessmentCompletion: scope.AssessmentCompletion,
		Task: scope.Task, Base: base, Governing: governing, Rules: rules, Before: before, Paths: paths, ReceiptPaths: paths, Groups: groups, RewriteGroups: rewrite}
	if len(rewrite) > 0 {
		preview.Groups = []gitstate.CommitGroup{}
		set := map[string]bool{}
		for _, path := range paths {
			set[path] = true
		}
		for _, g := range rewrite {
			for _, c := range g.Changes {
				set[c.Path] = true
			}
		}
		preview.Paths = []string{}
		for path := range set {
			preview.Paths = append(preview.Paths, path)
		}
		sort.Strings(preview.Paths)
	}
	if e = r.prepareCommitActions(ctx, request, scope, preview); e != nil {
		return plan, e
	}
	gate := r.commitPreparationGate(request, scope)
	if len(rewrite) > 0 {
		scope.RewriteSources = map[string]string{}
		for _, boundary := range []string{"stage", "commit"} {
			candidate, action, err := r.commitAction(ctx, request, scope, preview, boundary)
			if err != nil {
				return plan, err
			}
			source, err := r.commitRewritePermit(ctx, candidate, action)
			if err != nil {
				return plan, err
			}
			scope.RewriteSources[boundary] = source
		}
		source := scope.RewriteSources["commit"]
		gate = r.commitPreparationGate(request, scope)
		plan, e = r.Workspace.PlanRewrite(ctx, scope, rewrite, source, gate)
		if e != nil {
			return plan, e
		}
		return r.applyPreparedCommits(ctx, request, scope, plan.ID)
	}
	if len(paths) == 0 {
		_, e = gitstate.ValidateCommitSeries(ctx, r.Directory, base, before.Head, rules)
		return plan, e
	}
	plan, e = r.Workspace.PlanCommits(ctx, scope, groups, gate)
	if e != nil {
		return plan, e
	}
	return r.applyPreparedCommits(ctx, request, scope, plan.ID)
}

func (r *Runtime) commitAction(ctx context.Context, request Request, scope gitstate.CommitScope, p gitstate.CommitPlan, boundary string) (Request, policies.Action, error) {
	changes := []policies.Change{}
	modes := map[string]uint32{}
	raw, e := tasks.Git(ctx, r.Directory, "--no-replace-objects", "ls-tree", "-r", "-z", p.Before.Head)
	if e != nil {
		return request, policies.Action{}, e
	}
	for _, entry := range bytes.Split(raw, []byte{0}) {
		header, path, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		mode := uint32(0644)
		if strings.HasPrefix(string(header), "100755 ") {
			mode = 0755
		}
		modes[string(path)] = mode
	}
	for _, path := range p.Paths {
		file := p.Before.Files[path]
		if _, tracked := modes[path]; !tracked && (file.Kind == "" || file.Kind == "missing") {
			// A rewrite may create and delete this path between commits.
			// Its intermediate effects remain in rewriteStepChanges.
			continue
		}
		old, e := tasks.Git(ctx, r.Directory, "--no-replace-objects", "show", p.Before.Head+":"+path)
		c := policies.Change{Path: path, Kind: "modify"}
		if e == nil {
			c.Before = value.Hash(old)
			c.BeforeMode = modes[path]
		} else {
			if _, present := modes[path]; present {
				return request, policies.Action{}, errors.New("tracked commit blob unavailable")
			}
			c.Kind = "add"
		}
		if file.Kind == "" || file.Kind == "missing" {
			c.Kind = "delete"
		} else {
			c.After = file.Hash
			c.AfterMode = 0644
			if file.Mode != nil {
				c.AfterMode = *file.Mode
			} else if file.Executable {
				c.AfterMode = 0755
			}
		}
		if c.Before == c.After {
			if c.BeforeMode == c.AfterMode {
				continue
			}
			c.Kind = "mode"
		}
		changes = append(changes, c)
	}
	filtered := commitRenameChanges(changes)
	candidate := request
	candidate.ID = scope.Task
	if candidate.policyRoot == "" {
		candidate.policyRoot = request.ID
	}
	candidate.policyOrigins = appendPolicyOrigins(candidate.policyOrigins, request.ID, scope.Task)
	if candidate.Invocation.Skill == config.DevelopSkill {
		candidate.Invocation.Skill = "dk-workflows:dk-commit-message"
		candidate.Role = "implementation"
	}
	candidate.Inputs = value.Merge(request.Inputs, value.Map{"commit_preparation": value.Map{"task": scope.Task, "base": scope.Base, "governing": scope.Governing, "groups": p.Groups, "paths": p.Paths, "before": value.MustDigest(p.Before), "rewrite_groups": p.RewriteGroups}})
	candidate, e = r.attachDevelopment(ctx, candidate)
	if e != nil {
		return candidate, policies.Action{}, e
	}
	candidate = r.bindActionGate(candidate, ctx)
	var steps [][]policies.Change
	if len(p.RewriteGroups) > 0 {
		steps, e = r.rewriteStepChanges(ctx, p)
		if e != nil {
			return candidate, policies.Action{}, e
		}
	} else {
		// Each ordinary path is assigned once. Its exact HEAD-to-accepted effect
		// occurs in that group's commit; aggregate rename classification alone
		// cannot represent a deletion and later addition in separate commits.
		byPath := map[string]policies.Change{}
		for _, c := range changes {
			byPath[c.Path] = c
		}
		steps = [][]policies.Change{}
		for _, group := range p.Groups {
			step := []policies.Change{}
			for _, path := range group.Paths {
				c, ok := byPath[path]
				if !ok {
					return candidate, policies.Action{}, errors.New("commit group has no accepted path effect")
				}
				step = append(step, c)
			}
			steps = append(steps, commitRenameChanges(step))
		}
	}
	return candidate, policies.Action{Boundary: boundary, Changes: filtered, Steps: steps, Evidence: value.MustDigest(candidate.Inputs["commit_preparation"])}, nil
}
func (r *Runtime) commitRewritePermit(ctx context.Context, request Request, action policies.Action) (string, error) {
	g := request.actionGate
	if g == nil {
		return "", errors.New("rewrite lacks current action authority")
	}
	evidence, e := g.evidence(ctx, request)
	if e != nil {
		return "", e
	}
	action.Evidence = value.MustDigest(value.Map{"effect": action.Evidence, "consumed": evidence})
	c := policyWriteContext(request, nil)
	c.Evidence = evidence
	source, err := policies.RequiredActionPermit(ctx, g.control, request.DecisionPolicies, g.resolver, c, action, "history-rewrite")
	if err == nil {
		return source, nil
	}
	if request.DecisionPolicies != nil {
		for _, b := range request.DecisionPolicies.Bindings {
			if b.Policy.ID == "history-rewrite" {
				return "", err
			}
		}
	}
	if a := request.development; a != nil && g.originalResolver != nil {
		original := a.request(request)
		c = policyWriteContext(original, nil)
		c.Evidence = evidence
		return policies.RequiredActionPermit(ctx, a.Control, a.Original.SelectedPolicies, *g.originalResolver, c, action, "history-rewrite")
	}
	return "", err
}
func (r *Runtime) prepareCommitActions(ctx context.Context, request Request, scope gitstate.CommitScope, p gitstate.CommitPlan) error {
	for _, phase := range []string{"stage", "commit"} {
		candidate, action, e := r.commitAction(ctx, request, scope, p, phase)
		if e != nil {
			return e
		}
		g := candidate.actionGate
		for _, original := range []bool{false, true} {
			profile, resolver, selected := candidate.DecisionPolicies, g.resolver, candidate
			if original {
				if candidate.development == nil {
					continue
				}
				profile, resolver = candidate.development.Original.SelectedPolicies, *g.originalResolver
				selected = candidate.development.request(candidate)
			}
			ids, e := policies.ActionAssessmentPolicies(profile, resolver, policyWriteContext(selected, nil), action)
			if e != nil {
				return e
			}
			proposed := map[string]string{}
			if len(ids) > 0 {
				for _, c := range action.Changes {
					if c.After != "" {
						data, _, e := storage.ReadRegular(filepath.Join(r.Directory, c.Path), 8<<20)
						if e != nil {
							return e
						}
						proposed[c.Path] = string(data)
					}
				}
			}
			for _, id := range ids {
				if _, e = r.AssessDecisionAction(ctx, candidate, action, proposed, id, original); e != nil {
					return e
				}
			}
		}
		if e = r.CheckDecisionAction(ctx, candidate, action); e != nil {
			return e
		}
		if len(p.RewriteGroups) > 0 {
			if _, e = r.commitRewritePermit(ctx, candidate, action); e != nil {
				return e
			}
		}
	}
	return nil
}

func (r *Runtime) verifyCommitAssessment(ctx context.Context, p gitstate.CommitPlan) error {
	return gitstate.VerifyCommitAssessment(ctx, r.Locations, p)
}

func (r *Runtime) checkCommitRepository(ctx context.Context, base string) error {
	if strings.HasPrefix(r.Repository, "path:") {
		return nil
	}
	if r.API == nil {
		return errors.New("current repository write permission unavailable")
	}
	parts := strings.Split(strings.TrimPrefix(r.Repository, "remote:"), "/")
	if len(parts) != 3 {
		return errors.New("commit repository identity unavailable")
	}
	metadata, e := r.API.Call(ctx, "GET", "repos/"+parts[1]+"/"+parts[2], nil)
	if e != nil {
		return e
	}
	if value.Obj(value.Obj(metadata)["permissions"])["push"] != true {
		return errors.New("current repository write permission unavailable")
	}
	actual, e := r.defaultRevision(ctx)
	if e != nil {
		return e
	}
	if actual != base {
		return errors.New("commit target moved; refresh affected preparation")
	}
	return nil
}

func (r *Runtime) rewriteStepChanges(ctx context.Context, p gitstate.CommitPlan) ([][]policies.Change, error) {
	result := [][]policies.Change{}
	if len(p.RewriteGroups) == 0 {
		return result, nil
	}
	type state struct {
		hash string
		mode uint32
	}
	states := map[string]state{}
	raw, e := tasks.Git(ctx, r.Directory, "--no-replace-objects", "ls-tree", "-r", "-z", p.Base)
	if e != nil {
		return nil, e
	}
	modes := map[string]uint32{}
	for _, entry := range bytes.Split(raw, []byte{0}) {
		header, path, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		modes[string(path)] = 0644
		if strings.HasPrefix(string(header), "100755 ") {
			modes[string(path)] = 0755
		}
	}
	for _, path := range p.Paths {
		if mode, exists := modes[path]; exists {
			data, e := tasks.Git(ctx, r.Directory, "--no-replace-objects", "show", p.Base+":"+path)
			if e != nil {
				return nil, e
			}
			states[path] = state{value.Hash(data), mode}
		}
	}
	for _, group := range p.RewriteGroups {
		changes := []policies.Change{}
		for _, edit := range group.Changes {
			old := states[edit.Path]
			c := policies.Change{Path: edit.Path, Kind: "modify", Before: old.hash, BeforeMode: old.mode}
			if edit.Delete {
				if old.hash == "" {
					return nil, errors.New("rewrite deletes absent intermediate resource")
				}
				c.Kind = "delete"
				delete(states, edit.Path)
			} else {
				c.After = value.Hash([]byte(edit.Content))
				c.AfterMode = edit.Mode
				if old.hash == "" {
					c.Kind = "add"
				} else if old.hash == c.After && old.mode != c.AfterMode {
					c.Kind = "mode"
				}
				states[edit.Path] = state{c.After, c.AfterMode}
			}
			changes = append(changes, c)
		}
		result = append(result, commitRenameChanges(changes))
	}
	return result, nil
}

func commitRenameChanges(changes []policies.Change) []policies.Change {
	changes = append([]policies.Change{}, changes...)
	removed := map[int]bool{}
	for i := range changes {
		if changes[i].Kind != "add" {
			continue
		}
		for j := range changes {
			if changes[j].Kind == "delete" && !removed[j] && changes[j].Before == changes[i].After {
				changes[i].Kind = "rename"
				changes[i].PreviousPath = changes[j].Path
				changes[i].Before = changes[j].Before
				changes[i].BeforeMode = changes[j].BeforeMode
				removed[j] = true
				break
			}
		}
	}
	filtered := []policies.Change{}
	for i, c := range changes {
		if !removed[i] {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func (r *Runtime) applyPreparedCommits(ctx context.Context, request Request, scope gitstate.CommitScope, id string) (gitstate.CommitPlan, error) {
	p, e := r.Workspace.ApplyCommits(ctx, id, r.commitPreparationGate(request, scope), nil)
	if e != nil {
		return p, e
	}
	return p, r.checkPreparedCommitResult(ctx, request, scope, p)
}
func (r *Runtime) checkPreparedCommitResult(ctx context.Context, request Request, scope gitstate.CommitScope, p gitstate.CommitPlan) error {
	if e := gitstate.VerifyPreparedCommit(ctx, r.Directory, p); e != nil {
		return e
	}
	head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil || head != p.After.Head {
		return errors.New("prepared commit head advanced; refresh whole-series evidence")
	}
	if r.PR != "" {
		pin, e := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
		if e != nil {
			return e
		}
		if e = github.RequireWriteAccess(ctx, r.API, pin.Pull); e != nil {
			return e
		}
		if pin.Pull.BaseTip != scope.Base {
			return errors.New("target moved after local commit; refresh whole-series evidence")
		}
		if _, e = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", pin.Pull.Head, head); e != nil {
			accepted, err := r.acceptPublishedRewrite(ctx, request, pin)
			if err != nil {
				return err
			}
			if !accepted {
				return errors.New("remote moved after local commit; reconcile original accepted effect before dependent work")
			}
		}
	} else if e = r.checkCommitRepository(ctx, scope.Base); e != nil {
		return e
	}
	candidate, action, e := r.commitAction(ctx, request, scope, p, "commit")
	if e != nil {
		return e
	}
	return checkActionAuthorities(ctx, candidate, action)
}

// An unchanged published head may have been replaced by a separately authorized
// local series. This exception is bound to its retained receipt and exact PR,
// remote head, target, original native assessment and current sourced permits.
func (r *Runtime) acceptPublishedRewrite(ctx context.Context, request Request, pin github.LifecyclePin) (bool, error) {
	if r.Workspace == nil || r.PR == "" {
		return false, nil
	}
	head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if e != nil {
		return false, e
	}
	p, found, e := r.Workspace.PublishedRewrite(ctx, r.PR, pin.Pull.Head, pin.Pull.BaseTip, head)
	if e != nil || !found {
		return false, e
	}
	rules, governing, e := r.commitSettings()
	if e != nil {
		return false, e
	}
	if governing != p.Governing || !value.Equal(rules, p.Rules) {
		return false, errors.New("published rewrite policy changed; needs-refresh")
	}
	if e = r.verifyCommitAssessment(ctx, p); e != nil {
		return false, e
	}
	// Recognition of a retained rewrite consumes the development controller's
	// original exact action, even when current implementation freshness reaches
	// this observer through its child. Child assignment/permissions stay separate.
	if request.commitController != nil {
		if request.commitController.ID+"/commit-preparation" != p.Task {
			return false, errors.New("rewrite originating controller changed")
		}
		request = *request.commitController
	}
	scope := gitstate.CommitScope{Task: p.Task, Base: p.Base, Governing: p.Governing, Rules: p.Rules}
	for _, boundary := range []string{"stage", "commit"} {
		candidate, action, err := r.commitAction(ctx, request, scope, p, boundary)
		if err != nil {
			return false, err
		}
		if err = checkActionAuthorities(ctx, candidate, action); err != nil {
			return false, err
		}
		source, err := r.commitRewritePermit(ctx, candidate, action)
		if err != nil {
			return false, err
		}
		expected := p.RewriteSources[boundary]
		if expected == "" && boundary == "commit" {
			expected = p.RewriteSource
		}
		if expected == "" || source != expected {
			return false, errors.New("published rewrite lost original scoped permission")
		}
	}
	return true, nil
}

// A changed explicit reassessment may supersede an exact unapplied preparation;
// its original plan/native evidence remains in the workspace's retired history.
func (r *Runtime) retireSupersededCommitPreparation(ctx context.Context, child Request) error {
	p, state, e := r.Workspace.ReconcileCommits(ctx)
	if e != nil {
		return e
	}
	if (state != "prepared" && state != "not-applied") || p.Task != strings.TrimSuffix(child.ID, "/implementation")+"/commit-preparation" || !tasks.Continued(ctx).Retry {
		return nil
	}
	key := tasks.Key(r.Effects.Subject, child.ID, "dk-workflows-go:leaf", nil)
	manifest, e := r.Effects.Read()
	if e != nil {
		return e
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	saved, e := r.Effects.Saved(entry)
	if e != nil {
		return e
	}
	capture := tasks.Capture{Key: key, Subject: r.Effects.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"]), Cacheable: true}
	if r.Effects.Describe(capture, entry)["reusable"] != true {
		return errors.New("superseded preparation requires terminal original implementation")
	}
	bindingRaw, e := base64.StdEncoding.Strict().DecodeString(value.String(value.Obj(saved["native_execution"])["evidence"]))
	if e != nil {
		return e
	}
	binding, e := value.Object(bindingRaw)
	if e != nil {
		return e
	}
	if len(p.Implementation) == 0 || !value.Equal(value.Obj(binding["invocation"])["native_result"], p.Implementation) {
		return errors.New("superseded preparation lost original implementation binding")
	}
	if _, e = tasks.ValidateNativeReceipt(ctx, r.Locations, child.ID, p.Implementation); e != nil {
		return e
	}
	old, e := r.Effects.CapturedAssignment(capture)
	if e != nil {
		return e
	}
	inputs := value.Obj(value.Obj(old["request"])["inputs"])
	changed := false
	for _, field := range []string{"requirements", "selected_designs", "alternatives_evidence", "original_request"} {
		changed = changed || !value.Equal(inputs[field], child.Inputs[field])
	}
	if !changed {
		return nil
	}
	return r.Workspace.RetirePreparedCommits(ctx, p.ID)
}
