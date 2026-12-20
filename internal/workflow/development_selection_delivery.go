package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const developmentSelectionDeliveryVersion = 1

func boundedDevelopmentSelection(request Request) bool {
	return request.decisionDelivery != nil && request.BehaviorRole == "selection" && developmentAlternativesReviewer(request)
}

// Keep the original predecessors in the durable request and scoring gate.
// The native worker gets their exact selection inputs and may read the complete
// captured reports without accessing other work, the catalog or live sources.
func deliverDevelopmentSelection(request Request, cfg *agents.AgentConfig, payload value.Map) error {
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	records, references := map[string][]byte{}, value.Map{}
	names := []string{}
	projections := []struct {
		name   string
		fields []string
	}{
		{"assessment", []string{"purpose", "scope", "work_type", "mandatory_constraints", "evidence"}},
		{"comparison", []string{"rubric", "target_revision", "alternative_coverage", "weights", "anchors", "evidence", "solutions"}},
	}
	for _, projection := range projections {
		record := value.Obj(request.Inputs[projection.name])
		if record == nil && projection.name == "assessment" && request.Inputs["answer"] != nil && request.Inputs["assessment"] == nil {
			continue // Sourced resolution is only assigned the comparison.
		}
		if record == nil || !request.hasControllerEvidence(projection.name) {
			return errors.New("bounded selection requires its exact controller-captured " + projection.name)
		}
		data, err := value.Canonical(record)
		if err != nil {
			return err
		}
		records[projection.name] = data
		names = append(names, projection.name)
		compact := selectionReportFields(record, projection.fields)
		if projection.name == "comparison" {
			solutions := []value.Map{}
			for _, raw := range value.List(record["solutions"]) {
				original := value.Obj(raw)
				option := selectionReportFields(original, []string{
					"id", "kind", "approach", "feasible", "feasibility_reason", "recommended", "recommendation_reason",
					"material_doubts", "ratings", "rating_evidence", "total", "evidence", "complexity", "intrusiveness",
				})
				option["production_loc"] = selectionReportFields(value.Obj(original["production_loc"]), []string{"min", "expected", "max"})
				solutions = append(solutions, option)
			}
			compact["solutions"] = solutions
		}
		paged := []string{}
		for _, field := range slices.Sorted(maps.Keys(record)) {
			if !value.Equal(compact[field], record[field]) {
				paged = append(paged, field)
			}
		}
		references[projection.name] = value.Map{"sha256": value.Hash(data), "total_bytes": len(data), "paged_fields": paged}
		inputs[projection.name] = compact
	}
	if options := inputs["alternatives_options"]; options != nil && value.Equal(options, payload["options"]) {
		inputs["alternatives_options"] = value.Map{"delivery_reference": "options"}
	}
	if request.retainedCompletionCheck {
		primary := maps.Clone(value.Obj(inputs["primary_assignment"]))
		original := maps.Clone(value.Obj(primary["request"]))
		originalInputs := maps.Clone(value.Obj(original["inputs"]))
		for name, reference := range references {
			if !value.Equal(originalInputs[name], request.Inputs[name]) {
				return errors.New("retained completion " + name + " differs from its primary assignment")
			}
			originalInputs[name] = value.Merge(value.Obj(reference), value.Map{"delivery_reference": "inputs." + name})
		}
		for _, name := range []string{"requirements", "target_revision", "original_request", "parameters", "decision_scope", "alternatives_options", "answer"} {
			if v := originalInputs[name]; v != nil && value.Equal(v, request.Inputs[name]) {
				originalInputs[name] = value.Map{"delivery_reference": "inputs." + name}
			}
		}
		original["inputs"] = originalInputs
		primary["request"] = original
		inputs["primary_assignment"] = primary
	}
	inputs["alternatives_report_delivery"] = value.Map{"version": developmentSelectionDeliveryVersion, "reports": references}
	payload["inputs"] = inputs

	const toolName = "read_assigned_alternatives_report"
	for _, tool := range cfg.Tools {
		if tool.Name == toolName {
			return errors.New("alternatives report delivery tool name conflicts with an assigned tool")
		}
	}
	cfg.Tools = append(cfg.Tools, agents.Tool{
		Name:        toolName,
		Description: "Read an exact assigned predecessor report in bounded JSON-text pages. Use field for one exact top-level key, or omit it for the full report. Start at offset 0 and follow next_offset.",
		InputSchema: value.Map{"type": "object", "properties": value.Map{
			"report": value.Map{"type": "string", "enum": names},
			"offset": value.Map{"type": "integer", "minimum": 0},
			"field":  value.Map{"type": "string"},
		}, "required": []string{"report", "offset"}, "additionalProperties": false},
		Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			args, err := value.Object(raw)
			if err != nil {
				return nil, err
			}
			name, offset := value.String(args["report"]), value.Int(args["offset"])
			data, ok := records[name]
			if !ok || !value.Equal(args["offset"], offset) || offset < 0 {
				return nil, errors.New("read requires an assigned alternatives report and an exact byte offset")
			}
			field, partial := args["field"]
			argc := 2
			if partial {
				argc++
				record, err := value.Object(data)
				if err != nil {
					return nil, err
				}
				part, exists := record[value.String(field)]
				if !value.Text(field) || !exists {
					return nil, errors.New("field is outside the assigned alternatives report")
				}
				data, err = value.Canonical(part)
				if err != nil {
					return nil, err
				}
			}
			if len(args) != argc || offset > len(data) {
				return nil, errors.New("invalid alternatives report read")
			}
			var metadata value.Map
			if partial {
				metadata = value.Map{"report_sha256": value.Hash(records[name])}
			}
			return assignedRecordPage(name, data, offset, metadata)
		},
	})
	cfg.Instructions += " Inputs contains the selection fields from the captured reports. alternatives_report_delivery lists report hashes and paged_fields (omitted or partial). Use read_assigned_alternatives_report to check other material evidence before deciding, including findings or full solutions when relevant. Read just the named field when sufficient and follow next_offset. Follow delivery_reference for duplicate inputs. Reports confer no action authority."
	return nil
}

func selectionReportFields(report value.Map, fields []string) value.Map {
	projected := value.Map{}
	for _, field := range fields {
		if v, ok := report[field]; ok {
			projected[field] = v
		}
	}
	return projected
}
