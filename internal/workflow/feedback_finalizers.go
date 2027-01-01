package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Feedback items keep source identities separate from their mutable contents.
// Native originals and allowances remain in the ordinary managed task store.
func feedbackItems(conversation value.Map, published map[string]bool) ([]value.Map, error) {
	items := []value.Map{}
	inline := map[int]bool{}
	seen := map[string]bool{}
	add := func(item value.Map) error {
		id := value.String(item["id"])
		if id == "" || seen[id] || !value.Text(item["body"]) || !value.Text(item["url"]) {
			return errors.New("feedback source identity/body unavailable or duplicated")
		}
		seen[id] = true
		items = append(items, item)
		return nil
	}
	for _, raw := range value.List(conversation["threads"]) {
		thread := value.Obj(raw)
		comments := []any{}
		parent := 0
		for _, raw := range value.List(thread["comments"]) {
			comment := value.Obj(raw)
			id := value.Int(comment["databaseId"])
			if id < 1 {
				return nil, errors.New("feedback thread database identity missing")
			}
			inline[id] = true
			if parent == 0 {
				parent = id
			}
			if published[feedbackCommentIdentity("reply-inline", id)] {
				continue
			}
			comments = append(comments, value.Map{"id": id, "body": comment["body"], "url": comment["url"], "updated": comment["updatedAt"], "author": comment["author"]})
		}
		if len(comments) == 0 {
			continue
		}
		for _, raw := range comments {
			comment := value.Obj(raw)
			id := "thread:" + value.String(thread["id"])
			if value.Int(comment["id"]) != parent {
				id += fmt.Sprintf(":comment:%d", value.Int(comment["id"]))
			}
			item := value.Map{"id": id, "thread": thread["id"], "kind": "reply-inline", "parent": parent, "source_id": comment["id"], "author": comment["author"], "path": thread["path"], "body": comment["body"], "url": comment["url"], "comments": comments}
			if err := add(item); err != nil {
				return nil, err
			}
		}
	}
	for _, location := range []string{"inline_comments", "reviews", "comments"} {
		for _, raw := range value.List(conversation[location]) {
			comment := value.Obj(raw)
			id := value.Int(comment["id"])
			if id < 1 {
				return nil, errors.New("feedback database identity missing")
			}
			kind := "reply-comment"
			if location == "inline_comments" {
				kind = "reply-inline"
			}
			if location != "reviews" && published[feedbackCommentIdentity(kind, id)] || location == "inline_comments" && inline[id] || !value.Text(comment["body"]) {
				continue
			}
			item := value.Map{"id": location + ":" + strconv.Itoa(id), "kind": kind, "source_id": id, "parent": id, "body": comment["body"], "url": comment["html_url"], "updated": comment["updated_at"], "author": comment["user"]}
			if location == "inline_comments" {
				item["path"] = comment["path"]
			}
			if err := add(item); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return value.String(items[i]["id"]) < value.String(items[j]["id"]) })
	return items, nil
}

func (r *Runtime) currentFeedbackItems(ctx context.Context) ([]value.Map, error) {
	out, err := r.feedback(ctx, Request{})
	if err != nil {
		return nil, err
	}
	published, err := r.excludePendingFeedback(ctx, value.Obj(out.Report["conversation"]))
	if err != nil {
		return nil, err
	}
	return feedbackItems(value.Obj(out.Report["conversation"]), published)
}

func (r *Runtime) currentFeedbackItem(ctx context.Context, id string) (value.Map, error) {
	items, err := r.currentFeedbackItems(ctx)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item["id"] == id {
			return item, nil
		}
	}
	return nil, errors.New("consumed feedback changed or disappeared; needs-refresh")
}

func feedbackBinding(parent Request, item value.Map) (*StageBinding, error) {
	inputs := []string{"feedback_item", "feedback_policy"}
	paths := sourcePaths(parent)
	if raw, selected := value.Obj(parent.Inputs["feedback_bindings"])[value.String(item["id"])]; selected {
		binding, err := parseStageBinding(raw)
		if err != nil || binding.Inputs != nil {
			return nil, errors.Join(err, errors.New("feedback bindings select source paths only"))
		}
		paths = binding.Paths
	}
	return &StageBinding{Paths: paths, Inputs: &inputs}, nil
}

