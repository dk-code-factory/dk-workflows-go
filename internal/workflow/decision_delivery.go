package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const decisionAssignmentDeliveryVersion = 1

const initialDevelopmentDecisionReadControl = "go_initial_development_decision_read"
const initialDevelopmentDecisionReadVersion = 1
const publishedReviewDecisionReadControl = "go_published_review_decision_reads"
const publishedReviewDecisionReadVersion = 1

func focusedComparisonDecisionRead(request Request, provider agents.Provider) bool {
	if provider != agents.Codex {
		return false
	}
	switch developmentComparisonPart(request) {
	case comparisonEvidencePart:
		return validComparisonDecisionReadVersion(request.focusedDecisionRead)
	case comparisonOptionsPart:
		return request.focusedDecisionRead == comparisonOptionDecisionReadVersion ||
			request.focusedDecisionRead == comparisonSelectionDecisionReadVersion
	default:
		return false
	}
}

func focusedSelectionDecisionRead(request Request, provider agents.Provider) bool {
	return provider == agents.Codex && request.focusedDecisionRead == comparisonSelectionDecisionReadVersion &&
		boundedDevelopmentSelection(request) && selectionDeliveryVersion(request) == splitComparisonSelectionDeliveryVersion
}

// Pin before admitting this implementation child. A previously started
// implementation without a pin retains its original delivery on continuation.
func (r *Runtime) pinInitialDevelopmentDecisionRead(ctx context.Context, request Request) (bool, error) {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return false, nil
	}
	sdk, ok := worker.Worker.(*SDKWorker)
	if !ok {
		return false, nil
	}
	provider, _ := sdk.selection(request)
	var enabled bool
	err := r.Engine.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		if pin, exists := control[initialDevelopmentDecisionReadControl]; exists {
			if !value.Equal(pin, initialDevelopmentDecisionReadVersion) || provider != agents.Codex {
				return errors.New("unsupported retained initial development decision delivery")
			}
			enabled = true
			return nil
		}
		if provider == agents.Codex && value.Obj(control["tasks"])[request.ID] == nil {
			control[initialDevelopmentDecisionReadControl] = initialDevelopmentDecisionReadVersion
			enabled = true
		}
		return nil
	})
	return enabled, err
}

func focusedInitialDevelopmentDecisionRead(request Request, provider agents.Provider) bool {
	return provider == agents.Codex && request.initialDecisionRead && boundedInitialDevelopmentImplementation(request)
}

// Admit delivery per review slot so another slot cannot upgrade a retained task.
func (r *Runtime) pinPublishedReviewDecisionRead(ctx context.Context, request Request) (bool, error) {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return false, nil
	}
	sdk, ok := worker.Worker.(*SDKWorker)
	if !ok {
		return false, nil
	}
	provider, _ := sdk.selection(request)
	var enabled bool
	err := r.Engine.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		raw, exists := control[publishedReviewDecisionReadControl]
		pins := value.Obj(raw)
		if exists && pins == nil {
			return errors.New("invalid retained published review decision delivery")
		}
		if pin, pinned := pins[request.ID]; pinned {
			if !value.Equal(pin, publishedReviewDecisionReadVersion) || provider != agents.Codex {
				return errors.New("unsupported retained published review decision delivery")
			}
			enabled = true
		} else if provider == agents.Codex && value.Obj(control["tasks"])[request.ID] == nil {
			if pins == nil {
				pins = value.Map{}
				control[publishedReviewDecisionReadControl] = pins
			}
			pins[request.ID] = publishedReviewDecisionReadVersion
			enabled = true
		}
		return nil
	})
	return enabled, err
}

func focusedPublishedReviewDecisionRead(request Request, provider agents.Provider) bool {
	return provider == agents.Codex && request.publishedDecisionRead && publishedDevelopmentReviewer(request) &&
		!request.retainedCompletionCheck
}

type decisionAssignmentDelivery struct {
	store   *decisions.Store
	sources map[string]decisions.Source
}

// Pin only references on the exact selected records. An area's locator or a
// question's arbitrary proof string is not a source grant.
func newDecisionAssignmentDelivery(store *decisions.Store, selected value.Map) (*decisionAssignmentDelivery, error) {
	snapshot := value.String(selected["snapshot"])
	if snapshot == "" {
		return nil, errors.New("repository decision delivery has no selected snapshot")
	}
	catalog, err := store.Read(snapshot)
	if err != nil {
		return nil, err
	}
	delivery := &decisionAssignmentDelivery{store: store, sources: map[string]decisions.Source{}}
	pin := func(id string) {
		if source, exists := catalog.Sources[id]; exists {
			delivery.sources[id] = source
		}
	}
	for _, raw := range value.List(selected["commitments"]) {
		row := value.Obj(raw)
		d, _ := row["decision"].(decisions.Decision)
		for _, id := range slices.Concat(d.Sources, d.Counterevidence, d.HistoricalSources, []string{d.DateSource, d.SupersessionSource, d.RevisionSource}) {
			pin(id)
		}
		resolutions, _ := row["scoped_resolutions"].([]decisions.Question)
		for _, resolution := range resolutions {
			pin(resolution.Source)
		}
	}
	return delivery, nil
}

