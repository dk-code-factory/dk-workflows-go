package config

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type ConfigurationReview struct {
	Repository  string `json:"repository"`
	Upstream    string `json:"upstream"`
	Fingerprint string `json:"fingerprint"`
	Reviewed    []any  `json:"reviewed"`
	Relations   []any  `json:"relations"`
	Summary     string `json:"summary"`
}

func logicalSettings(domain string, v any) value.Map {
	if v == nil {
		return value.Map{}
	}
	switch domain {
	case "preferences":
		return preferenceRecords(v)
	case "completion":
		return value.Map{"prompt": v}
	case "pr-partition":
		policy := value.Merge(partitionPolicy(value.Obj(v)), value.Map{})
		for _, entry := range value.List(value.Obj(v)["declines"]) {
			policy["decline-"+value.String(value.Obj(entry)["id"])] = entry
		}
		return policy
	case "ci-exceptions":
		entries := value.Map{}
		for _, raw := range value.List(value.Obj(v)["entries"]) {
			entries[value.String(value.Obj(raw)["id"])] = raw
		}
		return entries
	case "pr-size":
		return value.Obj(value.Obj(v)["pr_size"])
	}
	if m := value.Obj(v); m != nil {
		return m
	}
	return value.Map{"$value": v}
}

func admissionDecisions(a Admission, before []any) ([]any, error) {
	return describeDecisions(a, before, false)
}
func describeDecisions(a Admission, before []any, includeOperation bool) ([]any, error) {
	decisions := []any{}
	var add func(int, string, string, []any, any, bool, any, bool)
	add = func(index int, domain, owner string, path []any, left any, had bool, right any, has bool) {
		if had == has && value.Equal(left, right) {
			return
		}
		if domain != "preferences" && (left == nil || value.Obj(left) != nil) && (right == nil || value.Obj(right) != nil) && len(value.Obj(left))+len(value.Obj(right)) > 0 {
			for _, item := range workflowChanges(value.Obj(left), value.Obj(right), path) {
				change := value.Obj(item)
				old, exists := change["before"]
				next, present := change["after"]
				add(index, domain, owner, value.List(change["path"]), old, exists, next, present)
			}
			return
		}
		after := value.Map{"present": has}
		if has {
			after["value"] = right
		}
		d := value.Map{"id": "d-" + value.MustDigest([]any{index, path})[:16], "domain": domain, "repository": owner, "path": path, "after": after}
		if domain == "preferences" {
			d["scope"] = "repo"
			if owner == "" {
				d["scope"] = "user"
			}
		}
		if includeOperation {
			d["operation"] = index
		}
		decisions = append(decisions, d)
	}
	if a.Batch == nil {
		for _, raw := range before {
			row := value.Obj(raw)
			path := value.List(row["path"])
			if len(path) == 0 {
				return nil, errors.New("invalid configuration preimage")
			}
			var next any = a.Patch
			has := false
			for _, key := range path {
				next, has = value.Obj(next)[value.String(key)]
			}
			domain := "workflow"
			if a.Domain == "instruction-sources" {
				domain = a.Domain
			}
			add(0, domain, a.Scope, path, row["value"], row["present"] == true, next, has)
		}
		return decisions, nil
	}
	if len(before) != len(a.Batch.Operations) {
		return nil, errors.New("missing batch preimages")
	}
	for i, op := range a.Batch.Operations {
		owner := ""
		if op["scope"] == "repo" {
			owner = domainOwner(value.String(op["domain"]), a.Scope, a.Batch.PR)
		}
		domain := value.String(op["domain"])
		if domain == "pr-partition" {
			owner = a.Batch.PR
		}
		if skillDomainEdit(domain) || domain == "workflow" && op["action"] == "set" {
			changes := value.List(op["changes"])
			if skillDomainEdit(domain) {
				domain = "workflow"
				changes = value.List(value.Obj(before[i])["changes"])
				if changes == nil {
					var err error
					changes, err = skillChanges(op, value.Obj(value.Obj(before[i])["value"]))
					if err != nil {
						return nil, err
					}
				}
			}
			for _, raw := range changes {
				change := value.Obj(raw)
				left, had := change["before"]
				right, has := change["after"]
				add(i, domain, owner, value.List(change["path"]), left, had, right, has)
			}
			continue
		}
		old := value.Obj(before[i])["value"]
		if domain == "preferences" {
			changes := value.List(value.Obj(before[i])["changes"])
			if changes == nil {
				var err error
				changes, err = preferenceChanges(op, a.Scope, old)
				if err != nil {
					return nil, err
				}
			}
			for _, raw := range changes {
				change := value.Obj(raw)
				left, had := change["before"]
				right, has := change["after"]
				record := right
				if !has {
					record = left
				}
				owner := sourceIdentity(value.String(value.Obj(value.Obj(record)["owner"])["repository"]))
				add(i, domain, owner, []any{change["id"]}, left, had, right, has)
			}
			continue
		}
		var next any
		if domain == "instruction-sources" || domain == "pr-partition" || domain == "pr-size" || domain == "ci-exceptions" {
			var data []byte
			if old != nil {
				data, _ = value.Canonical(old)
			}
			raw, err := projectDomain(op, owner, data)
			if err != nil {
				return nil, err
			}
			next, err = domainValue(domain, owner, raw)
			if err != nil {
				return nil, err
			}
		} else if op["action"] == "set" {
			next = op["value"]
		}
		add(i, domain, owner, nil, logicalSettings(domain, old), true, logicalSettings(domain, next), true)
	}
	return decisions, nil
}

