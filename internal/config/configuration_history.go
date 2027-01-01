package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// A user decision can apply in many checkouts. Repository exceptions never
// supersede a user decision or retire its unrelated sibling fields.
type configurationHistory struct {
	loader                   Loader
	repository, upstream, pr string
	active                   map[string]value.Map
	retired                  map[string]bool
	sources                  map[string]value.Map
}

func (h configurationHistory) eligible(owner string) bool {
	return owner == "" || sourceIdentity(owner) == sourceIdentity(h.repository) || sourceIdentity(owner) == sourceIdentity(h.upstream)
}
func decisionKey(request, id string) string { return request + "/" + id }

func (h configurationHistory) add(request, domain, owner, summary string, d value.Map) error {
	if domain == "pr-partition" {
		if h.pr == "" || owner != h.pr {
			return nil
		}
	} else if domain == "preferences" && owner != "" && sourceIdentity(owner) != sourceIdentity(h.repository) {
		return nil
	} else if domain == "instruction-sources" && sourceIdentity(owner) != sourceIdentity(h.repository) {
		return nil
	} else if !h.eligible(owner) || domain == "ci-exceptions" && owner != "" && sourceIdentity(owner) != sourceIdentity(domainOwner(domain, h.repository, h.pr)) {
		return nil
	}
	if !value.Text(d["id"]) || value.List(d["path"]) == nil || value.Obj(d["after"]) == nil {
		return errors.New("invalid retained configuration decision")
	}
	scope := "repo"
	if domain == "pr-partition" {
		scope = "pr"
	}
	if owner == "" {
		scope = "user"
	}
	key := decisionKey(request, value.String(d["id"]))
	if h.active[key] != nil {
		return errors.New("ambiguous configuration decision identity")
	}
	h.active[key] = value.Map{"request": request, "id": d["id"], "scope": scope, "repository": owner, "domain": domain, "path": d["path"], "after": d["after"], "summary": summary}
	return nil
}

func (h configurationHistory) retire(relations []any) {
	for _, raw := range relations {
		r := value.Obj(raw)
		if r["choice"] == "replace" || r["choice"] == "narrow" {
			h.retired[decisionKey(value.String(r["request"]), value.String(r["decision"]))] = true
		}
	}
}

func (h configurationHistory) upstreamRecord(row value.Map) error {
	if row["status"] != "applied" {
		return nil
	}
	assessment := value.Obj(row["assessment"])
	h.retire(value.List(assessment["relations"]))
	for _, raw := range value.List(value.Obj(row["upgrade"])["lineage"]) {
		r := value.Obj(raw)
		if r["disposition"] != "preserved" {
			h.retired[decisionKey(value.String(r["request"]), value.String(r["decision"]))] = true
		}
	}
	ops := value.List(row["operations"])
	for _, raw := range value.List(row["decisions"]) {
		d := value.Obj(raw)
		index := value.Int(d["operation"])
		if !value.Equal(index, d["operation"]) || index < 0 || index >= len(ops) {
			return errors.New("invalid historical operation reference")
		}
		op := value.Obj(ops[index])
		domain := value.String(op["domain"])
		if domain == "skill" || domain == "behavior" {
			domain = "workflow"
		}
		if domain != "preferences" && domain != "pr-partition" && domain != "instruction-sources" && !slices.Contains(settingsDomains, domain) {
			continue
		}
		scope := value.String(d["scope"])
		if scope == "" {
			scope = value.String(op["scope"])
		}
		owner := ""
		if domain == "pr-partition" {
			owner = value.String(value.Obj(row["context"])["pr"])
		} else if scope == "repo" {
			if row["go_upgrade"] == nil && domain != "workflow" && slices.Contains(settingsDomains, domain) {
				var err error
				owner, err = h.receiptOwner(row, d, domain, index)
				if err != nil {
					return err
				}
				if owner == "" {
					continue
				}
			} else {
				owner = value.String(d["repository"])
				if owner == "" {
					context := value.Obj(row["context"])
					owner = domainOwner(domain, value.String(context["repository"]), value.String(context["pr"]))
				}
				if owner == "" {
					return errors.New("missing repository decision owner")
				}
			}
		} else if scope != "user" {
			return errors.New("unsupported configuration decision scope")
		}
		summary := value.String(assessment["summary"])
		if !h.eligible(value.String(value.Obj(row["context"])["repository"])) {
			summary = ""
		}
		if err := h.add(value.String(row["id"]), domain, owner, summary, d); err != nil {
			return err
		}
	}
	return nil
}

