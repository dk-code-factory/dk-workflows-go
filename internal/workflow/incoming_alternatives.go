package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const issueProvider = "dk-workflows:dk-issue-alternatives"
const legacyProvider = "dk-workflows:dk-alternatives-review"
const manualProvider = "dk-workflows:dk-pr-review-alternatives"
const fixOwner = "dk-workflows:dk-pr-fix"
const incomingProvider = "dk-workflows:dk-pr-alternatives"
const incomingOwner = "dk-workflows:dk-pr-review"

// Retain the exact SDK assignment as a resource of the shared PR stage.
func (w *ManagedWorker) captureAssignment(ctx context.Context, request Request, spec value.Map) (tasks.Capture, error) {
	if request.assessedTask == nil {
		return tasks.CaptureSpec(ctx, spec)
	}
	if spec["cacheable"] != true || spec["governing_inputs_complete"] != true || spec["go_source_write"] == true || request.Role != "reviewer" || !value.Equal(spec["go_checklist"], tasks.CompletionChecklist()) {
		return tasks.Capture{}, errors.New("incoming assessment requires a complete read-only managed assignment")
	}
	if request.assessedCheck == nil {
		return tasks.Capture{}, errors.New("missing incoming assessment pin")
	}
	if err := request.assessedCheck(ctx); err != nil {
		return tasks.Capture{}, err
	}
	item := value.Clone(request.assessedTask).(value.Map)
	d := value.Obj(item["definition"])
	d["resources"] = value.Obj(spec["skill"])["resources"]
	d["assigned_instructions"] = value.Obj(spec["task"])["instructions"]
	d["instructions"] = spec["instructions"]
	d["inputs"] = value.Merge(value.Obj(d["inputs"]), value.Obj(spec["inputs"]))
	d["options"] = value.Map{"sdk_assignment": spec["options"]}
	d["native_review"] = spec["native_review"]
	d["governing_inputs_complete"] = true
	return w.Store.CaptureAssessedSDK(ctx, item)
}

const agreementInstructions = `
Identify effective agreements, conditions and exceptions from the original PR, discussion and direct instructions. Apply the scoped pr_decision_handoff when present. Keep excluded and superseded choices separate. Treat governing agreements as mandatory constraints. Explicit reconsideration permits comparison only. Label conflicting advice or selections in the relevant rationale, tradeoffs or reason with the original source and scope. Carry unresolved conflicts to the coordinator. Ranking cannot grant permission to change an agreement.`

var incomingOutputs = map[string]string{
	"assessment":   "purpose, scope, rationale, work_type (small_fix, feature or mixed), mandatory_constraints, rubrics [{id,scope,rationale,evidence,work_type,weights,anchors}]. Use per-criterion integer weights totaling 100 and text anchors keyed by 0, 50 and 100.",
	"inventory":    "coverage and decisions [{id,origin,scope,decision,reason,questionable,evidence,rubric}]. Use short stable alphanumeric IDs.",
	"comparison":   "rubric, target_revision, solutions including retaining the PR implementation. Include feasibility, tradeoffs, ratings and rating_evidence per rubric criterion.",
	"selection":    "mode, choice, reason and rejection_reasons by alternative ID. Never invent a user choice. Return null choice if policy requires user input.",
	"interactions": "compatible (boolean), reason and required_changes for incompatible choices.",
	"alignment":    "alignment (aligned, mismatch or uncertain), reason and required_changes for a mismatch.",
	"verification": "disposition (confirmed, rejected or uncertain), reason and required_changes if confirmed.",
}