func (l Loader) reviewContext(a Admission, repo, upstream string) (value.Map, error) {
	pr := ""
	if a.Batch != nil {
		pr = a.Batch.PR
	}
	candidates, err := l.readConfigurationCandidates(repo, upstream, pr, nil)
	if err != nil {
		return nil, err
	}
	var before []any
	if a.Batch == nil {
		path, err := l.ScopePath(a.Scope)
		if err != nil {
			return nil, err
		}
		raw, err := rawScope(path)
		if err != nil {
			return nil, err
		}
		if value.MustDigest(raw) != a.Expected {
			return nil, errors.New("configuration changed before conflict review")
		}
		before = a.preimages(raw)
	} else {
		steps, _, err := l.batchPaths(a.Scope, a.Batch, false)
		if err != nil {
			return nil, err
		}
		for _, step := range steps {
			raw, err := domainBytes(step.path)
			if err != nil {
				return nil, err
			}
			if domainRevision(raw) != a.Batch.Inputs[value.MustDigest(step.path)] {
				return nil, errors.New("configuration batch changed before conflict review")
			}
			old, err := domainValue(step.domain, step.scope, raw)
			if err != nil {
				return nil, err
			}
			before = append(before, value.Map{"value": old})
		}
	}
	decisions, err := admissionDecisions(a, value.List(value.Clone(before)))
	if err != nil {
		return nil, err
	}
	a.Review = nil
	return value.Map{"fingerprint": value.MustDigest([]any{value.Clone(a), repo, upstream, candidates, decisions}), "candidates": candidates, "decisions": decisions}, nil
}

func (l Loader) ReviewContext(a Admission, repo, upstream string) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, a.Batch.receiptScopes(repo)...)
	if err != nil {
		return nil, err
	}
	defer release()
	return l.reviewContext(a, repo, upstream)
}

func (r ConfigurationReview) Validate(preview value.Map) error {
	if r.Fingerprint != preview["fingerprint"] || !value.Text(r.Summary) || r.Reviewed == nil || r.Relations == nil {
		return errors.New("missing or stale configuration assessment")
	}
	earlier := map[string]value.Map{}
	for _, raw := range value.List(preview["candidates"]) {
		d := value.Obj(raw)
		earlier[decisionKey(value.String(d["request"]), value.String(d["id"]))] = d
	}
	reviewed := map[string]bool{}
	for _, v := range r.Reviewed {
		key := value.String(v)
		if earlier[key] == nil || reviewed[key] {
			return errors.New("unknown or repeated earlier decision")
		}
		reviewed[key] = true
	}
	if len(reviewed) != len(earlier) {
		return errors.New("review every earlier configuration decision")
	}
	current := map[string]value.Map{}
	for _, item := range value.List(preview["decisions"]) {
		d := value.Obj(item)
		current[value.String(d["id"])] = d
	}
	relations := map[string]value.Map{}
	for _, item := range r.Relations {
		rel := value.Obj(item)
		key := decisionKey(value.String(rel["request"]), value.String(rel["decision"]))
		old, next := earlier[key], current[value.String(rel["new_decision"])]
		choice := value.String(rel["choice"])
		if len(rel) != 5 || old == nil || next == nil || relations[key] != nil || !value.Text(rel["evidence"]) || !slices.Contains([]string{"replace", "narrow", "exception", "preserve"}, choice) {
			return errors.New("invalid configuration decision relation")
		}
		same := sourceIdentity(value.String(old["repository"])) == sourceIdentity(value.String(next["repository"]))
		if (choice == "replace" || choice == "narrow") && !same {
			return errors.New("a scoped exception cannot supersede another scope")
		}
		if choice == "exception" && same {
			return errors.New("exception requires a different settings scope")
		}
		relations[key] = rel
	}
	for key, old := range earlier {
		for _, next := range current {
			if old["domain"] != next["domain"] || !value.Equal(old["path"], next["path"]) || value.Equal(old["after"], next["after"]) {
				continue
			}
			rel := relations[key]
			if rel == nil {
				return errors.New("changed earlier setting requires explicit conflict resolution")
			}
			same := sourceIdentity(value.String(old["repository"])) == sourceIdentity(value.String(next["repository"]))
			if same && (rel["choice"] == "preserve" || rel["new_decision"] != next["id"]) {
				return errors.New("conflicting operation cannot preserve earlier setting")
			}
		}
	}
	return nil
}

func (l Loader) verifyReview(a Admission) error {
	if a.Review == nil {
		return nil
	}
	r := a.Review
	if a.Domain != "settings" || a.Scope != "" && sourceIdentity(a.Scope) != sourceIdentity(r.Repository) {
		return errors.New("invalid configuration review scope")
	}
	preview, err := l.reviewContext(a, r.Repository, r.Upstream)
	if err != nil {
		return err
	}
	return r.Validate(preview)
}
