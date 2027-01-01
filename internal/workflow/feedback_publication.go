package workflow

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func feedbackCommentIdentity(kind string, id int) string {
	return kind + ":" + strconv.Itoa(id)
}

func (r *Runtime) publishedFeedbackIDs() (map[string]bool, error) {
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, operation := range operations {
		approved := value.Obj(value.Obj(operation["request"])["approved"])
		if operation["status"] != "verified" || (approved["feedback_proof"] == nil && approved["replaces"] == nil) || approved["kind"] != "reply-inline" && approved["kind"] != "reply-comment" {
			continue
		}
		id := value.Int(value.Obj(operation["receipt"])["id"])
		if id < 1 {
			return nil, errors.New("verified feedback reply receipt identity missing")
		}
		ids[feedbackCommentIdentity(value.String(approved["kind"]), id)] = true
	}
	return ids, nil
}

// A pending native reply is already an uncertain external effect. Its exact
// retained actor/body may be excluded from the original source projection so
// read-only reconciliation can finish; that exclusion never proves publication.
func (r *Runtime) excludePendingFeedback(ctx context.Context, conversation value.Map) (map[string]bool, error) {
	ids, err := r.publishedFeedbackIDs()
	if err != nil {
		return nil, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return nil, err
	}
	for _, operation := range operations {
		a := value.Obj(value.Obj(operation["request"])["approved"])
		if operation["status"] != "pending" || (a["feedback_proof"] == nil && a["replaces"] == nil) || a["kind"] != "reply-inline" && a["kind"] != "reply-comment" {
			continue
		}
		location := "comments"
		if a["kind"] == "reply-inline" {
			location = "inline_comments"
		}
		for _, raw := range value.List(conversation[location]) {
			comment := value.Obj(raw)
			if comment["body"] == a["body"] && value.Obj(comment["user"])["login"] == a["actor"] && (location != "inline_comments" || value.Equal(comment["in_reply_to_id"], a["parent"])) {
				ids[feedbackCommentIdentity(value.String(a["kind"]), value.Int(comment["id"]))] = true
			}
		}
	}
	return ids, ctx.Err()
}

func (r *Runtime) feedbackPublisher(ctx context.Context, request Request) (publication.GitHubPublisher, error) {
	owner, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy)
	if !ok || owner.Owner != "dk-workflows:dk-pr-fix" || request.development == nil || request.Inputs["analysis_only"] == true || request.development.Original.Inputs["analysis_only"] == true {
		return publication.GitHubPublisher{}, errors.New("feedback publication requires its original fixing authority and current publication permission")
	}
	authorize := publication.ConfigAuthorization(r.Engine.Config, owner.Owner, r.Repository, r.Engine.Upstream, owner.Options)
	journal, err := r.publicationJournal()
	if err != nil {
		return publication.GitHubPublisher{}, err
	}
	publisher := publication.GitHubPublisher{API: r.API, ReplyJournal: &journal}
	publisher.Authorize = func(ctx context.Context, kind string, approved value.Map) error {
		if kind != "edit-pr" && kind != "reply-inline" && kind != "reply-comment" && kind != "resolve-thread" {
			return errors.New("feedback finalizer cannot dispatch unrelated publication")
		}
		if err := authorize(ctx, kind, approved); err != nil {
			return err
		}
		if err := checkDevelopmentStop(ctx, request); err != nil {
			return err
		}
		original, report, err := r.validatedSemanticOutput(ctx, value.Obj(approved["feedback_proof"]))
		if err != nil {
			return err
		}
		if err := feedbackPayloadMatches(approved, original, report); err != nil {
			return err
		}
		pin, err := r.ObserveBoundary(ctx, "publication", request)
		if err != nil {
			return err
		}
		if pin.Pull.Head != approved["head"] {
			return errors.New("verified feedback answer head changed; needs-refresh")
		}
		if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
			return err
		}
		candidate := request
		candidate.Inputs = value.Merge(request.Inputs, value.Map{"publication": approved})
		paths, err := feedbackAssignmentPaths(original)
		if err != nil {
			return err
		}
		if kind == "edit-pr" {
			paths = []string{}
		}
		candidate = r.bindActionGate(candidate, ctx)
		return r.CheckDecisionAction(ctx, candidate, policies.Action{Boundary: "publication", Paths: paths, Evidence: value.MustDigest(approved)})
	}
	return publisher, nil
}

