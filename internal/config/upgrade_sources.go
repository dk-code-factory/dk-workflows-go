package config

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type upgradeEvidence struct {
	Candidates   []any  `json:"candidates"`
	Sources      []any  `json:"sources"`
	Stores       []any  `json:"stores"`
	Dependencies string `json:"dependencies"`
}

func (u upgradeSession) dependencies(ctx context.Context, operations []value.Map) (string, error) {
	path, err := u.admissionPath(u.Repository, "instruction-sources")
	if err != nil {
		return "", err
	}
	policy := SourcePolicy{Mode: "all"}
	var raw value.Map
	for _, op := range operations {
		if op["domain"] == "instruction-sources" {
			data, projectErr := projectDomain(op, u.Repository, nil)
			if projectErr != nil {
				return "", projectErr
			}
			raw, err = value.Object(data)
			break
		}
	}
	if raw == nil && err == nil {
		raw, err = storage.Read(path)
	}
	if err == nil {
		policy, err = decodeSourcePolicy(u.Repository, raw)
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	inputs, err := guidanceInputs(ctx, u.Checkout, policy)
	if err != nil {
		return "", err
	}
	inputs["layout"], inputs["policy"] = u.target, raw
	err = fs.WalkDir(workflows.Assets, "upstream", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(name, ".json") && !strings.Contains(name, "/prompts/") {
			return nil
		}
		b, err := workflows.Assets.ReadFile(name)
		if err != nil {
			return err
		}
		inputs[name] = value.Hash(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return value.MustDigest(inputs), nil
}

func (u upgradeSession) sources(ctx context.Context, h configlayout.History, operations []value.Map) (upgradeEvidence, error) {
	var evidence upgradeEvidence
	records := map[string]value.Map{}
	for id, row := range h.Records {
		records[id] = row
	}
	candidates, err := u.readConfigurationCandidates(u.Repository, u.Upstream, u.PR, records)
	if err != nil {
		return evidence, err
	}
	evidence.Candidates = candidates
	evidence.Dependencies, err = u.dependencies(ctx, operations)
	if err != nil {
		return evidence, err
	}
	for _, domain := range upgradeDomains() {
		for _, scope := range domainOwners(domain, domainOwner(domain, u.Repository, u.PR), "") {
			path, err := u.domainPath(domain, scope)
			if err != nil {
				return evidence, err
			}
			if err = storage.Outside(path, u.Checkout); err != nil {
				return evidence, err
			}
			name := "user"
			if scope != "" {
				name = "repo"
			}
			if domain == "preferences" {
				name = "catalog"
			}
			evidence.Stores = append(evidence.Stores, value.Map{"domain": domain, "scope": name, "path": path})
		}
	}
	if u.PR != "" {
		path, err := u.domainPath("pr-partition", u.PR)
		if err != nil {
			return evidence, err
		}
		if err = storage.Outside(path, u.Checkout); err != nil {
			return evidence, err
		}
		evidence.Stores = append(evidence.Stores, value.Map{"domain": "pr-partition", "scope": "pr", "path": path})
	}
	// Traverse original decisions, including those masked by later translations.
	// Return references and fingerprints instead of copying historical asks.
	relevant := map[string]map[string]bool{}
	active := map[string]bool{}
	pending := slices.Clone(candidates)
	for _, raw := range candidates {
		d := value.Obj(raw)
		active[decisionKey(value.String(d["request"]), value.String(d["id"]))] = true
	}
	for len(pending) > 0 {
		d := value.Obj(pending[0])
		pending = pending[1:]
		id, key := value.String(d["request"]), value.String(d["id"])
		if relevant[id][key] {
			continue
		}
		row := records[id]
		if row["status"] != "applied" {
			return evidence, errors.New("restore original configuration request " + id)
		}
		var decision value.Map
		for _, raw := range value.List(row["decisions"]) {
			if value.Obj(raw)["id"] == key {
				decision = value.Obj(raw)
				break
			}
		}
		if decision == nil {
			return evidence, errors.New("missing original configuration decision " + key)
		}
		if relevant[id] == nil {
			relevant[id] = map[string]bool{}
		}
		relevant[id][key] = true
		origins := slices.Clone(value.List(decision["origins"]))
		for _, raw := range value.List(value.Obj(row["upgrade"])["lineage"]) {
			edge := value.Obj(raw)
			if slices.Contains(value.List(edge["targets"]), any(key)) {
				origins = append(origins, edge)
			}
		}
		for _, raw := range origins {
			edge := value.Obj(raw)
			pending = append(pending, value.Map{"request": edge["request"], "id": edge["decision"]})
		}
	}
	ids := []string{}
	for id := range relevant {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	evidence.Sources = []any{}
	for _, id := range ids {
		row := records[id]
		path := filepath.Join(h.Directory, id+".json")
		if strings.HasPrefix(id, "go-") {
			path = value.String(row["reference"])
		}
		current, historical, masks := []any{}, []any{}, []any{}
		for _, raw := range value.List(row["decisions"]) {
			key := value.String(value.Obj(raw)["id"])
			switch {
			case active[decisionKey(id, key)]:
				current = append(current, key)
			case relevant[id][key]:
				historical = append(historical, key)
			default:
				masks = append(masks, key)
			}
		}
		answers := []string{}
		for answer, record := range records {
			if record["status"] != "applied" || len(value.List(record["clarifications"])) == 0 {
				continue
			}
			applies := answer == id
			for _, raw := range value.List(value.Obj(record["upgrade"])["lineage"]) {
				edge := value.Obj(raw)
				if edge["request"] == id && relevant[id][value.String(edge["decision"])] {
					applies = true
				}
			}
			if applies {
				answers = append(answers, answer)
			}
		}
		slices.Sort(answers)
		refs := []any{}
		for _, answer := range answers {
			refs = append(refs, value.Map{"request": answer, "section": "ask", "digest": value.MustDigest(records[answer]["clarifications"])})
		}
		evidence.Sources = append(evidence.Sources, value.Map{"request": id, "reference": path, "digest": value.MustDigest(row), "active": current, "historical": historical, "masks": masks, "clarification_references": refs})
	}
	return evidence, nil
}

// checkFingerprint identifies the source inventory before reservation.
// The subsequent assessment independently binds the proposed operations.
func (u upgradeSession) checkFingerprint(ctx context.Context, h configlayout.History, scopes []string, identity string) (string, error) {
	evidence, err := u.sources(ctx, h, nil)
	if err != nil {
		return "", err
	}
	revisions := value.Map{}
	capture := func(path string) error {
		if err := storage.Outside(path, u.Checkout); err != nil {
			return err
		}
		raw, err := domainBytes(path)
		if err != nil {
			return err
		}
		revisions[path] = domainRevision(raw)
		return nil
	}
	for _, row := range evidence.Stores {
		if err = capture(value.String(value.Obj(row)["path"])); err != nil {
			return "", err
		}
	}
	if u.Upstream != "" && u.Upstream != u.Repository {
		for _, domain := range settingsDomains {
			if domain == "ci-exceptions" {
				continue
			}
			path, err := u.domainPath(domain, u.Upstream)
			if err != nil {
				return "", err
			}
			if err = capture(path); err != nil {
				return "", err
			}
		}
	}
	return value.MustDigest(value.Map{"target": u.target, "context": u.contextValue(), "checkout": identity, "scopes": scopes, "sources": evidence.Sources, "decisions": evidence.Candidates, "inputs": revisions, "dependencies": evidence.Dependencies}), nil
}
