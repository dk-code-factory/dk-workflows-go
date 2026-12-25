package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type DecisionInvestigator struct {
	// In-memory native fixtures may name their explicit immutable runtime
	// resource. Production always captures os.Executable when this is empty.
	runtimeResource string
	capturePin      *tasks.Capture // exact deferred original preparation, never new admission authority
	Base            *SDKWorker
	Store           *decisions.Store
	Locations       storage.Locations
	Directory       string
	API             github.API
	PR              string
	Start           tasks.StartOptions
	Agent           value.Map

	Recovery *RecoveryState
}

const semanticSearchDeliveryVersion = 1

func (w *DecisionInvestigator) copy() DecisionInvestigator {
	if w.Start.Recover != "" {
		recoveryState(&w.Recovery)
	}
	return *w
}

func (w *DecisionInvestigator) Investigate(ctx context.Context, phase string, input value.Map) (value.Map, error) {
	if w.Base == nil {
		return nil, errors.New("restricted native decision worker unavailable")
	}
	var staleSupportingSources []string
	if phase == "verify" && input["stale_supporting_sources"] != nil {
		if err := policies.Decode(input["stale_supporting_sources"], &staleSupportingSources); err != nil {
			return nil, fmt.Errorf("invalid assigned stale supporting sources: %w", err)
		}
	}
	if w.Start.Recover != "" {
		recoveryState(&w.Recovery)
	}

	// No checkout parent instructions or ambient repository tools can bypass the
	// broker. Each invocation has a new SDK team and a private empty working dir.
	if err := os.MkdirAll(w.Store.Root, 0700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(w.Store.Root, "session-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	base := w.Base
	repository, upstream := base.Repository, base.Upstream
	if repository == "" {
		repository = w.Store.Repository
	}
	if upstream == "" {
		upstream = w.Store.Upstream
	}
	worker := &SDKWorker{capacity: nativeCapacityOwner(base), Backend: base.Backend, Provider: base.Provider, Model: base.Model, Directory: dir, Concurrency: 1, Config: base.Config, Repository: repository, Upstream: upstream, OnResult: base.OnResult, BoundedContext: true, prerequisiteDirectory: w.Directory}
	collector := decisions.Evidence{Store: w.Store, Directory: w.Directory, API: w.API}
	worker.Tools = func(Request) ([]agents.Tool, error) {
		if phase == "semantic-search" {
			return nil, nil
		}
		return append(evidenceTools(collector, true), DecisionTools(w.Locations, w.Directory, decisions.ReadContext{Repository: w.Store.Repository, Upstream: upstream, PR: w.PR, Policy: &w.Store.Policy})...), nil
	}
	instructions := "Perform only the assigned " + phase + " investigation. Read proof pages as necessary. Context is bounded by the Go broker; provider-internal context is opaque. Do not manufacture sources, dates, authority or independent verification. Stay within 8 KB output."
	if phase == "semantic-search" {
		instructions = "Match the query against every supplied scope fragment. Include every plausible or uncertain match for Go to check independently. Copy each matched ID once. This tool-free retrieval establishes neither authority nor applicability. Keep the output within 8 KiB."
	}
	request := Request{ID: investigationID(phase, input), Role: "repository-decision-" + phase, Invocation: config.Invocation{Options: value.Map{}, Agent: value.Map{}, Required: true, Instructions: instructions}, Inputs: input}
	request.Invocation.Agent = w.Agent
	provider, _ := worker.selection(request)
	if provider == agents.Claude {
		if phase == "boundary" {
			request.nativeOutputSchema = boundaryInvestigationOutputSchema()
		} else {
			request.nativeOutputSchema = investigationOutputSchema(phase, staleSupportingSources)
		}
	}
	executionContract := "repository-decisions-v1"
	if request.nativeOutputSchema != nil {
		executionContract = tasks.StructuredInvestigationVersion
	}
	request.Invocation.Instructions += " " + investigationResponseInstructions(phase, request.nativeOutputSchema != nil)
	if phase != "semantic-search" {
		request.Invocation.Instructions += " Read assigned proof handles first with read_decision_proof using the exact captured source ID and offset 0. The default view of a captured GitHub statement is its exact body with source metadata and both hashes. Follow next_offset until you have read the complete proof in the selected view. Start again at offset 0 with raw=true only when the original GitHub object is material, such as for specific thread or diff metadata."
	}
	switch phase {
	case "origins", "verify", "reconcile", "boundary":
		request.Invocation.Instructions += " For source citations, copy only captured source IDs supplied in the assignment or returned by the broker. Copy every character verbatim. Do not derive an ID from a hash, path, area or decision reference. Keep area and decision locators in question proofs rather than source citations."
	}
	if phase == "plan-areas" {
		request.Invocation.Instructions += areaPlanningSourceInstructions(input["intervals"])
	}
	if phase == "maintenance" {
		request.Invocation.Instructions += ` Read the complete captured conversation index at inputs.source using read_decision_proof({"id":"<inputs.source>","offset":0,"raw":true}); follow next_offset until no pages remain. Then inspect the indexed sources by their exact handles, using the default proof view for statements unless the original object is needed. Use the captured source.id and source.sha256 from the proof, and actual evidence for any candidate or question. A PR description of test setup, ordinary feature description, routine edit, or a possible ambiguity alone does not establish a non-obvious repository decision or an unresolved material question. If this conversation provides no candidates or questions, return explicit empty candidates and questions arrays.`
	}
	switch {
	case phase == "semantic-search" && request.nativeOutputSchema != nil:
		request.decodeNativeReport = decodeClaudeSemanticSearchReport
	case phase == "discover" && request.nativeOutputSchema != nil:
		request.decodeNativeReport = decodeClaudeDiscoveryReport
	case request.nativeOutputSchema != nil && (phase == "origins" || phase == "verify" || phase == "reconcile"):
		request.decodeNativeReport = decodeClaudeCandidateReview
	case phase == "boundary" && request.nativeOutputSchema != nil:
		request.decodeNativeReport = decodeClaudeBoundaryReport
	case phase == "plan-areas" || phase == "discover" || phase == "maintenance" || phase == "boundary":
		request.decodeNativeReport = func(text string) (value.Map, error) {
			return decodeInvestigationReport(text, phase)
		}
	}
	if phase != "semantic-search" {
		request.Invocation.Instructions += " Decision scope objects require statement and clauses. Each clause supports paths [{kind:file|directory|glob,path:repository-relative}], areas [{id,revision}], conditions, exclusions (path selectors), excluded_conditions, branches, versions, and an explicitly justified repository_wide boolean. Dimensions combine with AND; clauses combine with OR. Evidence locations never automatically become selectors."
	}
	if phase == "discover" || phase == "maintenance" {
		request.Invocation.Instructions += " In candidate sources, counterevidence and historical_sources, use only exact captured source IDs. Omit optional source lists when no such proof exists. Never put an explanation or a missing-evidence claim in a source list. Report relevant gaps in the summary or a material question."
	}
	request.Validate = func(report value.Map) error {
		if err := validateInvestigationReport(w.Store, phase, input, report); err != nil {
			return err
		}
		if phase == "verify" {
			return validateAssignedSourceReplacements(report, staleSupportingSources)
		}
		return nil
	}
	store, err := tasks.NewRepository(w.Locations, w.Store.Repository, w.Directory)
	if err != nil {
		return nil, err
	}
	spec := func(ctx context.Context, r Request) (value.Map, error) {
		setup, err := worker.repositorySetup(ctx, r)
		if err != nil {
			return nil, err
		}
		consumed := value.Map{"phase": phase, "input": input, "policy": w.Store.Policy, "agent": worker.ExecutionIdentity(r, executionContract)}
		if phase == "semantic-search" {
			consumed["semantic_search_delivery"] = semanticSearchDeliveryVersion
		}
		if r.nativeOutputSchema != nil {
			consumed["output_schema"] = value.MustDigest(r.nativeOutputSchema)
		}
		if setup != nil {
			consumed["repository_setup"] = setup
		}
		data, err := value.Canonical(consumed)
		if err != nil {
			return nil, err
		}
		file := filepath.Join(store.Root, "inputs", value.Hash(data)+".json")
		if err = storage.Atomic(file, data); err != nil {
			return nil, err
		}
		exe := w.runtimeResource
		if exe == "" {
			exe, err = os.Executable()
			if err != nil {
				return nil, err
			}
		}
		return value.Map{"subject_kind": "repository", "repository": w.Store.Repository, "task": value.Map{"id": r.ID, "instructions": r.Invocation.Instructions}, "skill": value.Map{"identity": config.RepoDecisions, "resources": value.Map{"runtime": exe}}, "instructions": value.Map{}, "inputs": value.Map{"investigation": file}, "options": value.Map{}, "cacheable": value.String(worker.ExecutionIdentity(r, executionContract)["model"]) != "", "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": executionContract, "passes": []any{}}}, ctx.Err()
	}
	start := w.Start
	reservation := activeNativeReservation(ctx, nativeCapacityOwner(base))
	if reservation != nil || ctx.Value(nativeReuseOnlyKey{}) == true {
		start.ReuseOnly = true
	}
	var prepared tasks.Capture
	managed := ManagedWorker{Worker: worker, Store: store, Spec: spec, Start: start, Recovery: w.Recovery, captureAdmission: func(c tasks.Capture) error {
		prepared = c
		if pin := w.capturePin; pin != nil && (pin.Key != c.Key || pin.Fingerprint != c.Fingerprint || pin.Cacheable != c.Cacheable || !value.Equal(pin.Subject, c.Subject) || !value.Equal(pin.Components, c.Components)) {
			return errors.New("deferred semantic preparation changed; explicit refresh required")
		}
		return nil
	}}
	if phase == "maintenance" && ctx.Value(fixRefreshKey{}) == true {
		ctx, err = w.refreshFixMaintenance(ctx, &managed, request)
		if err != nil {
			return nil, err
		}
	}
	out, err := managed.Execute(ctx, request)
	if reservation != nil && errors.Is(err, tasks.ErrReuseRequired) {
		// Bind the exact original input/controller identity. Rechecking it later is
		// independent paid work, never current permission for this failed tool call.
		deferred := w.copy()
		if w.Start.Limits != nil {
			deferred.Start.Limits = value.Merge(w.Start.Limits, value.Map{})
		}
		if w.Agent != nil {
			deferred.Agent = value.Merge(w.Agent, value.Map{})
		}
		deferred.capturePin = &prepared
		exact := value.Clone(input).(value.Map)
		key := value.MustDigest([]any{phase, exact, prepared.Key, prepared.Fingerprint, prepared.Components, w.Start})
		scheduleErr := reservation.deferInvestigation(key, func(ctx context.Context) error { _, err := deferred.Investigate(ctx, phase, exact); return err })
		return nil, errors.Join(err, scheduleErr, errors.New("semantic evidence requires editor refresh/recovery after separately admitted investigation"))
	}
	if err != nil {
		return nil, err
	}
	if !out.Complete {
		return nil, errors.New("decision investigator incomplete; retained progress requires explicit recovery")
	}
	if out.Reused && request.decodeNativeReport != nil {
		original, err := request.decodeNativeReport(string(out.Original))
		if err != nil || !value.Equal(original, out.Report) {
			return nil, errors.Join(err, errors.New("retained investigator report differs from the original native receipt"))
		}
	}
	out.Report = value.Merge(out.Report, value.Map{"execution_evidence": out.Evidence})
	return out.Report, nil
}
func areaPlanningSourceInstructions(raw any) string {
	instructions := " To inspect inventory source, call the Go-brokered decision_source tool with path from an intervals entry and offset from that entry's start byte offset. The response supplies pinned content and a source field containing the proof handle. Use that exact source handle if citing evidence or calling read_decision_proof. Follow next_offset only to read additional bytes from the same file."
	var intervals []decisions.Interval
	if err := policies.Decode(raw, &intervals); err == nil && len(intervals) > 0 && intervals[0].Path != "" {
		first := intervals[0]
		args, _ := json.Marshal(value.Map{"path": first.Path, "offset": first.Start})
		instructions += " Your first available inventory source can be read with decision_source(" + string(args) + ")."
	}
	return instructions
}

func investigationResponseInstructions(phase string, structured bool) string {
	if phase == "semantic-search" {
		if structured {
			return "Use the native structured result with boolean complete and the matched_ids array. Use a short summary only if the search is incomplete. Leave out per-match explanations, copied excerpts and progress commentary."
		}
		return "Return one raw JSON object with boolean complete, a matched_ids array of strings, and empty findings and evidence arrays. Use an empty summary string for completed searches or one short blocker sentence when incomplete. Leave out per-match explanations, excerpts and progress commentary."
	}
	format := "Return exactly one raw JSON object, with no Markdown fences or surrounding prose. Start the final response with { and finish with }. Include a boolean complete, a one-sentence summary string, and JSON arrays findings and evidence. Use an empty array when there are no entries. Do not repeat phase-specific results in the summary or findings."
	if structured {
		format = "Submit the final result using the native structured output schema. Keep the summary to one sentence. Put concise standalone statements in findings and only exact broker proof handles in evidence. Use empty arrays when they would only repeat phase fields."
		switch phase {
		case "discover":
			format = "Submit the final result using the native structured output schema. Use only a short progress or blocker summary. Put every material statement and exact proof handle in its candidate or boundary. A candidate needs non-obvious behavior supported by the assigned interval itself. Put a genuinely split path in boundaries with its proof handles."
		case "origins", "verify", "reconcile":
			format = "Submit only the fields in this phase's native structured output schema. Use a short progress or blocker summary. Cite exact captured source IDs in sources or counterevidence. Include only material unresolved questions, each as an object with text, kind (boundary, intent or contradiction), any related decision IDs in decisions and exact proof handles in proofs. If there are none, omit questions or return an empty array. Never replace an unresolved question with a conclusion."
		case "boundary":
			format = "Submit only the final native structured output. Keep the summary to one sentence and put the material rationale in explanation. Use the broker to inspect proof and keep commentary out of the response."
		}
	}
	var phaseFields string
	switch phase {
	case "plan-areas":
		phaseFields = `Include the top-level areas array. Each area's revision is a JSON integer (1 for a new area). aliases, includes, commonly_confused_behavior, anchors and related are arrays of strings. Group closely related behavior with the same boundary. Keep each description and boundary concise. Include optional aliases, anchors or related areas only when they materially distinguish that area. Anchors are actual repository-relative paths, and related contains known area IDs. Example of the object shape only: {"id":"example-area","revision":1,"name":"Example area","description":"Behavior supported by the inventory","aliases":[],"includes":["In-scope behavior"],"commonly_confused_behavior":["Nearby out-of-scope behavior"],"anchors":["example.go"],"related":[]}. Replace all example values with observed evidence. Use an empty areas array if none are supported, and report incomplete if distinct material areas cannot fit within the 8 KB response budget.`
	case "discover":
		phaseFields = "Include top-level candidates and boundaries arrays. Cite the supplied source.id or exact broker proof handles without copying the source metadata or source bytes. Each boundary identifies a materially split path with a concise text, kind, decision references and proof handles. Evaluate only the exact assigned source interval. Consult related proof only to resolve a materially split path. Ordinary tests, documentation and implementation patterns are insufficient by themselves. Use one concise sentence per candidate text field and only selectors essential to its applicability. Completion covers the analysis of the assigned interval and reporting all its material candidates and boundaries. Capture genuinely unresolved historical intent or related call paths as material boundaries for the later investigator. Report incomplete if required interval evidence cannot be assessed or the material report cannot fit within the 8 KB response budget."
		phaseFields += " Give each referenced proposal a unique ID within this report. In a question's decisions and decision: proof handles, use that proposal ID or the exact ID of a catalog decision. Keep questions with no known decision and give them an empty decisions array."
	case "maintenance":
		phaseFields = "Include top-level candidates and questions arrays."
	case "verify":
		phaseFields = "Include a top-level supported boolean and a nonempty explanation string."
		if structured {
			phaseFields = "For a complete assessment provide supported and a nonempty explanation. Report supported=false when the constraint is unsupported. When establishing authority provide the exact authority_source and authority_quote."
		}
		phaseFields += " Set complete=true after independently checking current code, every rationale, and all required proof for this assignment and reporting the findings. A completed verification can find no authoritative statement. In that case omit authority_source and authority_quote and leave historical intent provisional, even when the current constraint is supported. Inspect current captured proof independently of any prior assessment. A new independent assessment may use the same proof when it is current and sufficient. Set complete=false if required evidence is inaccessible or the assigned verification or material report is unfinished."
		phaseFields += " When using a statement to establish authority, cite that same source ID and quote a relevant exact excerpt. Collect additional evidence when needed, including current proof for a stale source replacement."
	case "boundary":
		phaseFields = "Include a top-level settled boolean, an explanation string, and a sources array."
		if structured {
			phaseFields = "For a complete inspection, give an explicit settled verdict, a concise nonempty explanation, and sources containing only exact proof handles. Use an empty sources array when there is no proof to cite. An inspected question can remain unsettled. Set complete=false when the assigned investigation is unfinished or required proof is inaccessible."
		} else {
			phaseFields += " If the assigned inspection is complete and you inspected all required proof, set complete=true even if available evidence leaves historical intent or scope unresolved. In that case, set settled=false and describe the unresolved gap in explanation. Set complete=false when the assigned investigation is unfinished or required proof is inaccessible."
		}
	case "origins":
		phaseFields = "Include a top-level sources array."
		if structured {
			phaseFields = "For complete origins provide sources, which may be empty when you find no captured supporting source. Search for historical authority for this exact candidate. Leave independent verification and replacement to their separate phases."
		}
		phaseFields += " Completion covers the assigned origins search and reporting its material findings."
	case "reconcile":
		phaseFields = "Include a top-level questions array."
		if structured {
			phaseFields = "For an explicit scoped replacement, provide supersedes, supersession_source and the exact supersession_quote. Preserve unresolved material questions and unaffected choices."
		}
		phaseFields += " Completion covers the assigned connected candidate page and reporting its material findings. The controller assigns later pages separately."
	default:
		return format
	}
	if phase == "origins" || phase == "reconcile" {
		phaseFields += " A completed inspection may find no authoritative source. Leave the unproven intent provisional and preserve material unresolved questions as typed objects in questions, with text, kind (intent, boundary or contradiction), related decision IDs and any available exact proof handles. Set complete=false if required evidence is inaccessible or the assigned inspection or material report is unfinished."
	}
	if phase == "origins" || phase == "verify" || phase == "reconcile" {
		phaseFields += " Use kind=contradiction only for two supported claims that cannot both hold for the same subject and applicable scope. State both incompatible claims and cite their exact proof handles. Different labels for compatible roles can both be correct. Use kind=intent for unresolved historical rationale and kind=boundary for uncertain applicability."
		if structured {
			phaseFields += " Omit questions when the evidence is compatible and no material uncertainty remains."
		} else {
			phaseFields += " In the raw JSON report, use the exact question keys text (the question as a string), kind (intent, boundary or contradiction), decisions (array of related decision IDs) and proofs (array of exact proof handles). Use empty arrays when no decisions or proofs apply. Use an empty questions array when none remain."
		}
	}
	switch phase {
	case "discover", "maintenance", "origins", "verify", "reconcile", "boundary":
		phaseFields += " The constraint is the behavior the decision actually requires within its scope. The unsafe_simplification is a contemplated change. The consequence describes what would happen if that change were made. A contradiction requires affirmative evidence for two incompatible claims about the same subject under the same conditions. A constraint and the predicted effect of changing it describe different conditions."
	}
	return format + " " + phaseFields
}

var investigatorReportPreface = regexp.MustCompile(`^[\pL][\pL\pN .,!?:;'’"()/_-]*[.!:]$`)

func boundaryInvestigationOutputSchema() value.Map {
	text := value.Map{"type": "string"}
	boolean := value.Map{"type": "boolean"}
	return value.Map{
		"type": "object", "additionalProperties": false,
		"required": []string{"complete", "summary"},
		"properties": value.Map{
			"complete": boolean, "summary": text, "settled": boolean, "explanation": text,
			"sources": value.Map{"type": "array", "items": text},
		},
	}
}

func decodeClaudeBoundaryReport(original string) (value.Map, error) {
	report, err := value.Object([]byte(original))
	if err != nil {
		return nil, err
	}
	_, completion := report["complete"].(bool)
	_, summary := report["summary"].(string)
	if !completion || !summary {
		return nil, errors.New("structured boundary report requires explicit completion and a summary string")
	}
	if err := validateDetailedBoundaryReport(report); err != nil {
		return nil, err
	}
	// The native schema carries material rationale and proof only once.
	report["findings"], report["evidence"] = []any{}, []any{}
	return report, nil
}

func validateDetailedBoundaryReport(report value.Map) error {
	if report["complete"] != true {
		return nil
	}
	_, settled := report["settled"].(bool)
	sources, hasSources := report["sources"].([]any)
	if !settled || !value.Text(report["explanation"]) || !hasSources {
		return errors.New("boundary report requires a settled boolean, nonempty explanation and sources array")
	}
	for _, source := range sources {
		if !value.Text(source) {
			return errors.New("boundary report requires source proof handles as nonempty strings")
		}
	}
	return nil
}

// Some native turns put a brief prose paragraph before their final report.
// Only these investigator phases accept that envelope. Their original native
// text remains unchanged, and the paragraph is never decision evidence.
func decodeInvestigationReport(text, phase string) (value.Map, error) {
	report, err := parseReport(text)
	if err == nil && phase == "boundary" {
		// Preserve the legacy report shape for an unadorned boundary result.
		return report, nil
	}
	if err != nil {
		preface, body, ok := strings.Cut(strings.TrimSpace(text), "\n\n")
		if !ok || len(preface) > 384 || !investigatorReportPreface.MatchString(preface) ||
			(!strings.HasPrefix(body, "{") && !strings.HasPrefix(body, "```json\n")) {
			return nil, err
		}
		report, err = parseReport(body)
		if err != nil {
			return nil, err
		}
	}
	if _, ok := report["summary"].(string); !ok {
		return nil, errors.New("investigator report lacks a summary string")
	}
	if phase == "boundary" {
		if err := validateDetailedBoundaryReport(report); err != nil {
			return nil, err
		}
	}
	if phase == "maintenance" {
		if _, ok := report["questions"].([]any); !ok {
			return nil, errors.New("maintenance report requires explicit questions array")
		}
	}
	if phase == "discover" {
		if _, ok := report["boundaries"].([]any); !ok {
			return nil, errors.New("discovery report requires explicit boundaries array")
		}
	}
	return report, nil
}

func validateInvestigationReport(store *decisions.Store, phase string, input, report value.Map) error {
	requireArray := func(key string) error {
		if _, ok := report[key].([]any); !ok {
			return fmt.Errorf("%s investigation requires explicit %s array", phase, key)
		}
		return nil
	}
	switch phase {
	case "plan-areas":
		if err := requireArray("areas"); err != nil {
			return err
		}
		var areas []decisions.Area
		if err := policies.Decode(report["areas"], &areas); err != nil {
			return fmt.Errorf("invalid planned area fields: %w", err)
		}
		for _, area := range areas {
			if err := area.Validate(); err != nil {
				return fmt.Errorf("invalid planned area: %w", err)
			}
		}
	case "discover", "maintenance":
		if err := requireArray("candidates"); err != nil {
			return err
		}
		c, err := store.Read("")
		if err != nil {
			return err
		}
		var ds []decisions.Decision
		if phase == "discover" {
			var interval decisions.Interval
			if err := policies.Decode(input["interval"], &interval); err != nil {
				return err
			}
			ds, _, err = decisions.BindDiscoveryReport(c, interval.ID, report)
		} else {
			data, _ := json.Marshal(report["candidates"])
			err = json.Unmarshal(data, &ds)
		}
		if err != nil {
			return err
		}
		for _, d := range ds {
			if !value.Text(d.Constraint) || !value.Text(d.Rationale) || !value.Text(d.UnsafeSimplification) || !value.Text(d.Consequence) {
				return errors.New("candidate lacks constraint, rationale, unsafe simplification or consequence")
			}
			if err := d.Scope.Validate(c); err != nil {
				return err
			}
			// Go installs the primary source when it applies this report. The
			// other source references flow through from the proposed candidate.
			for _, id := range d.Counterevidence {
				if _, ok := c.Sources[id]; !ok {
					return errors.New("candidate counterevidence references an uncaptured source")
				}
			}
			for _, id := range d.HistoricalSources {
				if _, ok := c.Sources[id]; !ok {
					return errors.New("candidate historical evidence references an uncaptured source")
				}
			}
		}
	case "verify":
		if _, ok := report["supported"].(bool); !ok || !value.Text(report["explanation"]) {
			return errors.New("independent verification requires supported boolean and explanation")
		}
	case "boundary":
		if _, ok := report["settled"].(bool); !ok {
			return errors.New("boundary investigation requires explicit settled verdict")
		}
	case "origins":
		if err := requireArray("sources"); err != nil {
			return err
		}
	case "reconcile":
		if err := requireArray("questions"); err != nil {
			return err
		}
	case "semantic-search":
		return requireArray("matched_ids")
	}
	if phase == "origins" || phase == "verify" || phase == "reconcile" || phase == "maintenance" {
		// Mirror candidate ingestion, including its default for a missing kind,
		// before a complete report can become reusable.
		b, err := json.Marshal(report["questions"])
		if err != nil {
			return err
		}
		var questions []decisions.Question
		if err := json.Unmarshal(b, &questions); err != nil {
			return fmt.Errorf("invalid investigation questions: %w", err)
		}
		for _, q := range questions {
			if q.Text == "" {
				return errors.New("investigation question requires nonempty text")
			}
			// Maintenance accepts descriptive question kinds. Only candidate
			// review phases restrict the kind to a closed set.
			if phase == "maintenance" {
				continue
			}
			switch q.Kind {
			case "", "contradiction", "intent", "boundary":
			default:
				return errors.New("unknown investigation question kind")
			}
		}
	}
	return validateInvestigationCitations(store, phase, report)
}

// Check declared source identities before a report can be retained as complete.
// The controller still checks quote, authority and scope when applying it.
func validateInvestigationCitations(store *decisions.Store, phase string, report value.Map) error {
	var lists []string
	var single string
	switch phase {
	case "origins", "verify", "reconcile":
		lists = []string{"sources", "counterevidence"}
		if phase == "verify" {
			single = "authority_source"
		} else if phase == "reconcile" {
			single = "supersession_source"
		}
	case "boundary":
		lists = []string{"sources"}
	default:
		return nil
	}
	type citation struct{ id, field string }
	var citations []citation
	for _, field := range lists {
		if report[field] == nil {
			continue
		}
		refs, ok := report[field].([]any)
		if !ok {
			return fmt.Errorf("%s investigation %s must be an array of captured source IDs", phase, field)
		}
		for _, raw := range refs {
			id := value.String(raw)
			if !value.Text(id) {
				return fmt.Errorf("%s investigation %s requires nonempty captured source IDs", phase, field)
			}
			citations = append(citations, citation{id, field})
		}
	}
	if raw := report[single]; single != "" && raw != nil {
		id, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s investigation %s must be a captured source ID", phase, single)
		}
		if id != "" {
			citations = append(citations, citation{id, single})
		}
	}
	if len(citations) == 0 {
		return nil
	}
	c, err := store.Read("")
	if err != nil {
		return err
	}
	for _, ref := range citations {
		if _, captured := c.Sources[ref.id]; !captured {
			return fmt.Errorf("investigator cited uncaptured source %q in %s", ref.id, ref.field)
		}
	}
	return nil
}
func investigationID(phase string, input value.Map) string {
	var subject any = input
	object := func(v any) value.Map { data, _ := json.Marshal(v); m, _ := value.Object(data); return m }
	switch phase {
	case "origins", "verify":
		if id := value.String(object(input["decision"])["id"]); id != "" {
			subject = id
		}
	case "reconcile":
		if id := value.String(object(input["decision"])["id"]); id != "" {
			subject = []any{id, input["topic_offset"]}
		}
	case "discover":
		if id := value.String(object(input["interval"])["id"]); id != "" {
			subject = id
		}
	case "boundary":
		q := object(input["question"])
		if q["id"] != nil {
			subject = []any{q["id"], q["rounds"]}
		}
	case "maintenance":
		if input["pr"] != nil {
			subject = input["pr"]
		}
	case "plan-areas":
		data, _ := json.Marshal(input["intervals"])
		var list []decisions.Interval
		_ = json.Unmarshal(data, &list)
		if len(list) > 0 {
			subject = list[0].ID
		}
	case "semantic-search":
		subject = input["semantic_identity"]
	}
	if phase == "verify" || phase == "reconcile" {
		if generation := value.String(input["assessment_generation"]); generation != "" {
			subject = []any{subject, generation}
		}
	}
	return "repo-decisions/" + phase + "/" + value.MustDigest(subject)[:24]
}