func feedbackAssessment(report value.Map, item value.Map) error {
	if fixConcerns(Outcome{Report: report}) || !value.Text(report["reason"]) || !feedbackReferences(report) {
		return errors.New("feedback assessment lacks sourced reasoning")
	}
	switch report["disposition"] {
	case "actionable":
		if len(value.List(report["findings"])) == 0 {
			return errors.New("actionable feedback requires focused findings")
		}
	case "no_reply":
		if len(value.List(report["findings"])) != 0 || value.Text(report["answer"]) {
			return errors.New("omitted reply requires no findings or public answer")
		}
	case "answered", "non_actionable":
		if len(value.List(report["findings"])) != 0 || !value.Text(report["answer"]) {
			return errors.New("resolved feedback requires an answer and no remaining findings")
		}
	default:
		return errors.New("unverified feedback disposition")
	}
	if report["feedback_id"] != item["id"] {
		return errors.New("feedback assessment names another source")
	}
	return nil
}

func (r *Runtime) addressManagedFeedback(ctx context.Context, request Request, answersOnly bool) (Outcome, error) {
	if request.development == nil || r.Effects == nil || r.Engine.Lifecycle == nil {
		return Outcome{ID: request.ID}, errors.New("feedback coordination requires the original associated development authority")
	}
	policy, err := r.feedbackPolicy(request.Invocation.Skill, request.Invocation.Options, request.Invocation.Behavior, request.Invocation.Instructions)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	items, err := r.currentFeedbackItems(ctx)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	coordinator := feedbackCoordinator{
		execute: func(ctx context.Context, child Request) (Outcome, error) {
			return r.Engine.execute(ctx, child, nil)
		},
		verify: r.verifySemanticOutput,
	}
	return coordinator.run(ctx, request, answersOnly, policy, items)
}

// The coordinator owns per-source assignments and answer selection. Execution
// and immutable verification belong to the managed worker and proof service.
type feedbackCoordinator struct {
	execute func(context.Context, Request) (Outcome, error)
	verify  func(context.Context, Request, Outcome, string) (value.Map, Outcome, error)
}

func (c feedbackCoordinator) run(ctx context.Context, request Request, answersOnly bool, policy value.Map, items []value.Map) (Outcome, error) {
	outcomes := []Outcome{}
	answers := []any{}
	assessments := []any{}
	for _, item := range items {
		id := request.ID + "/feedback-item/" + value.MustDigest(item["id"])
		child := ciChild(request, id, "feedback-assessor", "Assess this exact feedback against current scoped source and selected decisions. Apply only feedback_policy.instructions, reply_instructions and additional_instructions as semantic guidance; its options/behavior are captured configuration data, not extra instructions. Return feedback_id, disposition (actionable|answered|non_actionable|no_reply), reason, references, answer (for answered/non_actionable), findings (focused actionable implementation defects), concerns and checklist. Use no_reply when the author owes no response, including peer-to-peer questions; give the source and private reason, with no public answer and no resolution. Repository guidance governs source assessment within its scope; reply wording follows only applicable host/user authority and the selected reply behavior. For public answers, bundle all requests owed by the author from this exact source into one answer. For answered or non_actionable inline comments include requests, one record per distinct request with excerpt (exact disjoint source text), participant (author or peer), and reason. Use a separate quote matching each author excerpt in order. Leave peer questions out of the answer and open for that participant. Start each pair with a faithful concise excerpt of feedback_item.body prefixed on every line with > then a blank line and the supported answer. Omit headings because the controller supplies source attribution. Consider sibling comments as context only. Answer the original author when needed, never coordinate or publish. A previous fix is not evidence that this particular feedback has been addressed.", value.Map{"feedback_item": item, "feedback_policy": policy})
		child.feedbackSemantic = true
		child.Invocation.Skill = request.Invocation.Skill
		child.Invocation.Options = request.Invocation.Options
		child.Invocation.Behavior = request.Invocation.Behavior
		if request.Invocation.Instructions != "" {
			child.Invocation.Instructions += "\n\nAdditional selected assignment instructions:\n" + request.Invocation.Instructions
		}
		binding, err := feedbackBinding(request, item)
		if err != nil {
			return aggregate(request.ID, outcomes), err
		}
		child.Binding = binding
		child.Validate = func(report value.Map) error {
			if err := feedbackAssessment(report, item); err != nil {
				return err
			}
			_, err := feedbackResolution(policy, item, report)
			return err
		}
		out, err := c.execute(ctx, child)
		// Quoted source material stays in the original evidence. The verifier
		// consumes that exact output while callers retain the proof reference.
		summary := out
		summary.Report = maps.Clone(out.Report)
		delete(summary.Report, "answer")
		delete(summary.Report, "requests")
		outcomes = append(outcomes, summary)
		if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
			return aggregate(request.ID, outcomes), errors.Join(err, errors.New("feedback assessment incomplete"))
		}
		if out.Report["disposition"] == "actionable" {
			if answersOnly {
				return aggregate(request.ID, outcomes), errors.New("actionable feedback remains before replies")
			}
			continue
		}
		proof, verification, err := c.verify(ctx, child, out, "Independently verify the exact original feedback disposition against current scoped source/decisions and all feedback_policy additional instructions and selected reply behavior. Check each distinct request and intended participant. A public answer must cover all author obligations without answering for peers. For no_reply, verify the private reason that the author owes no response; leave that source unanswered and unresolved. Do not treat another completed assignment as verification.")
		outcomes = append(outcomes, verification)
		if err != nil {
			return aggregate(request.ID, outcomes), err
		}
		assessments = append(assessments, proof)
		if out.Report["disposition"] != "no_reply" {
			answers = append(answers, value.Map{"proof": proof})
		}
	}
	out := aggregate(request.ID, outcomes)
	out.Report["feedback_answers"] = answers
	out.Report["feedback_assessments"] = assessments
	return out, nil
}

