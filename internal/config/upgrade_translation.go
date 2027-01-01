package config

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func upgradeDomains() []string {
	return append(slices.Clone(settingsDomains), "instruction-sources", "preferences")
}

// upgradeInventory allows obsolete owned workflow keys during bootstrap.
// Inherited stores must already satisfy the installed schema. Before admission
// every owned store must be valid in the projected layout, including untouched ones.
func (u upgradeSession) upgradeInventory(projected map[string][]byte) error {
	if u.PR != "" {
		path, err := u.domainPath("pr-partition", u.PR)
		if err != nil {
			return err
		}
		data, ok := projected[path]
		if !ok {
			data, err = domainBytes(path)
			if err != nil {
				return err
			}
		}
		if _, err = domainValue("pr-partition", u.PR, data); err != nil {
			return err
		}
	}
	for _, domain := range upgradeDomains() {
		for _, owner := range domainOwners(domain, domainOwner(domain, u.Repository, u.PR), u.Upstream) {
			path, err := u.domainPath(domain, owner)
			if err != nil {
				return err
			}
			data, ok := projected[path]
			if !ok {
				data, err = domainBytes(path)
				if err != nil {
					return err
				}
			}
			inherited := domain != "ci-exceptions" && owner != "" && owner == u.Upstream
			if _, err = projectionInput(domain, owner, data, projected == nil && !inherited); err != nil {
				if inherited {
					return fmt.Errorf("incompatible upstream settings require their own checkout: %w", err)
				}
				return fmt.Errorf("invalid %s store for layout %d: %w", domain, u.target, err)
			}
		}
	}
	return nil
}

func (u upgradeSession) translate(row value.Map, operations []any) (Admission, []any, error) {
	reads := upgradeDomains()
	if u.PR != "" {
		reads = append(reads, "pr-partition")
	}
	a, err := u.prepareBatchLocked(value.String(row["id"]), "Layout upgrade "+value.String(row["id"]), u.Repository, u.Upstream, u.PR, operations, reads, true)
	if err != nil {
		return Admission{}, nil, err
	}
	if err = u.checkBatchContext(a, u.Repository, u.Upstream, u.Checkout, u.PR, true); err != nil {
		return Admission{}, nil, err
	}
	steps, _, err := u.batchPaths(a.Scope, a.Batch, true)
	if err != nil {
		return Admission{}, nil, err
	}
	before := []any{}
	projected := map[string][]byte{}
	for i, step := range steps {
		raw, err := domainBytes(step.path)
		if err != nil {
			return Admission{}, nil, err
		}
		old, err := projectionInput(step.domain, step.scope, raw, true)
		if err != nil {
			return Admission{}, nil, err
		}
		before = append(before, value.Map{"value": old})
		next, err := projectSettings(value.Obj(operations[i]), step.scope, raw, true)
		if err != nil {
			return Admission{}, nil, err
		}
		projected[step.path] = next
	}
	if err = u.upgradeInventory(projected); err != nil {
		return Admission{}, nil, err
	}
	decisions, err := describeDecisions(a, before, true)
	return a, decisions, err
}

func (u upgradeSession) observed(candidate value.Map) (value.Map, error) {
	domain := value.String(candidate["domain"])
	scope := value.String(candidate["repository"])
	if domain == "preferences" {
		scope = u.Repository
	}
	path, err := u.domainPath(domain, scope)
	if err != nil {
		return nil, err
	}
	raw, err := domainBytes(path)
	if err != nil {
		return nil, err
	}
	saved, err := projectionInput(domain, scope, raw, true)
	if err != nil {
		return nil, err
	}
	var current any = logicalSettings(domain, saved)
	for _, key := range value.List(candidate["path"]) {
		next, ok := value.Obj(current)[value.String(key)]
		if !ok {
			return value.Map{"present": false}, nil
		}
		current = next
	}
	return value.Map{"present": true, "value": current}, nil
}