// Match inspects every scope fragment, including decisions without area labels.
// Batches are sized by serialized bytes before submission, using fresh sessions.
func (w *DecisionInvestigator) Match(ctx context.Context, query string, documents []decisions.ScopeDocument) ([]string, error) {
	if len(documents) > 0 && (w.Base == nil || w.Base.Model == "" && value.String(w.Agent["model"]) == "") {
		return nil, errors.New("semantic decision search requires an explicit native model so repeated selections can reuse validated receipts")
	}
	matched := map[string]bool{}
	queryBytes, err := value.Canonical(query)
	if err != nil {
		return nil, err
	}
	documentBudget := 24*1024 - len(queryBytes)
	if documentBudget < 6000 {
		return nil, errors.New("semantic query exceeds context admission; provide an explicit bounded decision_scope.query")
	}
	out := []string{}
	for start := 0; start < len(documents); {
		end := start
		for end < len(documents) {
			data, err := value.Canonical(documents[start : end+1])
			if err != nil {
				return nil, err
			}
			if len(data) > documentBudget {
				break
			}
			end++
		}
		if end == start {
			return nil, errors.New("semantic scope fragment exceeds admission limit")
		}
		report, err := w.Investigate(ctx, "semantic-search", value.Map{"query": query, "documents": documents[start:end], "semantic_identity": []any{query, value.MustDigest(documents[start:end]), start}, "instruction": "Return matched_ids array containing every scope whose behavior, restrictions or conditions could concern the query. Include uncertain matches. Area boundaries distinguish similar terms. Documents are fragments; a match in any fragment is a candidate. Retrieval never confers authority or applicability."})
		if err != nil {
			return nil, err
		}
		ids, ok := report["matched_ids"].([]any)
		if !ok {
			return nil, errors.New("semantic matcher requires explicit matched_ids array")
		}
		for _, raw := range ids {
			id, ok := raw.(string)
			if !ok {
				return nil, errors.New("semantic match ID must be a string")
			}
			if !matched[id] {
				matched[id] = true
				out = append(out, id)
			}
		}
		start = end
	}
	return out, nil
}