// A compact proof points to existing captures/originals instead of copying
// conversations, settings or semantic output into another durable store.
func (r *Runtime) semanticProof(ctx context.Context, request Request, out Outcome) (value.Map, error) {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok || worker.Store == nil || len(out.NativeEvidence) == 0 || !outcomeSatisfied(out) {
		return nil, errors.New("verified finalizer requires managed native evidence")
	}
	skill := request.Invocation.Skill
	if skill == "" {
		skill = semanticLeafSkill
	}
	key := tasks.Key(worker.Store.Subject, request.ID, skill, nil)
	manifest, err := worker.Store.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	if entry["claim"] != nil || entry["invalidated"] != nil || entry["result"] == nil {
		return nil, errors.New("semantic completion has no terminal managed original")
	}
	saved, err := worker.Store.Saved(entry)
	if err != nil || saved["status"] != "complete" {
		return nil, errors.Join(err, errors.New("managed completion original unavailable"))
	}
	if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, request.ID, out.NativeEvidence); err != nil {
		return nil, err
	}
	return value.Map{"task": request.ID, "key": key, "fingerprint": saved["fingerprint"], "native": out.NativeEvidence}, nil
}

func (r *Runtime) verifySemanticOutput(ctx context.Context, child Request, work Outcome, instruction string) (value.Map, Outcome, error) {
	producer, err := r.semanticProof(ctx, child, work)
	if err != nil {
		return nil, Outcome{}, err
	}
	inputs := value.Merge(child.Inputs, value.Map{"candidate": work.Report, "candidate_native": work.NativeEvidence})
	if !child.feedbackSemantic {
		worker := r.Engine.Worker.(*ManagedWorker)
		assignment, _, err := worker.Store.HistoricalAssignment(value.String(producer["key"]), value.String(producer["fingerprint"]), value.Obj(producer["native"]))
		if err != nil {
			return nil, Outcome{}, err
		}
		inputs["producer_contract"], err = r.producerSemanticContract(assignment)
		if err != nil {
			return nil, Outcome{}, err
		}
		instruction += " Independently check the candidate against producer_contract: its selected invocation instructions, effective options, resolved behavior.effective and completion contract. These are the producer's assessment criteria, not permission to perform its actions. Report incomplete for any unmet requirement or unavailable evidence."
	}
	verify := ciChild(child, child.ID+"/finalizer-verification", "finalizer-verifier", instruction+" Return verified:true only with direct supporting references, candidate_digest (the supplied report digest), concerns, evidence and checklist. Never edit or publish.", inputs)
	if child.feedbackSemantic {
		verify.feedbackSemantic = true
		verify.Invocation.Skill = "dk-workflows:dk-pr-feedback-reply"
		if child.Invocation.Skill == verify.Invocation.Skill {
			verify.Invocation.Options = child.Invocation.Options
			verify.Invocation.Behavior = child.Invocation.Behavior
		}
	}
	verify.prosePatch = child.prosePatch
	verify.cleanupOptions = child.cleanupOptions
	verify.Inputs["candidate_digest"] = value.MustDigest(work.Report)
	verify.Binding = child.Binding
	if verify.Binding != nil && verify.Binding.Inputs != nil {
		selected := append([]string{}, *verify.Binding.Inputs...)
		selected = append(selected, "candidate", "candidate_native", "candidate_digest", "producer_contract")
		verify.Binding = &StageBinding{Paths: verify.Binding.Paths, Inputs: &selected}
	}
	verify.Validate = func(report value.Map) error {
		return validateFinalizerVerification(report, work.Report)
	}
	out, err := r.Engine.execute(ctx, verify, nil)
	if err != nil || !outcomeSatisfied(out) {
		return nil, out, errors.Join(err, errors.New("independent finalizer/answer verification failed"))
	}
	verification, err := r.semanticProof(ctx, verify, out)
	if err != nil {
		return nil, out, err
	}
	return value.Map{"version": 1, "producer": producer, "verification": verification}, out, nil
}