func (u upgradeSession) verifyLineage(row value.Map, e upgradeEvidence, decisions, lineage []any, unresolved bool) error {
	if lineage == nil || len(lineage) != len(e.Candidates) {
		return errors.New("lineage must cover every active decision")
	}
	targets := map[string]value.Map{}
	for _, raw := range decisions {
		d := value.Obj(raw)
		targets[value.String(d["id"])] = d
		delete(d, "origins")
	}
	remaining := map[string]value.Map{}
	for _, raw := range e.Candidates {
		d := value.Obj(raw)
		remaining[decisionKey(value.String(d["request"]), value.String(d["id"]))] = d
	}
	for _, raw := range lineage {
		edge := value.Obj(raw)
		request, decision := value.String(edge["request"]), value.String(edge["decision"])
		key := decisionKey(request, decision)
		candidate := remaining[key]
		disposition := value.String(edge["disposition"])
		ids := value.List(edge["targets"])
		if len(edge) != 5 || candidate == nil || !value.Text(edge["evidence"]) || !slices.Contains([]string{"preserved", "translated", "retired"}, disposition) || ids == nil || (disposition == "translated") != (len(ids) > 0) {
			return errors.New("invalid or duplicate upgrade lineage")
		}
		delete(remaining, key)
		owner := value.String(candidate["repository"])
		if owner != "" && owner != u.PR && sourceIdentity(owner) != sourceIdentity(domainOwner(value.String(candidate["domain"]), u.Repository, u.PR)) && disposition != "preserved" {
			return errors.New("inherited settings require their own upgrade")
		}
		seen := map[string]bool{}
		for _, v := range ids {
			id := value.String(v)
			target := targets[id]
			if target == nil || seen[id] {
				return errors.New("unknown or repeated translation target")
			}
			seen[id] = true
			if sourceIdentity(value.String(target["repository"])) != sourceIdentity(owner) {
				return errors.New("translation cannot change configuration ownership")
			}
			target["origins"] = append(value.List(target["origins"]), value.Map{"request": request, "decision": decision})
		}
		if unresolved || row["status"] == "applying" {
			continue
		}
		observed, err := u.observed(candidate)
		if err != nil {
			return err
		}
		clarified := len(value.List(row["clarifications"])) > 0
		for _, raw := range e.Sources {
			source := value.Obj(raw)
			if source["request"] == request && len(value.List(source["clarification_references"])) > 0 {
				clarified = true
			}
		}
		if !value.Equal(observed, candidate["after"]) && !clarified {
			return errors.New("recorded ask conflicts with current settings; clarification required")
		}
	}
	return nil
}

func upgradeFingerprint(row value.Map, e upgradeEvidence, a Admission, decisions []any) string {
	// Origins are attached only after structural lineage checks.
	changed := value.List(value.Clone(decisions))
	for _, raw := range changed {
		delete(value.Obj(raw), "origins")
	}
	return value.MustDigest([]any{row["id"], row["layout_revision"], row["context"], row["clarifications"], e, value.Clone(a), changed})
}

func (u upgradeSession) prepare(ctx context.Context, h configlayout.History, row, input value.Map) (value.Map, error) {
	var err error
	var a Admission
	var decisions []any
	if input["operations"] == "retained" {
		a, err = DecodeAdmission(row["go_admission"])
		if err != nil || a.Batch == nil {
			return nil, errors.New("missing retained upgrade operations")
		}
		decisions = value.List(value.Clone(row["decisions"]))
	} else {
		if row["status"] == "applying" {
			return nil, errors.New("partial upgrade requires original retained operations")
		}
		ops := value.List(input["operations"])
		if ops == nil {
			return nil, errors.New("upgrade requires an operations list")
		}
		a, decisions, err = u.translate(row, ops)
		if err != nil {
			return nil, err
		}
	}
	e, err := u.sources(ctx, h, a.Batch.Operations)
	if err != nil {
		return nil, err
	}
	binding := upgradeFingerprint(row, e, a, decisions)
	raw, submitted := input["assessment"]
	if !submitted {
		return value.Map{"status": "assessment_required", "fingerprint": binding, "candidates": e.Candidates, "decisions": decisions}, nil
	}
	assessment := value.Obj(raw)
	reviewed := value.List(assessment["reviewed"])
	unresolved := value.List(assessment["unresolved"])
	if len(assessment) != 5 || assessment["fingerprint"] != binding || !value.Text(assessment["summary"]) || reviewed == nil || len(reviewed) != len(e.Candidates) || !value.Equal(assessment["relations"], []any{}) || unresolved == nil {
		return nil, errors.New("expected a fresh upgrade assessment covering all active decisions")
	}
	for _, question := range unresolved {
		if !value.Text(question) {
			return nil, diagnostics.Bind(errors.New("unresolved upgrade conflicts require questions"), "admission_required")
		}
	}
	for _, raw := range e.Candidates {
		d := value.Obj(raw)
		key := decisionKey(value.String(d["request"]), value.String(d["id"]))
		if !slices.Contains(reviewed, any(key)) {
			return nil, errors.New("unreviewed upgrade decision")
		}
	}
	owner := value.Obj(row["upgrade"])
	lineage := value.List(input["lineage"])
	if row["status"] == "applying" && !value.Equal(lineage, owner["lineage"]) {
		return nil, errors.New("partial recovery must preserve original lineage")
	}
	if err = u.verifyLineage(row, e, decisions, lineage, len(unresolved) > 0); err != nil {
		return nil, err
	}
	owner["lineage"] = lineage
	row["assessment"], row["go_admission"], row["decisions"], row["operations"] = assessment, value.Clone(a), decisions, value.Clone(a.Batch.Operations)
	if row["status"] != "applying" {
		row["status"] = "prepared"
		if len(unresolved) > 0 {
			row["status"] = "clarification"
		}
	}
	if err = saveUpgrade(ctx, h.Directory, row, "prepare translation"); err != nil {
		return nil, err
	}
	return value.Map{"status": row["status"], "id": row["id"], "questions": unresolved}, nil
}