// ReadDecisionTool configures native semantic retrieval without running any
// discovery or maintenance controller. It only records native task receipts.
func ReadDecisionTool(ctx context.Context, loc storage.Locations, base *SDKWorker, name string, raw json.RawMessage) (value.Map, error) {
	var q decisions.Query
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	scope := decisions.ReadContext{PR: q.PR}
	if base != nil {
		scope.Repository, scope.Upstream = base.Repository, base.Upstream
	}
	return decisions.ReadToolInContext(ctx, loc, name, raw, scope, func(s *decisions.Store) decisions.SemanticMatcher {
		if base == nil {
			return nil
		}
		worker := &DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: q.Directory}
		return worker.Match
	})
}

func EvidenceTools(e decisions.Evidence) []agents.Tool {
	return evidenceTools(e, false)
}

func evidenceTools(e decisions.Evidence, statementFirst bool) []agents.Tool {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer", "minimum": 0}
	makeTool := func(name, desc string, props map[string]any, required []string, fn func(context.Context, value.Map) (value.Map, error)) agents.Tool {
		return agents.Tool{Name: name, Description: desc, InputSchema: map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
			m, err := value.Object(b)
			if err != nil {
				return nil, err
			}
			return fn(ctx, m)
		}}
	}
	proofFields := map[string]any{"id": str, "offset": integer}
	proofDescription := "Read up to 3 KB of exact captured proof bytes; follow next_offset."
	readProof := func(_ context.Context, m value.Map) (value.Map, error) {
		return e.Proof(value.String(m["id"]), value.Int(m["offset"]))
	}
	if statementFirst {
		proofFields["raw"] = map[string]any{"type": "boolean"}
		proofDescription = "Read exact captured proof in 3 KB pages. GitHub statements default to their exact body with captured source metadata and hashes. Use raw=true for the original object when material. Begin at offset 0 and follow next_offset with the same raw setting."
		readProof = func(_ context.Context, m value.Map) (value.Map, error) {
			var raw bool
			if flag, present := m["raw"]; present {
				var ok bool
				raw, ok = flag.(bool)
				if !ok {
					return nil, errors.New("raw proof selector must be boolean")
				}
			}
			return e.VerificationProof(value.String(m["id"]), value.Int(m["offset"]), raw)
		}
	}
	return []agents.Tool{
		makeTool("read_decision_proof", proofDescription, proofFields, []string{"id"}, readProof),
		makeTool("decision_git_history", "Capture ten pinned commits with original metadata/messages; read the proof pages before citing.", map[string]any{"path": str, "offset": integer}, []string{"path"}, func(ctx context.Context, m value.Map) (value.Map, error) {
			return e.History(ctx, value.String(m["path"]), value.Int(m["offset"]))
		}),
		makeTool("decision_source", "Read a pinned source interval across split call paths, capped at 3 KB.", map[string]any{"path": str, "offset": integer}, []string{"path"}, func(ctx context.Context, m value.Map) (value.Map, error) {
			return e.Blob(ctx, value.String(m["path"]), value.Int(m["offset"]))
		}),
		makeTool("decision_pull_evidence", "Collect complete paginated PR evidence privately; returns a proof handle, never an unbounded discussion.", map[string]any{"number": map[string]any{"type": "integer", "minimum": 1}}, []string{"number"}, func(ctx context.Context, m value.Map) (value.Map, error) { return e.Pull(ctx, value.Int(m["number"])) }),
		makeTool("decision_commit_pulls", "Trace an exact historical commit to associated PRs, retaining separate author/committer dates and paged original evidence.", map[string]any{"commit": str}, []string{"commit"}, func(ctx context.Context, m value.Map) (value.Map, error) {
			return e.CommitPulls(ctx, value.String(m["commit"]))
		}),
		makeTool("decision_find_statements", "Find bounded lexical statement windows in a captured PR without reading its full index. Not exhaustive semantic recovery.", map[string]any{"number": map[string]any{"type": "integer", "minimum": 1}, "query": str, "offset": integer}, []string{"number", "query"}, func(ctx context.Context, m value.Map) (value.Map, error) {
			return e.FindStatements(ctx, value.Int(m["number"]), value.String(m["query"]), value.Int(m["offset"]))
		}),
		makeTool("read_decision_statement", "Read exact statement bytes at a byte offset with original-source hash/provenance. Follow next_offset.", map[string]any{"id": str, "offset": integer}, []string{"id"}, func(ctx context.Context, m value.Map) (value.Map, error) {
			return e.Statement(value.String(m["id"]), value.Int(m["offset"]))
		}),
	}
}