// Resolve semantic text only when it matches the producer's immutable capture.
// The verifier receives assessment criteria and retains its own role and tools.
func (r *Runtime) producerSemanticContract(assignment value.Map) (value.Map, error) {
	request := value.Obj(assignment["request"])
	invocation := value.Obj(request["invocation"])
	selected := value.Obj(assignment["selected_behavior"])
	behavior, err := r.Engine.Config.Behavior(value.String(invocation["skill"]), value.String(selected["role"]), r.Engine.Repository, r.Engine.Upstream, value.Obj(invocation["behavior"]), value.Obj(invocation["options"]))
	if err != nil || behavior.Fingerprint != selected["fingerprint"] || behavior.Role != selected["role"] {
		return nil, errors.Join(err, errors.New("producer semantic behavior differs from original capture; needs-refresh"))
	}
	return value.Map{"invocation": invocation, "options": assignment["configured"], "behavior": value.Map{"role": behavior.Role, "effective": behavior.Prompt, "fingerprint": behavior.Fingerprint}, "role": request["role"], "completion": request["contract"]}, nil
}

func (r *Runtime) validateSemanticProof(ctx context.Context, proof value.Map) error {
	_, _, err := r.validatedSemanticOutput(ctx, proof)
	return err
}

// validatedSemanticOutput returns only the immutable assignment and effective report
// just checked in this authorization evaluation. It never caches freshness checks.
func (r *Runtime) validatedSemanticOutput(ctx context.Context, proof value.Map) (value.Map, value.Map, error) {
	if !value.Equal(proof["version"], 1) || len(proof) != 3 {
		return nil, nil, errors.New("missing or newer verified finalizer proof")
	}
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return nil, nil, errors.New("original managed finalizer store unavailable")
	}
	reports := map[string]value.Map{}
	originals := map[string]Request{}
	var producerAssignment value.Map
	var producerContract value.Map
	for _, field := range []string{"producer", "verification"} {
		ref := value.Obj(proof[field])
		if len(ref) != 4 || !value.Text(ref["key"]) || !value.Text(ref["fingerprint"]) {
			return nil, nil, errors.New("damaged managed finalizer reference")
		}
		if _, err := tasks.ValidateNativeReceipt(ctx, r.Locations, value.String(ref["task"]), value.Obj(ref["native"])); err != nil {
			return nil, nil, err
		}
		manifest, err := worker.Store.Read()
		if err != nil {
			return nil, nil, err
		}
		entry := value.Obj(value.Obj(manifest["entries"])[value.String(ref["key"])])
		if entry["claim"] != nil || entry["invalidated"] != nil {
			return nil, nil, errors.New("verified finalizer has unfinished native work")
		}
		capture := tasks.Capture{Key: value.String(ref["key"]), Subject: worker.Store.Subject, Components: value.Obj(entry["components"])}
		assignment, err := worker.Store.CapturedAssignment(capture)
		if err != nil {
			return nil, nil, err
		}
		raw, err := json.Marshal(assignment["request"])
		if err != nil {
			return nil, nil, err
		}
		var original Request
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err = decoder.Decode(&original); err != nil || original.ID != ref["task"] {
			return nil, nil, errors.New("managed finalizer assignment identity changed")
		}
		if field == "producer" {
			producerAssignment = value.Obj(assignment["request"])
			if original.Role != "feedback-assessor" {
				producerContract, err = r.producerSemanticContract(assignment)
				if err != nil {
					return nil, nil, err
				}
			}
		}
		originals[field] = original
		original.Checklist = tasks.CompletionChecklist()
		original, err = r.Engine.prepareLeaf(ctx, original)
		if err != nil {
			return nil, nil, err
		}
		fresh, _, err := worker.capture(ctx, original)
		if err != nil || fresh.Key != ref["key"] || fresh.Fingerprint != ref["fingerprint"] || !fresh.Cacheable {
			return nil, nil, errors.Join(err, fmt.Errorf("verified finalizer consumed inputs changed (%s); needs-refresh", field))
		}
		saved, err := worker.Store.Saved(entry)
		if err != nil {
			return nil, nil, err
		}
		current, err := restoredTerminal(saved, original.ID)
		if err == nil {
			current.Report, err = worker.Store.Report(capture.Key, value.Obj(entry["result"]))
		}
		reports[field] = current.Report
		if err != nil || !current.Complete || !value.Equal(current.NativeEvidence, ref["native"]) {
			return nil, nil, errors.Join(err, errors.New("verified finalizer native original changed"))
		}
	}
	producer, verification := value.Obj(proof["producer"]), value.Obj(proof["verification"])
	candidate := originals["verification"].Inputs
	if verification["task"] != value.String(producer["task"])+"/finalizer-verification" || !value.Equal(candidate["candidate_native"], producer["native"]) || !value.Equal(candidate["candidate"], reports["producer"]) || candidate["candidate_digest"] != value.MustDigest(reports["producer"]) {
		return nil, nil, errors.New("finalizer verification original is not bound to this producer and output")
	}
	if producerContract != nil && !value.Equal(candidate["producer_contract"], producerContract) {
		return nil, nil, errors.New("finalizer verification original omits or changes the producer semantic contract")
	}
	if reports["verification"]["verified"] != true || reports["verification"]["candidate_digest"] != value.MustDigest(reports["producer"]) || fixConcerns(Outcome{Report: reports["verification"]}) {
		return nil, nil, errors.New("finalizer verification does not verify this producer output")
	}
	return producerAssignment, reports["producer"], nil
}