func collectFeedbackPublications(raw any, answers *[]value.Map, descriptions *[]value.Map) {
	if outcomes, ok := raw.([]Outcome); ok {
		for _, outcome := range outcomes {
			collectFeedbackPublications(outcome.Report, answers, descriptions)
		}
		return
	}
	if list, ok := raw.([]any); ok {
		for _, row := range list {
			collectFeedbackPublications(row, answers, descriptions)
		}
		return
	}
	row := value.Obj(raw)
	if row == nil {
		return
	}
	for _, raw := range value.List(row["feedback_answers"]) {
		*answers = append(*answers, value.Obj(raw))
	}
	if fields := value.Obj(row["description_fields"]); len(fields) > 0 {
		*descriptions = append(*descriptions, value.Map{"fields": fields, "proof": value.Obj(row["finalizer_completion"])["proof"]})
	}
	for _, key := range []string{"report", "tasks"} {
		if nested := row[key]; nested != nil {
			collectFeedbackPublications(nested, answers, descriptions)
		}
	}
}

func (r *Runtime) publishFeedback(ctx context.Context, request Request) (Outcome, error) {
	var err error
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if err = r.requirePublishedFeedbackSource(ctx, request); err != nil {
		return Outcome{ID: request.ID}, err
	}
	publisher, err := r.feedbackPublisher(ctx, request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	// Finish uncertain effects first, using their original payload and proof.
	// An unavailable/changed proof blocks, never recreates a send allowance.
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	results := []any{}
	for _, operation := range operations {
		a := value.Obj(value.Obj(operation["request"])["approved"])
		if operation["status"] == "pending" && a["feedback_proof"] != nil {
			result, err := journal.Execute(ctx, value.String(operation["operation"]), publisher, true)
			if err != nil {
				return Outcome{ID: request.ID}, err
			}
			results = append(results, result)
		}
	}
	for _, key := range []string{"previous", "tasks"} {
		if request.Inputs[key] != nil && !request.hasControllerEvidence(key) {
			return Outcome{ID: request.ID}, errors.New("publication requires controller-authenticated finalizer dependencies")
		}
	}
	answers, descriptions := []value.Map{}, []value.Map{}
	collectFeedbackPublications(request.Inputs["previous"], &answers, &descriptions)
	bodyAnswers := []value.Map{}
	collectFeedbackPublications(request.Inputs["tasks"], &bodyAnswers, &descriptions)
	// A selected completed reply finalizer owns its publication answers. Its
	// independently verified semantic assignment can differ from addressing.
	owner, _ := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy)
	selected, _, err := r.Engine.Config.Plan(owner.Owner, "finalizers", r.Repository, r.Engine.Upstream, owner.Options)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	selectedReply := false
	for _, group := range selected {
		for _, call := range group {
			selectedReply = selectedReply || call.Skill == "dk-workflows:dk-pr-feedback-reply"
		}
	}
	if !selectedReply {
		answers = bodyAnswers
	}
	if len(descriptions) > 1 {
		for _, d := range descriptions[1:] {
			if !value.Equal(d, descriptions[0]) {
				return Outcome{ID: request.ID}, errors.New("conflicting selected PR description completions")
			}
		}
	}
	pin, err := r.ObserveBoundary(ctx, "publication", request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	dispatch := func(approved value.Map) (value.Map, error) {
		operations, err := journal.Operations(r.PR)
		if err != nil {
			return nil, err
		}
		for _, operation := range operations {
			a := value.Merge(value.Obj(value.Obj(operation["request"])["approved"]), value.Map{})
			delete(a, "actor")
			delete(a, "existing_reply")
			if operation["status"] != "verified" || !value.Equal(a, approved) {
				continue
			}
			current, err := publisher.MetadataCurrent(ctx, operation)
			if err != nil {
				return nil, err
			}
			if current {
				return journal.Execute(ctx, value.String(operation["operation"]), publisher, true)
			}
		}
		// Prepare against current authority and metadata. A historical verified
		// reply can acquire a current receipt only when that exact reply is
		// observed; its completed send allowance is never recreated.
		expected, payload, err := publisher.Prepare(ctx, approved)
		if err != nil {
			return nil, err
		}
		operations, err = journal.Operations(r.PR)
		if err != nil {
			return nil, err
		}
		for _, operation := range operations {
			record := value.Obj(operation["request"])
			a := value.Obj(record["approved"])
			if a["feedback_identity"] != approved["feedback_identity"] || !value.Equal(a["feedback_proof"], approved["feedback_proof"]) || a["kind"] != approved["kind"] {
				continue
			}
			if operation["status"] == "pending" {
				return journal.Execute(ctx, value.String(operation["operation"]), publisher, true)
			}
			if operation["status"] != "verified" {
				continue
			}
			if a["kind"] == "reply-inline" || a["kind"] == "reply-comment" {
				if !value.Equal(payload["existing_reply"], value.Obj(operation["receipt"])["id"]) {
					return nil, errors.New("completed feedback reply is no longer observed; do not resend")
				}
			}
			oldPayload, currentPayload := value.Merge(a, value.Map{}), value.Merge(payload, value.Map{})
			delete(oldPayload, "existing_reply")
			delete(currentPayload, "existing_reply")
			if value.Equal(oldPayload, currentPayload) && value.Equal(feedbackExpected(a, value.Obj(record["expected"]), true), feedbackExpected(payload, expected, false)) {
				return journal.Execute(ctx, value.String(operation["operation"]), publisher, true)
			}
		}
		operation, err := journal.Prepare(ctx, value.String(payload["kind"]), r.PR, expected, payload)
		if err != nil {
			return nil, err
		}
		return journal.Execute(ctx, value.String(operation["operation"]), publisher, false)
	}
	for _, description := range descriptions[:min(1, len(descriptions))] {
		result, err := dispatch(value.Map{"kind": "edit-pr", "pr": r.PR, "head": pin.Pull.Head, "fields": description["fields"], "feedback_proof": description["proof"], "feedback_identity": "description"})
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		results = append(results, result)
	}
	type resolution struct {
		approved value.Map
		needed   int
		answered int
	}
	resolutions := map[string]*resolution{}
	order := []string{}
	seen := map[string]bool{}
	for _, reference := range answers {
		answer, err := r.feedbackAnswer(value.Obj(reference["proof"]))
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		item := value.Obj(answer["feedback"])
		identity := value.String(item["id"])
		key := value.MustDigest(answer)
		if seen[identity] {
			if !seen[key] {
				return Outcome{ID: request.ID}, errors.New("conflicting verified answers for one feedback source")
			}
			continue
		}
		seen[identity], seen[key] = true, true
		approved := value.Map{"kind": item["kind"], "pr": r.PR, "head": pin.Pull.Head, "parent": item["parent"], "body": answer["body"], "source": answer["source"], "path": item["path"], "feedback_proof": answer["proof"], "feedback_identity": identity}
		settled, err := journal.ManagedReplyRecovery(ctx, approved)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if settled != nil {
			if err = r.validateSemanticProof(ctx, value.Obj(answer["proof"])); err != nil {
				return Outcome{ID: request.ID}, err
			}
			results = append(results, settled)
			continue
		}
		result, err := dispatch(approved)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		results = append(results, result)
		if thread := value.String(item["thread"]); thread != "" && answer["resolve_thread"] == true {
			group := resolutions[thread]
			if group == nil {
				order = append(order, thread)
				group = &resolution{needed: len(value.List(item["comments"]))}
				resolutions[thread] = group
			}
			group.answered++
			if value.Equal(item["source_id"], item["parent"]) {
				group.approved = value.Merge(approved, value.Map{"kind": "resolve-thread", "thread": thread, "answer_operation": result["operation"]})
			}
		}
	}
	// A peer-only or omitted comment keeps the entire thread open. Publish
	// every supported answer before considering a separate resolution.
	for _, thread := range order {
		group := resolutions[thread]
		if group.approved == nil || group.needed != group.answered {
			continue
		}
		result, err := dispatch(group.approved)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		results = append(results, result)
	}
	if request.selectedFinalizer {
		receipt, err := r.publishFixReviews(ctx, request, pin.Pull)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if receipt != nil {
			results = append(results, receipt)
		}
	}
	return complete(request, value.Map{"publications": results, "residual_races": []any{"GitHub reply, metadata and thread mutations do not have atomic current-head preconditions; journal pre/post reads detect observed drift"}}), nil
}

// Thread resolution is deliberately an additional journal effect. A successful
// reply or model task cannot authorize or stand in for this mutation.
func feedbackThreadTarget(approved value.Map) bool {
	return strings.HasPrefix(value.String(approved["feedback_identity"]), "thread:") && value.String(approved["thread"]) == strings.TrimPrefix(value.String(approved["feedback_identity"]), "thread:")
}

// feedbackExpected compares the current post-effect prerequisites while the
// journal retains its immutable original pre-effect expectation.
func feedbackExpected(approved, expected value.Map, verified bool) value.Map {
	switch approved["kind"] {
	case "edit-pr":
		if verified {
			return value.Merge(expected, value.Obj(approved["fields"]))
		}
	case "reply-inline", "reply-comment":
		expected = value.Merge(expected, value.Map{})
		delete(expected, "reply_ids")
	case "resolve-thread":
		expected = value.Merge(expected, value.Map{})
		if verified {
			expected["thread"] = value.Merge(value.Obj(expected["thread"]), value.Map{"resolved": true})
		}
	}
	return expected
}

func (r *Runtime) feedbackProofContents(proof value.Map) (value.Map, value.Map, error) {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return nil, nil, errors.New("managed publication proof unavailable")
	}
	ref := value.Obj(proof["producer"])
	manifest, err := worker.Store.Read()
	if err != nil {
		return nil, nil, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[value.String(ref["key"])])
	report, err := worker.Store.Report(value.String(ref["key"]), value.Obj(entry["result"]))
	if err != nil {
		return nil, nil, err
	}
	assignment, err := worker.Store.CapturedAssignment(tasks.Capture{Key: value.String(ref["key"]), Components: value.Obj(entry["components"])})
	if err != nil {
		return nil, nil, err
	}
	return value.Obj(assignment["request"]), report, nil
}