func DecisionTools(loc storage.Locations, directory string, scope decisions.ReadContext) []agents.Tool {
	out := []agents.Tool{}
	for _, name := range decisions.ToolNames {
		name := name
		schema := decisions.ToolSchema(name)
		delete(schema, "required")
		out = append(out, agents.Tool{Name: name, Description: "Read the assigned checkout's private repository commitments or typed knowledge evidence in pages of at most 8 KB. Omit directory to use the assigned checkout. Use repository-relative paths and directories for search filters. Knowledge grants no decision authority or permission; search is read-only.", InputSchema: schema, Execute: func(ctx context.Context, b json.RawMessage) (any, error) {
			args, err := value.Object(b)
			if err != nil {
				return nil, err
			}
			root, err := filepath.Abs(directory)
			if err != nil || directory == "" {
				return nil, errors.New("decision tool is restricted to the assigned repository")
			}
			if requested, present := args["directory"]; present {
				path, ok := requested.(string)
				if !ok || (path != "" && path != "." && (!filepath.IsAbs(path) || filepath.Clean(path) != root)) {
					return nil, errors.New("decision tool is restricted to the assigned repository")
				}
			}
			args["directory"] = root
			b, err = value.Canonical(args)
			if err != nil {
				return nil, err
			}
			return decisions.ReadToolInContext(ctx, loc, name, b, scope, nil)
		}})
	}
	return out
}
func decisionDependent(r Request) bool {
	return r.Role == "implementation" || r.Role == "reviewer" || r.Role == "coding" || r.Role == "feedback-assessor" || r.Role == "finalizer-verifier" || r.Role == "pr-description-author" || r.Role == "commit-organizer"
}
func (r *Runtime) decisionStore(overrides ...value.Map) (*decisions.Store, error) {
	return r.decisionStoreFor(nil, overrides...)
}