func (h configurationHistory) goRecord(path string) error {
	row, err := storage.Read(path)
	if err != nil {
		return err
	}
	a, err := DecodeAdmission(row["request"])
	if err != nil {
		return err
	}
	if filepath.Base(path) != a.ID+".json" {
		return errors.New("configuration history identity changed")
	}
	if a.Domain != "settings" && a.Domain != "instruction-sources" {
		return nil
	}
	if a.Batch != nil {
		digest := row["digest"]
		delete(row, "digest")
		if digest != value.MustDigest(row) || row["binding"] != value.MustDigest(row["request"]) {
			return errors.New("damaged configuration batch history")
		}
		if !value.Equal(row["completed"], len(a.Batch.Operations)) {
			return nil
		}
	} else {
		receipt, err := storage.Read(strings.TrimSuffix(path, ".json") + ".receipt.json")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		digest := row["intent_digest"]
		delete(row, "intent_digest")
		if !value.Equal(row["version"], 1) || !value.Equal(receipt["version"], 1) || len(receipt) != 3 || digest != value.MustDigest(row) || receipt["intent_digest"] != digest || receipt["current"] != row["current"] || row["request_digest"] != value.MustDigest(row["request"]) {
			return errors.New("damaged configuration decision receipt")
		}
	}
	key := "go-" + value.MustDigest(row["request"])
	if a.Review != nil {
		h.retire(a.Review.Relations)
	}
	decisions, err := admissionDecisions(a, value.List(row["preimages"]))
	if err != nil {
		return err
	}
	if h.sources != nil {
		h.sources[key] = value.Map{"id": key, "reference": path, "status": "applied", "decisions": decisions, "source_digest": value.MustDigest(row)}
	}
	for _, raw := range decisions {
		d := value.Obj(raw)
		summary := a.Request
		if !h.eligible(a.Scope) {
			summary = ""
		}
		if err = h.add(key, value.String(d["domain"]), value.String(d["repository"]), summary, d); err != nil {
			return err
		}
	}
	return nil
}

// The caller holds the configuration-history lock. Read both shared upstream
// requests and Go admissions. Never infer chronology from file timestamps.
func (l Loader) readConfigurationCandidates(repository, upstream, pr string, sources map[string]value.Map) ([]any, error) {
	root, err := l.Locations.Path("tasks")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "configuration-history")
	h := configurationHistory{l, repository, upstream, pr, map[string]value.Map{}, map[string]bool{}, sources}
	records, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, record := range records {
		if !strings.HasPrefix(record.Name(), "cfg-") || !strings.HasSuffix(record.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, record.Name())
		row, err := storage.Read(path)
		if err != nil {
			return nil, err
		}
		if err = h.upstreamRecord(row); err != nil {
			return nil, err
		}
	}
	if err := walkAdmissions(dir, h.goRecord); err != nil {
		return nil, err
	}
	keys := []string{}
	for key := range h.active {
		if !h.retired[key] {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	active := []any{}
	for _, key := range keys {
		active = append(active, h.active[key])
	}
	return active, nil
}

func walkAdmissions(dir string, visit func(string) error) error {
	admissions := filepath.Join(dir, "admissions")
	dirs, err := os.ReadDir(admissions)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, folder := range dirs {
		if !validationDigest.MatchString(folder.Name()) {
			continue
		}
		if !folder.IsDir() {
			return errors.New("invalid admission history directory")
		}
		path := filepath.Join(admissions, folder.Name())
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".receipt.json") {
				continue
			}
			if !entry.Type().IsRegular() {
				return errors.New("invalid admission history file")
			}
			if err = visit(filepath.Join(path, name)); err != nil {
				return fmt.Errorf("read configuration history %s: %w", name, err)
			}
		}
	}
	return nil
}