// Change only the native prompt. Managed capture and all later gates retain
// the original repository_decisions record, including the complete projection.
func (d *decisionAssignmentDelivery) prepare(request Request, cfg *agents.AgentConfig, payload value.Map) error {
	if !request.hasControllerEvidence("repository_decisions") {
		return errors.New("repository decision delivery requires the complete controller selection")
	}
	selected := value.Obj(request.Inputs["repository_decisions"])
	if selected["proof_source_fingerprint"] != value.MustDigest(d.sources) {
		return errors.New("repository decision delivery source pins changed")
	}
	pages, records, err := decisionAssignmentPages(value.List(selected["commitments"]))
	if err != nil {
		return err
	}
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	wire := maps.Clone(value.Obj(inputs["repository_decisions"]))
	delete(wire, "commitments")
	wire["delivery"] = value.Map{"version": decisionAssignmentDeliveryVersion, "pages": pages}
	inputs["repository_decisions"] = wire
	if request.retainedCompletionCheck {
		primary := maps.Clone(value.Obj(inputs["primary_assignment"]))
		original := maps.Clone(value.Obj(primary["request"]))
		originalInputs := maps.Clone(value.Obj(original["inputs"]))
		if !value.Equal(originalInputs["repository_decisions"], selected) {
			return errors.New("retained completion decision selection differs from its primary assignment")
		}
		originalInputs["repository_decisions"] = value.Map{"selection_fingerprint": selected["selection_fingerprint"], "delivery_reference": "inputs.repository_decisions"}
		original["inputs"] = originalInputs
		primary["request"] = original
		inputs["primary_assignment"] = primary
	}
	payload["inputs"] = inputs
	focused := focusedComparisonDecisionRead(request, cfg.Provider) || focusedSelectionDecisionRead(request, cfg.Provider) ||
		focusedInitialDevelopmentDecisionRead(request, cfg.Provider) || focusedPublishedReviewDecisionRead(request, cfg.Provider)
	tool := d.readTool(records, sourcePaths(request), focused)
	for _, existing := range cfg.Tools {
		if existing.Name == tool.Name {
			return errors.New("repository decision delivery tool name conflicts with an assigned tool")
		}
	}
	cfg.Tools = append(cfg.Tools, tool)
	cfg.Instructions += " Inputs.repository_decisions.delivery.pages contains every selected commitment and its exact scope, status, applicability and proof handles. Account for all pages."
	if focused {
		cfg.Instructions += " Use the inline commitments first. For a material question, read_assigned_decision with kind=decision gives exact rationale, consequences and authority excerpts for that selected ID. Set raw=true when other details from the full record are material. Use kind=proof for an exact assigned source."
	} else {
		cfg.Instructions += " Use read_assigned_decision with kind=decision and the exact selected decision ID for its full captured record, or kind=proof and an exact assigned source ID for captured evidence."
	}
	cfg.Instructions += " Follow next_offset. Neither a source reference nor a read grants action permission."
	return nil
}

func decisionAssignmentPages(commitments []any) ([]value.Map, map[string]value.Map, error) {
	var pages []value.Map
	records := make(map[string]value.Map, len(commitments))
	rows := []value.Map{}
	page := func(rows []value.Map) value.Map {
		return value.Map{"index": len(pages) + 1, "commitments": rows}
	}
	for _, raw := range commitments {
		row := value.Obj(raw)
		compact := row // A superseded record already contains only its ID and replacement IDs.
		if d := value.Obj(row["decision"]); d != nil {
			id := value.String(d["id"])
			records[id] = row
			compact = value.Map{"id": id}
			for _, key := range []string{"revision", "status", "constraint", "scope", "sources", "counterevidence", "historical_sources", "verification", "date_source", "supersedes", "supersession_source", "revision_source", "conflicts"} {
				if v, exists := d[key]; exists {
					compact[key] = v
				}
			}
			for _, key := range []string{"applicability", "uncertain", "scoped_resolutions", "assessment_state", "superseded_within_task_by"} {
				if v := row[key]; v != nil {
					compact[key] = v
				}
			}
		}
		combined := append(rows, compact)
		encoded, err := value.Canonical(page(combined))
		if err != nil {
			return nil, nil, err
		}
		if len(encoded) <= decisions.PageBytes {
			rows = combined
			continue
		}
		if len(rows) != 0 {
			pages = append(pages, page(rows))
		}
		rows = []value.Map{compact}
		encoded, err = value.Canonical(page(rows))
		if err != nil || len(encoded) > decisions.PageBytes {
			return nil, nil, errors.New("one repository decision exceeds the assignment page limit; split task scope before native work")
		}
	}
	if len(rows) > 0 {
		pages = append(pages, page(rows))
	}
	return pages, records, nil
}