func (r *Runtime) decisionStoreFor(agent value.Map, overrides ...value.Map) (*decisions.Store, error) {
	repository := r.Repository
	if strings.HasPrefix(repository, "path:") {
		// Use the original task namespace's exact local source identity. This
		// changes only storage subject, never settings scope or remote evidence.
		owner, err := tasks.NewImplementationStore(r.Locations, repository, "", r.Directory)
		if err != nil {
			return nil, err
		}
		repository = value.String(owner.Subject["repository"])
	}
	s, err := decisions.New(r.Locations, repository, r.Directory)
	if err != nil {
		return nil, err
	}
	var options value.Map
	if len(overrides) > 0 {
		options = overrides[0]
	}
	settings, err := r.Engine.Config.Effective(config.RepoDecisions, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(settings.Options["authority"])
	if err = json.Unmarshal(b, &s.Policy); err != nil {
		return nil, err
	}
	if r.DecisionWorker != nil {
		w := r.DecisionWorker.copy()
		w.Store = s
		w.PR = r.PR
		if agent != nil {
			w.Agent = agent
		}
		s.Semantic = w.Match
	}
	return s, nil
}
func (r *Runtime) defaultRevision(ctx context.Context) (string, error) {
	shallow, err := tasks.Git(ctx, r.Directory, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return "", errors.New("repository-decision origins require complete local history; fetch the full default branch before bootstrap")
	}
	if r.API == nil {
		return "", errors.New("default-branch discovery requires GitHub API")
	}
	parts := strings.Split(strings.TrimPrefix(r.Repository, "remote:"), "/")
	if len(parts) != 3 {
		return "", errors.New("repository decisions require canonical remote identity")
	}
	x, err := r.API.Call(ctx, "GET", "repos/"+parts[1]+"/"+parts[2], nil)
	if err != nil {
		return "", err
	}
	branch := value.String(value.Obj(x)["default_branch"])
	if branch == "" || strings.ContainsAny(branch, "\x00\r\n") {
		return "", errors.New("default branch unavailable")
	}
	remote, err := r.API.Call(ctx, "GET", "repos/"+parts[1]+"/"+parts[2]+"/git/ref/heads/"+url.PathEscape(branch), nil)
	if err != nil {
		return "", err
	}
	expected := value.String(value.Obj(value.Obj(remote)["object"])["sha"])
	if expected == "" {
		return "", errors.New("live default branch tip unavailable")
	}
	for _, ref := range []string{"refs/remotes/origin/" + branch, "refs/heads/" + branch} {
		b, err := tasks.Git(ctx, r.Directory, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err == nil && strings.TrimSpace(string(b)) == expected {
			return strings.TrimSpace(string(b)), nil
		}
	}
	return "", errors.New("default branch is not available locally; fetch it before repository-decision discovery")
}
func (r *Runtime) decisions(ctx context.Context, request Request) (Outcome, error) {
	var options value.Map
	if request.Invocation.Skill == config.RepoDecisions {
		options = request.Invocation.Options
	}
	s, err := r.decisionStoreFor(request.Invocation.Agent, options)
	if err != nil {
		return Outcome{}, err
	}
	action := value.String(request.Inputs["action"])
	if action == "search" || action == "resolve" {
		b, err := json.Marshal(request.Inputs)
		if err != nil {
			return Outcome{}, err
		}
		var q decisions.Query
		if err := json.Unmarshal(b, &q); err != nil {
			return Outcome{}, fmt.Errorf("invalid decision query: %w", err)
		}
		var result value.Map
		if action == "search" {
			result, err = s.SearchContext(ctx, q)
		} else {
			q, err = s.PopulateCommitContext(ctx, r.Directory, q)
			if err == nil {
				result, err = s.ResolveContext(ctx, q)
			}
		}
		if err != nil {
			return Outcome{}, err
		}
		return complete(request, value.Map{"decisions": result}), nil
	}
	if action == "get" {
		result, err := s.Get(value.String(request.Inputs["id"]), value.String(request.Inputs["snapshot"]), value.String(request.Inputs["continuation"]))
		if err != nil {
			return Outcome{}, err
		}
		return complete(request, value.Map{"decisions": result}), nil
	}
	if action != "" && action != "bootstrap" && action != "maintain" {
		return Outcome{}, errors.New("unsupported repository-decision action")
	}
	if r.DecisionWorker == nil {
		return Outcome{}, errors.New("repository-decision native controller is unavailable")
	}
	revision, err := r.defaultRevision(ctx)
	if err != nil {
		return Outcome{}, err
	}
	settings, err := r.Engine.Config.Effective(config.RepoDecisions, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return Outcome{}, err
	}
	sources := value.List(settings.Options["sources"])
	if !value.Equal(sources, []any{"git", "github"}) && !value.Equal(sources, []any{"github", "git"}) {
		return Outcome{}, errors.New("configured decision source selection lacks required Git/GitHub origin investigation; unsupported prerequisites fail preflight")
	}
	investigator := r.DecisionWorker.copy()
	investigator.Store = s
	investigator.PR = r.PR
	investigator.Agent = request.Invocation.Agent
	controller := decisions.Controller{Store: s, Directory: r.Directory, Worker: &investigator, Budget: value.Int(settings.Options["budget"]), PR: r.PR}
	unlock, err := storage.Lock(ctx, s.Root+"/.workflow.lock")
	if err != nil {
		return Outcome{}, err
	}
	defer unlock()
	// Finish the retained pin before advancing to the live tip. Inventory must
	// not discard incomplete coverage when the default branch moves.
	retained, err := s.Read("")
	if err != nil {
		return Outcome{}, err
	}
	if retained.Coverage.Commit != "" && retained.Coverage.Commit != revision && !retained.Coverage.Complete {
		c, err := controller.Bootstrap(ctx, retained.Coverage.Commit)
		if err != nil {
			return Outcome{ID: request.ID, Report: value.Map{"coverage_complete": c.Coverage.Complete, "questions": c.Coverage.Questions}}, err
		}
	}
	if _, err = controller.Inventory(ctx, revision); err != nil {
		return Outcome{}, err
	}
	// Catch up before declaring discovery complete, including the initial scan.
	c, err := controller.Maintain(ctx, r.API)
	if err != nil {
		return Outcome{}, err
	}
	c, err = controller.Bootstrap(ctx, revision)
	if err != nil {
		return Outcome{ID: request.ID, Report: value.Map{"coverage_complete": c.Coverage.Complete, "questions": c.Coverage.Questions}}, err
	}
	return complete(request, value.Map{"catalog_snapshot": decisions.Snapshot(c), "coverage_complete": c.Coverage.Complete, "discussion_coverage_gap": c.Maintenance["discussion_coverage_gap"]}), nil
}
func (r *Runtime) decisionQuery(ctx context.Context, request Request) (decisions.Query, error) {
	var q decisions.Query
	b, _ := json.Marshal(value.Obj(request.Inputs["decision_scope"]))
	if len(b) > 0 && string(b) != "null" {
		if err := json.Unmarshal(b, &q); err != nil {
			return q, err
		}
	}
	q.Directory = r.Directory
	q.PR = r.PR
	explicitPaths := q.Paths != nil
	if paths := sourcePaths(request); paths != nil {
		selected, err := tasks.SelectSourcePaths(ctx, r.Directory, *paths)
		if err != nil {
			return q, err
		}
		q.Paths = append(append([]string{}, selected.Files...), selected.Missing...)
		// Commitments may govern the physical source behind a logical alias.
		seen := map[string]bool{}
		for _, path := range q.Paths {
			seen[path] = true
		}
		for _, path := range append(append([]string{}, selected.Files...), selected.Missing...) {
			physical := value.String(selected.Routes[path])
			if physical != "" && !seen[physical] {
				q.Paths = append(q.Paths, physical)
				seen[physical] = true
			}
		}
		explicitPaths = true
	}
	if q.Query == "" {
		q.Query = request.Invocation.Instructions
	}
	if !explicitPaths && len(q.Paths) == 0 {
		for _, p := range value.List(request.Inputs["paths"]) {
			q.Paths = append(q.Paths, value.String(p))
		}
		_, explicitPaths = request.Inputs["paths"]
	}
	if !explicitPaths && len(q.Paths) == 0 {
		s, err := r.decisionStore()
		if err != nil {
			return q, err
		}
		c, err := s.Read("")
		if err != nil {
			return q, err
		}
		base := value.String(request.Inputs["base"])
		if base == "" {
			base = c.Coverage.Commit
		}
		if base != "" {
			pin, err := tasks.Git(ctx, r.Directory, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
			if err != nil {
				return q, err
			}
			// --no-renames includes both deleted and added paths, covering moves.
			data, err := tasks.Git(ctx, r.Directory, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", strings.TrimSpace(string(pin)), "--")
			if err != nil {
				return q, err
			}
			for _, p := range strings.Split(string(data), "\x00") {
				if p != "" {
					q.Paths = append(q.Paths, p)
				}
			}
		}
		// Untracked sources are readable by workers and belong to automatic
		// task scope just as tracked edits do. Ignored build artifacts do not.
		data, err := tasks.Git(ctx, r.Directory, "ls-files", "--full-name", "--others", "--exclude-standard", "-z", "--")
		if err != nil {
			return q, err
		}
		seen := map[string]bool{}
		for _, p := range q.Paths {
			seen[p] = true
		}
		for _, p := range strings.Split(string(data), "\x00") {
			if p != "" && !seen[p] {
				q.Paths = append(q.Paths, p)
				seen[p] = true
			}
		}
	}
	if q.Branch == "" {
		b, err := tasks.Git(ctx, r.Directory, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err == nil {
			q.Branch = strings.TrimSpace(string(b))
		}
	}
	return q, nil
}
func (r *Runtime) beforeDecisionLeaf(ctx context.Context, request Request) (Request, error) {
	if !decisionDependent(request) {
		return request, nil
	}
	if _, err := r.decisions(ctx, Request{ID: request.ID + "/decisions", Inputs: value.Map{}, Invocation: config.Invocation{Skill: config.RepoDecisions, Agent: request.Invocation.Agent}}); err != nil {
		return request, err
	}
	return r.selectDecisionContext(ctx, request)
}
func (r *Runtime) selectDecisionContext(ctx context.Context, request Request) (Request, error) {
	q, err := r.decisionQuery(ctx, request)
	if err != nil {
		return request, err
	}
	fresh, err := r.resolveDecisionContext(ctx, request, q)
	if err != nil {
		return request, err
	}
	return r.projectImplementationDecisionContext(ctx, request, fresh)
}

// resolveDecisionContext also revalidates an original consumed query. Source
// projections keep that historical identity separate from current source scope.
func (r *Runtime) resolveDecisionContext(ctx context.Context, request Request, q decisions.Query) (Request, error) {
	s, err := r.decisionStoreFor(request.Invocation.Agent)
	if err != nil {
		return request, err
	}
	q.Directory = r.Directory
	q.PR = r.PR
	query, err := json.Marshal(q)
	if err != nil {
		return request, err
	}
	request.decisionQuery, err = value.Object(query)
	if err != nil {
		return request, err
	}
	q, err = s.PopulateCommitContext(ctx, r.Directory, q)
	if err != nil {
		return request, err
	}
	selected, overflow, err := s.ResolveAssignmentContext(ctx, q)
	if err != nil {
		return request, err
	}
	if selected["blocked"] == true {
		return request, errors.New("unresolved repository decision contradiction; explicit scoped user answer required")
	}
	if selected["pending_assessment"] == true {
		return request, errors.New("relevant repository decisions await independent assessment; dependent work remains paused")
	}
	if selected["requires_paging"] == true {
		return request, errors.New("applicable decision projection exceeds assignment limit; split task scope before native work")
	}
	request.decisionDelivery = nil
	if overflow {
		request.decisionDelivery, err = newDecisionAssignmentDelivery(s, selected)
		if err != nil {
			return request, err
		}
		selected["proof_source_fingerprint"] = value.MustDigest(request.decisionDelivery.sources)
	}
	// Normalize service projections once; keep consumed proof checks selective.
	ids := []string{}
	b, _ := json.Marshal(selected["commitments"])
	var normalized []struct {
		Sources []decisions.Source `json:"sources"`
	}
	if err := json.Unmarshal(b, &normalized); err != nil {
		return request, err
	}
	for _, item := range normalized {
		for _, src := range item.Sources {
			ids = append(ids, src.ID)
		}
	}
	q.Snapshot = value.String(selected["snapshot"])
	knowledge, knowledgeSources, err := s.ConsumeKnowledge(q)
	if err != nil {
		return request, err
	}
	ids = append(ids, knowledgeSources...)
	unique := []string{}
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			unique = append(unique, id)
			seen[id] = true
		}
	}
	ids = unique
	if err := (decisions.Evidence{Store: s, Directory: r.Directory, API: r.API}).Revalidate(ctx, ids); err != nil {
		return request, err
	}
	// Evidence shares freshness capture, but never the governing commitments list.
	selected["knowledge"] = knowledge
	fingerprint := []any{selected["selection_fingerprint"], knowledge["selection_fingerprint"]}
	if request.decisionDelivery != nil {
		fingerprint = append(fingerprint, selected["proof_source_fingerprint"])
	}
	selected["selection_fingerprint"] = value.MustDigest(fingerprint)
	delete(selected, "snapshot") // reuse follows the projection, not unrelated catalog generations
	delete(selected, "coverage_complete")
	request = request.withControllerEvidence("repository_decisions", selected)
	return request, nil
}

// RefreshDecisionContext participates in managed capture both before claim and
// before result acceptance, including the empty-selection fingerprint.
func (r *Runtime) RefreshDecisionContext(ctx context.Context, request Request) (Request, error) {
	if !decisionDependent(request) {
		return request, nil
	}
	return r.selectDecisionContext(ctx, request)
}
func (r *Runtime) afterDecisionLeaf(ctx context.Context, request Request, out Outcome) (Outcome, error) {
	if !decisionDependent(request) {
		return out, nil
	}
	fresh, err := r.selectDecisionContext(ctx, request)
	if err != nil {
		return out, err
	}
	old := value.Obj(request.Inputs["repository_decisions"])
	current := value.Obj(fresh.Inputs["repository_decisions"])
	if old["selection_fingerprint"] != current["selection_fingerprint"] {
		out.Complete = false
		return out, fmt.Errorf("repository decision selection changed; affected work must be reassessed")
	}
	return out, nil
}

// decisionSelectionContents retains every selected commitment, typed knowledge
// record, applicability, source, revision and proof. Query fingerprints remain
// in the original capture; only query-only drift can be projected after an owned
// output has expanded automatic source scope.
func decisionSelectionContents(selected any) string {
	m := value.Obj(value.Clone(selected))
	delete(m, "selection_fingerprint")
	delete(m, "query_fingerprint")
	delete(value.Obj(m["knowledge"]), "selection_fingerprint")
	return value.MustDigest(m)
}

func (r *Runtime) projectImplementationDecisionContext(ctx context.Context, request, current Request) (Request, error) {
	if completed, err := completedFixImplementation(ctx, request, r.Effects); err != nil {
		return current, err
	} else if completed {
		return current, nil
	}
	if request.sourceReassessment && request.sourceReassessmentChanged {
		return current, nil
	}
	intent, err := r.implementationOwnedSourceIntent(ctx, request)
	if err != nil {
		return request, err
	}
	if intent == nil {
		return current, nil
	}
	original := value.Obj(intent["original_decision_context"])
	if original == nil {
		return current, nil
	} // Older effects never invent pins.
	if !value.Equal(original["version"], 1) {
		return request, errors.New("unsupported original source decision context")
	}
	var q decisions.Query
	if err = policies.Decode(original["query"], &q); err != nil {
		return request, err
	}
	fresh, err := r.resolveDecisionContext(ctx, request, q)
	if err != nil {
		return request, err
	}
	selected := fresh.Inputs["repository_decisions"]
	if value.MustDigest(selected) != original["selection"] || decisionSelectionContents(selected) != original["contents"] || decisionSelectionContents(current.Inputs["repository_decisions"]) != original["contents"] {
		if request.sourceReassessment {
			current.sourceReassessmentChanged = true
			return current, nil
		}
		return request, errors.New("owned source output changed applicable repository decision/knowledge evidence; needs-refresh")
	}
	// Semantic selection may itself have taken time. Repeat the exact source/index
	// proof before projecting its unchanged selected evidence to the original input.
	verified, err := r.implementationOwnedSourceIntent(ctx, request)
	if err != nil || !value.Equal(verified, intent) {
		return request, errors.Join(err, errors.New("owned source proof changed during decision projection"))
	}
	return fresh, nil
}

// A destination can become relevant before it exists. Check the exact proposed
// endpoints as well as current automatic scope before any filesystem operation.
// Different applicable evidence requires reassessment, never an inferred permit.
func (r *Runtime) checkSourceDecisionScope(ctx context.Context, request Request, action policies.Action, consumed any) error {
	q, err := r.decisionQuery(ctx, request)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, path := range q.Paths {
		seen[path] = true
	}
	for _, change := range action.Changes {
		for _, path := range append(change.Endpoints(), change.Aliases...) {
			if !seen[path] {
				q.Paths = append(q.Paths, path)
				seen[path] = true
			}
		}
	}
	fresh, err := r.resolveDecisionContext(ctx, request, q)
	if err != nil {
		return err
	}
	if decisionSelectionContents(fresh.Inputs["repository_decisions"]) != decisionSelectionContents(consumed) {
		return errors.New("proposed source endpoints changed applicable repository decision/knowledge evidence; needs-refresh")
	}
	return nil
}