func (r *Runtime) feedbackAnswer(proof value.Map) (value.Map, error) {
	original, report, err := r.feedbackProofContents(proof)
	if err != nil {
		return nil, err
	}
	inputs := value.Obj(original["inputs"])
	item := value.Obj(inputs["feedback_item"])
	if item == nil || report["feedback_id"] != item["id"] || report["disposition"] != "answered" && report["disposition"] != "non_actionable" || !value.Text(report["answer"]) {
		return nil, errors.New("feedback publication requires its original verified public answer")
	}
	source, body, err := renderFeedbackReply(r.PR, item, value.String(report["answer"]))
	if err != nil {
		return nil, err
	}
	resolve, err := feedbackResolution(value.Obj(inputs["feedback_policy"]), item, report)
	if err != nil {
		return nil, err
	}
	return value.Map{"feedback": item, "body": body, "source": source, "proof": proof, "resolve_thread": resolve}, nil
}

func (r *Runtime) feedbackPayloadMatchesProof(approved value.Map) error {
	original, report, err := r.feedbackProofContents(value.Obj(approved["feedback_proof"]))
	if err != nil {
		return err
	}
	return feedbackPayloadMatches(approved, original, report)
}

func feedbackPayloadMatches(approved, original, report value.Map) error {
	inputs := value.Obj(original["inputs"])
	if approved["kind"] == "edit-pr" {
		if value.Obj(original["invocation"])["skill"] != "dk-workflows:dk-pr-description" || !value.Equal(report["fields"], approved["fields"]) {
			return errors.New("proposed PR fields differ from independently verified output")
		}
	} else if report["feedback_id"] != approved["feedback_identity"] || report["disposition"] != "answered" && report["disposition"] != "non_actionable" {
		return errors.New("proposed answer differs from independently verified output")
	}
	if approved["kind"] != "edit-pr" {
		item := value.Obj(inputs["feedback_item"])
		source, body, err := renderFeedbackReply(value.String(approved["pr"]), item, value.String(report["answer"]))
		if err != nil || !value.Equal(source, approved["source"]) || body != approved["body"] {
			return errors.New("reply differs from verified source and bundled answer")
		}
		kind := approved["kind"]
		if kind == "resolve-thread" {
			kind = "reply-inline"
		}
		if item == nil || item["id"] != approved["feedback_identity"] || item["kind"] != kind || !value.Equal(item["parent"], approved["parent"]) || !value.Equal(item["path"], approved["path"]) {
			return errors.New("publication target differs from the original verified feedback source")
		}
		resolve, err := feedbackResolution(value.Obj(inputs["feedback_policy"]), item, report)
		if err != nil {
			return err
		}
		if approved["kind"] == "resolve-thread" && (!feedbackThreadTarget(approved) || item["thread"] != approved["thread"] || !resolve) {
			return errors.New("thread resolution lacks the selected original verified thread authority")
		}
	}
	return nil
}