func (d *decisionAssignmentDelivery) readTool(records map[string]value.Map, paths *[]string, focused bool) agents.Tool {
	description := "Read a full assigned decision record or its captured proof in bounded pages. Proofs default to exact GitHub statement text where available. Set raw=true for the original proof object. Follow next_offset with the same kind and raw setting."
	if focused {
		description = "Read exact rationale, consequences and authority excerpts for a selected decision, or its captured proof. Set raw=true for the full decision record or original proof object. Proofs otherwise favor exact GitHub statement text. Follow next_offset with the same kind and raw setting."
	}
	return agents.Tool{Name: "read_assigned_decision", Description: description,
		InputSchema: value.Map{"type": "object", "properties": value.Map{
			"kind": value.Map{"type": "string", "enum": []string{"decision", "proof"}}, "id": value.Map{"type": "string"},
			"offset": value.Map{"type": "integer", "minimum": 0}, "raw": value.Map{"type": "boolean"},
		}, "required": []string{"kind", "id", "offset"}, "additionalProperties": false},
		Execute: func(ctx context.Context, data json.RawMessage) (any, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			args, err := value.Object(data)
			if err != nil {
				return nil, err
			}
			id, offset := value.String(args["id"]), value.Int(args["offset"])
			if !value.Equal(args["offset"], offset) || offset < 0 {
				return nil, errors.New("invalid assigned decision offset")
			}
			switch args["kind"] {
			case "decision":
				record, selected := records[id]
				if !selected {
					return nil, errors.New("decision is outside the selected assignment")
				}
				if focused && !value.Bool(args["raw"]) {
					details := selectionReportFields(value.Obj(record["decision"]), []string{
						"rationale", "unsafe_simplification", "consequence", "decision_date", "revision_quote", "supersession_quote",
					})
					data, err := value.Canonical(details)
					if err != nil {
						return nil, err
					}
					if offset > len(data) {
						return nil, errors.New("assigned decision offset is outside the record")
					}
					return assignedRecordPage(id, data, offset, value.Map{
						"representation": "decision_rationale", "record_sha256": value.MustDigest(record),
					})
				}
				return assignedDecisionRecordPage(id, record, offset)
			case "proof":
				source, selected := d.sources[id]
				if !selected || source.Path != "" && !sourceSelected(source.Path, paths) {
					return nil, errors.New("proof is outside the selected assignment")
				}
				return (decisions.Evidence{Store: d.store}).AssignedProof(source, offset, value.Bool(args["raw"]))
			default:
				return nil, errors.New("assigned decision read requires a decision or proof kind")
			}
		}}
}

func assignedDecisionRecordPage(id string, record value.Map, offset int) (value.Map, error) {
	data, err := value.Canonical(record)
	if err != nil {
		return nil, err
	}
	if offset > len(data) {
		return nil, errors.New("assigned decision offset is outside the record")
	}
	return assignedRecordPage(id, data, offset, nil)
}

func assignedRecordPage(id string, data []byte, offset int, metadata value.Map) (value.Map, error) {
	return assignedRecordPageWithSpan(id, data, offset, 3072, metadata)
}

func assignedRecordPageWithSpan(id string, data []byte, offset, span int, metadata value.Map) (value.Map, error) {
	hash := value.Hash(data)
	page := func(end int) value.Map {
		result := value.Map{"id": id, "encoding": "utf-8", "data": string(data[offset:end]), "sha256": hash, "offset": offset, "total_bytes": len(data)}
		if end < len(data) {
			result["next_offset"] = end
		}
		maps.Copy(result, metadata)
		return result
	}
	result := page(min(offset+span, len(data)))
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(encoded) > decisions.PageBytes {
		if span > 3072 {
			return assignedRecordPage(id, data, offset, metadata)
		}
		// Canonical record bytes are ASCII. Even six-byte JSON escapes fit
		// with the bounded decision ID and metadata in the smaller page.
		result = page(min(offset+1024, len(data)))
	}
	return result, nil
}