func (u upgradeSession) reusable(ctx context.Context, h configlayout.History, row value.Map) (Admission, error) {
	a, err := DecodeAdmission(row["go_admission"])
	if err != nil || a.Batch == nil {
		return Admission{}, diagnostics.Bind(errors.New("missing retained upgrade admission"), "admission_required")
	}
	e, err := u.sources(ctx, h, a.Batch.Operations)
	if err != nil {
		return Admission{}, err
	}
	assessment := value.Obj(row["assessment"])
	if value.List(assessment["unresolved"]) == nil || len(value.List(assessment["unresolved"])) > 0 || assessment["fingerprint"] != upgradeFingerprint(row, e, a, value.List(row["decisions"])) {
		return Admission{}, errors.New("configuration sources or assessment changed; reprepare upgrade")
	}
	steps, paths, err := u.batchPaths(a.Scope, a.Batch, true)
	if err != nil {
		return Admission{}, err
	}
	progress := value.Obj(row["progress"])
	completed := value.Int(progress["completed"])
	if completed < 0 || completed > len(steps) || len(a.Batch.Results) != len(steps) || a.Batch.Inputs == nil {
		return Admission{}, errors.New("invalid retained upgrade progress")
	}
	expected := value.Clone(a.Batch.Inputs).(value.Map)
	for i, step := range steps {
		if i < completed {
			expected[value.MustDigest(step.path)] = a.Batch.Results[i]
		}
	}
	for _, path := range paths {
		data, err := domainBytes(path)
		if err != nil {
			return Admission{}, err
		}
		uncertain := progress["intent"] == true && completed >= 0 && completed < len(steps) && steps[completed].path == path && domainRevision(data) == a.Batch.Results[completed]
		if !uncertain && expected[value.MustDigest(path)] != domainRevision(data) {
			return Admission{}, errors.New("upgrade inputs changed; inspect retained operations")
		}
	}
	return a, nil
}

func (u upgradeSession) apply(ctx context.Context, h configlayout.History, row value.Map, replace func(string, []byte) error) (value.Map, error) {
	if row["status"] != "prepared" && row["status"] != "applying" {
		return nil, errors.New("upgrade requires completed assessment")
	}
	a, err := u.reusable(ctx, h, row)
	if err != nil {
		return nil, err
	}
	row["status"] = "applying"
	if err = saveUpgrade(ctx, h.Directory, row, "start application"); err != nil {
		return nil, err
	}
	journal := filepath.Join(h.Directory, "upgrade-journals", value.String(row["id"])+".json")
	receipt, err := u.applyBatch(ctx, a, journal, nil, replace, func(state value.Map) error {
		row["progress"] = value.Map{"completed": state["completed"], "intent": state["intent"]}
		return saveUpgrade(ctx, h.Directory, row, "checkpoint application")
	})
	if err != nil {
		return nil, err
	}
	if err = u.upgradeInventory(map[string][]byte{}); err != nil {
		return nil, err
	}
	row["status"], row["receipt"] = "applied", receipt
	if err = saveUpgrade(ctx, h.Directory, row, "complete upgrade"); err != nil {
		return nil, err
	}
	return value.Map{"id": row["id"], "status": "applied", "receipt": receipt}, nil
}