func (r *Runtime) incomingAlternatives(ctx context.Context, request Request) (Outcome, error) {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok || worker.Store == nil || worker.Store.Subject["pr"] != r.PR || r.PR == "" || request.development != nil {
		return Outcome{}, errors.New("dk-pr-alternatives requires the incoming review's managed PR store or a managed PR alternatives assignment")
	}
	ctx = tasks.WithAssessedController(tasks.WithTaskPolicy(ctx, r.Engine.Config, r.Directory), alternatives.Controller{})
	if err := worker.Store.Initialize(ctx); err != nil {
		return Outcome{}, err
	}
	pin, err := r.pull(ctx)
	if err != nil {
		return Outcome{}, err
	}
	feedback, err := r.feedback(ctx, request)
	if err != nil {
		return Outcome{}, err
	}
	metadata := value.Map{"headRefOid": pin.Head, "body": pin.Body, "title": pin.Title, "base": pin.Base, "target": pin.BaseTip, "pr": pin.URL}
	data, err := value.Canonical(metadata)
	if err != nil {
		return Outcome{}, err
	}
	path := filepath.Join(worker.Store.Root, "inputs", value.Hash(data)+".json")
	if prior, err := os.ReadFile(path); err == nil {
		if !bytes.Equal(prior, data) {
			return Outcome{}, errors.New("retained PR assessment metadata changed")
		}
	} else if !os.IsNotExist(err) {
		return Outcome{}, err
	} else if err := storage.Atomic(path, data); err != nil {
		return Outcome{}, err
	}
	manual := ""
	var original []byte
	check := func(ctx context.Context) error {
		if manual != "" {
			current, err := os.ReadFile(manual)
			if err != nil || !bytes.Equal(current, original) {
				return errors.New("manual alternatives request changed")
			}
		}
		current, err := r.pull(ctx)
		if err != nil {
			return err
		}
		if current.Head != pin.Head || current.Base != pin.Base || current.BaseTip != pin.BaseTip || current.Body != pin.Body || current.Title != pin.Title || current.URL != pin.URL {
			return errors.New("PR changed during assessment")
		}
		head, err := tasks.Git(ctx, r.Directory, "rev-parse", "HEAD")
		if err != nil || strings.TrimSpace(string(head)) != pin.Head {
			return errors.New("incoming assessment checkout differs from reviewed head")
		}
		return nil
	}
	owner := request.incomingParent
	if owner == nil {
		if request.policyRoot != request.ID || !value.Text(request.ID) {
			return Outcome{}, errors.New("standalone alternatives require the original user request")
		}
		consumer := incomingOwner
		if request.Invocation.Skill == issueProvider || request.Invocation.Skill == legacyProvider {
			consumer = fixOwner
		}
		owner = &config.Invocation{Skill: consumer, Options: value.Map{"alternatives": value.Map{"enabled": true}}, Instructions: request.Invocation.Instructions}
		if request.Invocation.Skill == manualProvider {
			manual = value.String(request.Inputs["alternatives_request"])
			original, err = os.ReadFile(manual)
			if err != nil {
				return Outcome{}, err
			}
			artifact, err := value.Object(original)
			if err != nil || artifact["id"] != request.ID || artifact["instruction"] != request.Invocation.Instructions {
				return Outcome{}, errors.New("manual alternatives require matching original request ID and instruction")
			}
		}
	}
	consumer := owner.Skill
	_, provider, err := tasks.AssessedIdentity(consumer, "assessment", "")
	if err != nil {
		return Outcome{}, err
	}
	var overrides []value.Map
	if request.Invocation.Skill == provider && len(request.Invocation.Options) > 0 {
		overrides = append(overrides, request.Invocation.Options)
	}
	local, err := config.AssessmentOptions(provider, owner.Options, overrides...)
	if err != nil {
		return Outcome{}, err
	}
	settings, err := r.Engine.Config.Effective(provider, r.Repository, r.Engine.Upstream, local)
	if err != nil {
		return Outcome{}, err
	}
	controller := alternatives.Controller{}
	governing := func() (value.Map, error) {
		if manual != "" {
			return alternatives.CurrentRequest(ctx, worker.Store, consumer, manual, func() (github.Pull, error) { return pin, nil })
		}
		effective, err := r.Engine.Config.Effective(consumer, r.Repository, r.Engine.Upstream, owner.Options)
		if err != nil {
			return nil, err
		}
		return controller.Governing(ctx, worker.Store, consumer, value.Obj(effective.Options["alternatives"]))
	}
	attempted := map[string]bool{}
	for {
		if err := check(ctx); err != nil {
			return Outcome{}, err
		}
		plan, err := governing()
		if err != nil {
			return Outcome{}, err
		}
		history, err := worker.Store.AlternativeHistory("", consumer)
		if err != nil {
			return Outcome{}, err
		}
		var snapshot value.Map
		if manual != "" {
			snapshot, err = worker.Store.RequestedStages(ctx, consumer, manual)
		} else if value.Obj(history["route"])["kind"] == "alternatives" {
			snapshot, err = worker.Store.LegacyAlternativeStages(consumer)
		} else {
			snapshot, err = worker.Store.AssessedStages(consumer)
		}
		if err != nil {
			return Outcome{}, err
		}
		prior := value.Map{}
		for label, raw := range value.Obj(snapshot["stages"]) {
			if report := value.Obj(value.Obj(raw)["record"])["report"]; report != nil {
				prior[label] = report
			}
		}
		if plan["release_reviewers"] == true {
			fresh, err := r.feedback(ctx, request)
			if err != nil || !value.Equal(fresh.Report, feedback.Report) {
				return Outcome{}, errors.Join(err, errors.New("discussion changed during assessment"))
			}
			freshPlan, err := governing()
			if err != nil || !value.Equal(plan, freshPlan) || len(value.List(plan["governing_evidence"])) == 0 {
				return Outcome{}, errors.Join(err, errors.New("alternatives changed before reviewer handoff"))
			}
			if err := check(ctx); err != nil {
				return Outcome{}, err
			}
			return complete(request, value.Map{"alternatives": plan, "design_context": prior}), nil
		}
		item := value.Obj(plan["next_task"])
		recovery := plan["outcome"] == "recovery_required"
		if recovery {
			for _, raw := range value.Obj(snapshot["stages"]) {
				row := value.Obj(raw)
				if row["key"] == item["key"] && row["problem"] != nil && value.Obj(value.Obj(row["components"])["options"])["sdk_assignment"] != nil {
					item = value.Clone(row["managed"]).(value.Map)
					break
				}
			}
		}
		if (!recovery && plan["outcome"] != "review_required") || item["kind"] != "assessed-alternatives" || item["skill"] != consumer {
			return Outcome{ID: request.ID, Report: value.Map{"alternatives": plan}}, fmt.Errorf("dk-pr-alternatives requires %s at %s", plan["outcome"], plan["stage"])
		}
		stage := value.String(item["stage"])
		task, _, err := tasks.AssessedIdentity(consumer, stage, value.String(item["decision"]))
		if err != nil {
			return Outcome{}, err
		}
		if attempted[task] {
			return Outcome{}, errors.New("assessment made no progress; recover the retained stage")
		}
		attempted[task] = true
		item["options"] = owner.Options
		if request.Invocation.Skill == provider && len(request.Invocation.Options) > 0 {
			item["alternatives_options"] = request.Invocation.Options
		}
		if r.Engine.Upstream != "" {
			item["upstream"] = r.Engine.Upstream
		}
		d := value.Obj(item["definition"])
		d["git"] = value.Map{"checkout": r.Directory, "head": pin.Head, "base": pin.Base, "target": pin.BaseTip}
		d["inputs"] = value.Map{"alternatives_current_pr": path}
		if manual != "" && stage != "assessment" {
			value.Obj(d["inputs"])["alternatives_request"] = manual
		}
		behavior, err := r.Engine.Config.Behavior(provider, stage, r.Repository, r.Engine.Upstream, request.Invocation.Behavior, local)
		if err != nil {
			return Outcome{}, err
		}
		child := ciChild(request, task, "reviewer", behavior.Prompt+agreementInstructions+"\nReturn complete, findings, evidence, checklist and "+incomingOutputs[stage]+" Do not edit, coordinate or publish.\n"+request.Invocation.Instructions, value.Map{})
		child.assessedTask = item
		child.assessedCheck = check
		child = child.withControllerEvidence("review_context", value.Map{"prior": prior, "decision": item["decision"], "pr": metadata, "feedback": feedback.Report, "instructions": owner.Instructions, "stage": stage, "behavior": behavior.Fingerprint, "policy": config.AssessmentPolicy(stage, settings.Options)})
		out, err := r.Engine.execute(ctx, child, []string{consumer, provider})
		if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
			return out, errors.Join(err, fmt.Errorf("dk-pr-alternatives %s lacks accepted native evidence", stage))
		}
	}
}
