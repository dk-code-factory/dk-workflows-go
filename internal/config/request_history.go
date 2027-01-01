package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type RequestFilter struct {
	Repository, Domain, Status string
	Limit                      int
}

func admissionRecord(path string) (value.Map, error) {
	row, err := storage.Read(path)
	if err != nil {
		return nil, err
	}
	a, err := DecodeAdmission(row["request"])
	if err != nil || !admissionID.MatchString(a.ID) || filepath.Base(path) != a.ID+".json" || !value.Equal(row["version"], 1) || value.List(row["preimages"]) == nil {
		return nil, errors.New("invalid configuration admission history")
	}
	digest := value.MustDigest(row["request"])
	status := "applying"
	context := value.Map{"repository": a.Scope}
	var ops any
	progress := value.Map{}
	if a.Batch != nil {
		proof := row["digest"]
		delete(row, "digest")
		count := value.Int(row["completed"])
		if _, ok := row["intent"].(bool); !ok || proof != value.MustDigest(row) || row["binding"] != digest || !value.Equal(count, row["completed"]) || count < 0 || count > len(a.Batch.Operations) || len(value.List(row["preimages"])) != len(a.Batch.Operations) {
			return nil, errors.New("invalid configuration batch evidence")
		}
		if count == len(a.Batch.Operations) {
			status = "applied"
		}
		ops = value.Clone(a.Batch.Operations)
		context["pr"], context["upstream"] = a.Batch.PR, a.Batch.Upstream
		progress = value.Map{"completed": count, "intent": row["intent"]}
	} else {
		proof := row["intent_digest"]
		delete(row, "intent_digest")
		if len(row) != 7 || row["previous"] != a.Expected || !validationDigest.MatchString(value.String(row["current"])) || proof != value.MustDigest(row) || row["request_digest"] != digest {
			return nil, errors.New("invalid configuration admission evidence")
		}
		receipt, err := storage.Read(strings.TrimSuffix(path, ".json") + ".receipt.json")
		if err == nil {
			if len(receipt) != 3 || !value.Equal(receipt["version"], 1) || receipt["intent_digest"] != proof || receipt["current"] != row["current"] {
				return nil, errors.New("configuration receipt differs from intent")
			}
			status = "applied"
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		scope := "repo"
		if a.Scope == "" {
			scope = "user"
		}
		op := value.Map{"domain": a.Domain, "scope": scope, "action": "set", "value": a.Patch}
		if a.Reset != nil {
			op = value.Map{"domain": "skill", "scope": scope, "action": "reset", "reset": a.Reset}
			if a.Reset.Target == "behavior" {
				op["domain"] = "behavior"
			}
		} else if a.Domain == "settings" && a.Patch["skill_defaults"] != nil {
			op["domain"] = "skill"
			for _, item := range value.Obj(a.Patch["skill_defaults"]) {
				if value.Obj(item)["behavior"] != nil {
					op["domain"] = "behavior"
				}
			}
		}
		ops = []any{op}
		progress = value.Map{"previous": row["previous"], "current": row["current"]}
	}
	decisions, err := admissionDecisions(a, value.List(row["preimages"]))
	if err != nil {
		return nil, err
	}
	return value.Map{"id": a.ID, "status": status, "reference": path, "context": context, "ask": a.Request, "operations": ops, "progress": progress, "assessment": a.Review, "decisions": decisions}, nil
}

// requestRecords follows private Git history, then stable filenames for
// unversioned records. File modification times never establish decision order.
func (l Loader) requestRecords(ctx context.Context) ([]value.Map, error) {
	var records []value.Map
	err := configlayout.Upgrade(ctx, l.Locations, configlayout.Revision, false, func(h configlayout.History) error {
		byName := map[string]value.Map{}
		for id, row := range h.Records {
			if _, ok := row["go_upgrade"]; ok {
				if err := configlayout.VerifyUpgrade(row); err != nil {
					return err
				}
			}
			if raw, ok := row["operations"]; ok && raw != nil {
				if value.List(raw) == nil {
					return errors.New("invalid historical operations")
				}
				for _, op := range value.List(raw) {
					if !value.Text(value.Obj(op)["domain"]) {
						return errors.New("invalid historical operation domain")
					}
				}
			}
			name := id + ".json"
			row["reference"] = filepath.Join(h.Directory, name)
			byName[name] = row
		}
		if err := walkAdmissions(h.Directory, func(path string) error {
			record, err := admissionRecord(path)
			if err != nil {
				return err
			}
			byName[strings.TrimPrefix(path, h.Directory+string(os.PathSeparator))] = record
			return nil
		}); err != nil {
			return err
		}
		if info, err := os.Lstat(filepath.Join(h.Directory, ".git")); err == nil && len(h.Records) > 0 {
			if !info.IsDir() {
				return errors.New("invalid private configuration history Git directory")
			}
			log, err := configlayout.PrivateGit(ctx, h.Directory, "log", "--format=", "--name-only", "--")
			if err != nil {
				return err
			}
			for _, name := range strings.Split(log, "\n") {
				if row, ok := byName[name]; ok {
					records = append(records, row)
					delete(byName, name)
				}
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		names := []string{}
		for name := range byName {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			records = append(records, byName[name])
		}
		return nil
	})
	return records, err
}

func requestStatus(row value.Map) value.Map {
	return value.Map{"id": row["id"], "status": row["status"], "reference": row["reference"]}
}

func (l Loader) RequestHistory(ctx context.Context, f RequestFilter) (value.Map, error) {
	if f.Limit < 1 || f.Limit > 100 {
		return nil, errors.New("history limit must be 1..100")
	}
	rows, err := l.requestRecords(ctx)
	if err != nil {
		return nil, err
	}
	selected := []any{}
	for _, row := range rows {
		if f.Status != "" && row["status"] != f.Status {
			continue
		}
		repo := f.Repository == "" || sourceIdentity(f.Repository) == sourceIdentity(value.String(value.Obj(row["context"])["repository"]))
		domain := f.Domain == ""
		for _, raw := range value.List(row["operations"]) {
			op := value.Obj(raw)
			repo = repo || op["scope"] == "user" || op["scope"] == "catalog"
			domain = domain || op["domain"] == f.Domain
		}
		if repo && domain {
			if len(selected) == f.Limit {
				return value.Map{"requests": selected, "more": true}, nil
			}
			selected = append(selected, requestStatus(row))
		}
	}
	return value.Map{"requests": selected, "more": false}, nil
}

func (l Loader) RequestSection(ctx context.Context, id, section string) (value.Map, error) {
	rows, err := l.requestRecords(ctx)
	if err != nil {
		return nil, err
	}
	var selected value.Map
	for _, row := range rows {
		if row["id"] == id {
			if selected != nil {
				return nil, errors.New("ambiguous configuration request ID")
			}
			selected = row
		}
	}
	if selected == nil {
		return nil, errors.New("configuration request not found")
	}
	switch section {
	case "status":
		return requestStatus(selected), nil
	case "ask":
		return value.Map{"id": id, "ask": selected["ask"], "clarifications": selected["clarifications"]}, nil
	case "operations", "context", "progress", "decisions", "assessment":
		return value.Map{"id": id, section: selected[section]}, nil
	default:
		return nil, errors.New("unknown request section, use scoped upgrade commands for sources or ownership")
	}
}