func feedbackAssignmentPaths(original value.Map) ([]string, error) {
	binding := value.Obj(original["binding"])
	if binding["paths"] == nil {
		return nil, nil
	}
	paths, err := stringSelection(binding["paths"])
	if err != nil {
		return nil, err
	}
	return *paths, nil
}

// Own observed metadata effects project to the exact consumed original only
// while every current field equals that original plus the journaled fields.
// An external edit therefore becomes a new semantic input, including on restart.
func (r *Runtime) currentDescription(ctx context.Context, request Request) (value.Map, error) {
	pin, err := r.ObserveBoundary(ctx, "semantic", request)
	if err != nil {
		return nil, err
	}
	current, err := r.originalDescriptionFields(ctx, request, pin.Pull)
	if err != nil {
		return nil, err
	}
	// An already verified edit must not invalidate its own producer or verifier.
	pin.Pull.Title = value.String(current["title"])
	pin.Pull.Body = value.String(current["body"])
	options := request.Invocation.Options
	if request.Role == "finalizer-verifier" {
		options = value.Obj(value.Obj(value.Obj(request.Inputs["producer_contract"])["invocation"])["options"])
	}
	return r.descriptionAssignment(ctx, pin.Pull, options)
}

func (r *Runtime) originalDescriptionFields(ctx context.Context, request Request, pull github.Pull) (value.Map, error) {
	current := value.Map{"title": pull.Title, "body": pull.Body}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return nil, err
	}
	producer := strings.TrimSuffix(request.ID, "/finalizer-verification")
	for i := len(operations) - 1; i >= 0; i-- {
		operation := operations[i]
		approved := value.Obj(value.Obj(operation["request"])["approved"])
		proof := value.Obj(approved["feedback_proof"])
		ref := value.Obj(proof["producer"])
		if approved["kind"] != "edit-pr" || ref["task"] != producer || operation["status"] != "pending" && operation["status"] != "verified" {
			continue
		}
		worker, ok := r.Engine.Worker.(*ManagedWorker)
		if !ok {
			return nil, errors.New("description original managed store unavailable")
		}
		if _, err := tasks.ValidateNativeReceipt(ctx, r.Locations, producer, value.Obj(ref["native"])); err != nil {
			return nil, err
		}
		assignment, report, err := worker.Store.HistoricalAssignment(value.String(ref["key"]), value.String(ref["fingerprint"]), value.Obj(ref["native"]))
		if err != nil {
			return nil, err
		}
		original := value.Obj(assignment["request"])
		before := value.Obj(value.Obj(original["inputs"])["description_current"])
		fields := value.Map{"title": before["title"], "body": before["body"]}
		if before != nil && value.Equal(report["fields"], approved["fields"]) && value.Equal(value.Merge(fields, value.Obj(approved["fields"])), current) {
			return fields, nil
		}
	}
	return current, nil
}

func (r *Runtime) requirePublishedFeedbackSource(ctx context.Context, request Request) error {
	if r.Workspace == nil {
		return errors.New("feedback publication requires its owned source workspace")
	}
	_, paths, err := r.Workspace.CommitChanges(ctx)
	if err != nil {
		return err
	}
	if len(paths) != 0 {
		return ci.ErrImplementationRound
	}
	pin, err := r.ObserveBoundary(ctx, "publication", request)
	if err != nil {
		return err
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil {
		return err
	}
	if head != pin.Pull.Head {
		return ci.ErrImplementationRound
	}
	return nil
}