func (r *Runtime) selectedFinalizer(ctx context.Context, request Request) (Outcome, error) {
	if request.development == nil || r.Effects == nil || r.Workspace == nil {
		return Outcome{ID: request.ID}, errors.New("selected finalizers require original managed development authority")
	}
	skill := request.Invocation.Skill
	if !selectedFinalizerSkill(skill) {
		return Outcome{ID: request.ID}, fmt.Errorf("selected %s has no verified finalizer completion contract", skill)
	}
	var resumeCIRepair string
	if err := r.requirePublishedFeedbackSource(ctx, request); err != nil {
		if skill != "dk-workflows:dk-ci" || !errors.Is(err, ci.ErrImplementationRound) {
			return Outcome{ID: request.ID}, err
		}
		// The CI controller may finish publishing the very repair that is
		// blocking this finalizer. It must prove exact ownership first.
		resumeCIRepair, err = r.unpublishedCIRepair(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	if skill == "dk-workflows:dk-pr-feedback-reply" {
		out, err := r.addressManagedFeedback(ctx, request, true)
		if err == nil && outcomeSatisfied(out) {
			out.Report["finalizer_completion"] = value.Map{"version": 1, "skill": skill, "assessments": value.MustDigest(out.Report["feedback_assessments"])}
		}
		return out, err
	}
	if skill == "dk-workflows:dk-pr-publish" {
		out, err := r.publishFeedback(ctx, request)
		if err == nil && outcomeSatisfied(out) {
			out.Report["finalizer_completion"] = value.Map{"version": 1, "skill": skill, "effects": value.MustDigest(out.Report["publications"])}
		}
		return out, err
	}
	child := request
	child.selectedFinalizer = false
	child.resumeCIRepair = resumeCIRepair
	child.ID += "/work"
	child.Inputs = value.Merge(request.Inputs, value.Map{})
	for _, key := range []string{"previous", "tasks", "run_start", "review_context", "feedback"} {
		delete(child.Inputs, key)
	}
	child.controllerEvidence = nil
	child.Checklist = tasks.CompletionChecklist()
	child.commitController = &request
	if skill == "dk-workflows:dk-plain-english" || skill == "dk-workflows:dk-asd-ste100" {
		pin, err := r.ObserveBoundary(ctx, "publication", request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if prior, found, err := r.committedProse(ctx, request, child, pin.Pull); err != nil || found {
			return prior, err
		}
		if err = r.bindProseFinalizer(ctx, &child, pin.Pull); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	if skill == "dk-workflows:dk-pr-description" {
		items, err := r.currentFeedbackItems(ctx)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		child.Inputs["description_feedback"] = items
		child.Inputs["description_current"], err = r.currentDescription(ctx, child)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		child.Invocation.Instructions += " Draft the current PR title/body using description_current, its pinned template, source and references. Return only enabled fields in fields, plus findings, concerns, evidence and checklist. Preserve Decisions, unrelated sections, agreed scope and issue references. Keep alternatives analysis private. Go owns publication."
		assignment := value.Obj(child.Inputs["description_current"])
		child.Validate = func(report value.Map) error { return validateDraft(assignment, report) }
	}
	if skill == "dk-workflows:dk-commit-split" {
		child.cleanupOptions = value.Merge(value.Map{}, child.Invocation.Options)
		rules, governing, err := r.scopedCommitSettings(child.cleanupOptions)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		pin, err := r.ObserveBoundary(ctx, "semantic", request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		series, err := gitstate.ValidateCommitSeries(ctx, r.Directory, pin.Pull.BaseTip, head, rules)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if head != pin.Pull.Head {
			return Outcome{ID: request.ID}, errors.New("cleanup requires the published head")
		}
		if err = gitstate.AttachCleanupPatches(ctx, r.Directory, series); err != nil {
			return Outcome{ID: request.ID}, err
		}
		child.Inputs["commit_series"], child.Inputs["commit_policy"] = series, governing
		child.Invocation.Instructions += " Assess the ENTIRE supplied commit series, including inherited commits, messages, grouping and attribution. Read every parent patch and final_patch. For an unchanged series return outcome no_op, coverage (one {commit,reason} per commit in supplied order explaining boundary and message suitability), series_digest (the supplied canonical digest), findings, concerns, evidence and checklist. If any edit is required return blocked and complete false. Do not rewrite Git history. Required changes remain blocking until separately prepared by Go."
		child.Inputs["series_digest"] = value.MustDigest(series)
		guidance, err := r.commitGuidance(ctx, request, child.ID, governing, child.Inputs, child.cleanupOptions)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		bindCommitGuidance(&child, guidance)
		child.Validate = func(report value.Map) error {
			if guidance != nil && report["policy_digest"] != value.MustDigest(guidance) {
				return errors.New("commit finalizer omitted selected policy")
			}
			return validateCleanupCoverage(series, report)
		}
	}
	// Domain controllers own the inputs of their generated stages. A synthesized
	// selector here would hide later CI repair/commit evidence from those stages.
	if !r.Engine.isController(child) && child.Binding != nil && child.Binding.Inputs != nil {
		selected := append([]string{}, *child.Binding.Inputs...)
		for _, key := range []string{"description_feedback", "description_current", "commit_series", "commit_policy", "series_digest", "prose_candidate"} {
			if child.Inputs[key] != nil && !inputSelected(child, key) {
				selected = append(selected, key)
			}
		}
		child.Binding = &StageBinding{Paths: child.Binding.Paths, Inputs: &selected}
	}
	if !r.Engine.isController(child) && (child.Binding == nil || child.Binding.Inputs == nil) {
		selected := []string{}
		for key := range child.Inputs {
			if key != "head" {
				selected = append(selected, key)
			}
		}
		sort.Strings(selected)
		child.Binding = &StageBinding{Paths: sourcePaths(child), Inputs: &selected}
	}
	work, err := r.Engine.execute(ctx, child, nil)
	if err != nil || !outcomeSatisfied(work) || fixConcerns(work) || len(fixFindings(work)) > 0 {
		return aggregate(request.ID, []Outcome{work}), errors.Join(err, errors.New("selected finalizer remains incomplete"))
	}
	if r.Engine.isController(child) {
		// Existing domain controllers own their evidence, not a successful sibling.
		if err := validateControllerFinalizer(skill, work); err != nil {
			return work, err
		}
		out := aggregate(request.ID, []Outcome{work})
		out.reconciledDecisions = work.reconciledDecisions
		// Keep the domain controller's public evidence fields available to its
		// existing consumers, alongside the exact child and finalizer proof.
		for key, field := range work.Report {
			if key != "tasks" && key != "complete" && key != "findings" {
				out.Report[key] = field
			}
		}
		out.Report["finalizer_completion"] = value.Map{"version": 1, "skill": skill, "controller": value.MustDigest(dependencyReport(work))}
		return out, nil
	}
	if child.prosePatch != nil {
		return r.finishProsePass(ctx, request, child, work)
	}
	proof, verified, err := r.verifySemanticOutput(ctx, child, work, "Independently verify this selected finalizer's actual output and every applicable current input. For a description verify the actual proposed fields. For commits verify the complete series and configured policy; another task's success is never completion evidence.")
	out := aggregate(request.ID, []Outcome{work, verified})
	if err != nil {
		out.Complete = false
		return out, err
	}
	out.Report["finalizer_completion"] = value.Map{"version": 1, "skill": skill, "proof": proof}
	if skill == splitSkill {
		series := value.Obj(child.Inputs["commit_series"])
		if err = r.requirePublishedFeedbackSource(ctx, request); err != nil {
			return Outcome{ID: request.ID}, err
		}
		pin, err := r.ObserveBoundary(ctx, "publication", request)
		if err != nil || pin.Pull.Head != series["head"] || pin.Pull.BaseTip != series["base"] {
			return Outcome{ID: request.ID}, errors.Join(err, errors.New("cleanup series changed during verification"))
		}
		_, fresh, err := r.scopedCommitSettings(child.cleanupOptions)
		if err != nil || fresh != child.Inputs["commit_policy"] {
			return Outcome{ID: request.ID}, errors.Join(err, errors.New("cleanup policy changed during verification"))
		}
		if err = validateCleanupCoverage(series, work.Report); err != nil {
			return Outcome{ID: request.ID}, err
		}
		out.Report["cleanup"] = cleanupIdentity(series, work.Report)
	}
	if skill == "dk-workflows:dk-pr-description" {
		out.Report["description_fields"] = work.Report["fields"]
	}
	return out, nil
}

func selectedFinalizerSkill(skill string) bool {
	switch skill {
	case "dk-workflows:dk-pr-feedback-reply", "dk-workflows:dk-pr-publish", "dk-workflows:dk-pr-description", "dk-workflows:dk-pr-decisions", "dk-workflows:dk-commit-split", "dk-workflows:dk-plain-english", "dk-workflows:dk-asd-ste100", "dk-workflows:dk-ci", config.ValidationSkill:
		return true
	}
	return false
}

func feedbackReferences(report value.Map) bool {
	refs, ok := report["references"].([]any)
	if !ok || len(refs) == 0 {
		return false
	}
	for _, ref := range refs {
		if !value.Text(ref) {
			return false
		}
	}
	return true
}

func (r *Runtime) feedbackPolicy(skill string, options, behavior value.Map, additional string) (value.Map, error) {
	selected, err := r.Engine.Config.Effective(skill, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	prompt, err := r.Engine.Config.Behavior(skill, "", r.Repository, r.Engine.Upstream, behavior, options)
	if err != nil {
		return nil, err
	}
	if skill == "dk-workflows:dk-pr-feedback-address" && len(value.List(selected.Options["additional_validation_commands"])) > 0 {
		return nil, errors.New("feedback additional validation commands require registered controller validation selections")
	}
	reply, err := r.Engine.Config.Effective("dk-workflows:dk-pr-feedback-reply", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	if skill == "dk-workflows:dk-pr-feedback-reply" {
		reply = selected
	}
	replyPrompt := prompt
	if skill != "dk-workflows:dk-pr-feedback-reply" {
		replyPrompt, err = r.Engine.Config.Behavior("dk-workflows:dk-pr-feedback-reply", "", r.Repository, r.Engine.Upstream, nil, nil)
		if err != nil {
			return nil, err
		}
	}
	return value.Map{"request_contract": 1, "skill": skill, "options": options, "behavior": behavior, "additional_instructions": additional, "fingerprint": value.MustDigest([]any{selected, prompt, reply, replyPrompt, additional}), "instructions": prompt.Prompt, "reply_instructions": replyPrompt.Prompt, "resolve_thread": reply.Options["resolve_answered_threads"]}, nil
}
