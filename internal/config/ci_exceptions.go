package config

import (
	"errors"
	"path"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CI exception IDs match shared/ci_exceptions.py. Changing a reason updates
// the same matcher. Optional fields participate as explicit JSON nulls.
func exceptionEntry(fields value.Map) (value.Map, error) {
	if len(fields) != 6 {
		return nil, errors.New("expected six CI exception fields")
	}
	matcher := value.Map{}
	for _, key := range []string{"kind", "workflow", "job", "test", "signature", "reason"} {
		field, ok := fields[key]
		if !ok || field != nil && !value.Text(field) {
			return nil, errors.New("invalid CI exception field " + key)
		}
		if key != "reason" {
			matcher[key] = field
		}
	}
	workflow := value.String(fields["workflow"])
	name := path.Base(workflow)
	ext := path.Ext(name)
	if workflow != ".github/workflows/"+name || (ext != ".yml" && ext != ".yaml") || name == ext || fields["reason"] == nil {
		return nil, errors.New("exact workflow path and reason required")
	}
	switch fields["kind"] {
	case "test":
		if fields["job"] == nil || fields["test"] == nil {
			return nil, errors.New("test exception requires job and test")
		}
	case "pipeline":
		if fields["test"] != nil || fields["signature"] != nil {
			return nil, errors.New("pipeline exception cannot specify a test or signature")
		}
	default:
		return nil, errors.New("unknown CI exception kind")
	}
	return value.Merge(fields, value.Map{"id": "ci-" + value.MustDigest(matcher)[:16]}), nil
}

func validateExceptions(saved value.Map, scope string) error {
	entries := value.List(saved["entries"])
	if len(saved) != 3 || !value.Equal(saved["schema_version"], 1) || saved["identity"] != domainIdentity(scope) || entries == nil {
		return errors.New("invalid CI exceptions store")
	}
	seen := map[string]bool{}
	for _, raw := range entries {
		fields := value.Merge(value.Obj(raw), value.Map{})
		id := value.String(fields["id"])
		delete(fields, "id")
		expected, err := exceptionEntry(fields)
		if err != nil || !value.Equal(raw, expected) || seen[id] {
			return errors.New("invalid or duplicate CI exception")
		}
		seen[id] = true
	}
	return nil
}

func projectExceptions(op value.Map, scope string, raw []byte) ([]byte, error) {
	for key := range op {
		if key != "scope" && key != "action" && key != "domain" && !(op["action"] == "add" && key == "value") && !(op["action"] == "remove" && key == "id") {
			return nil, errors.New("unexpected CI exception field " + key)
		}
	}
	previous, err := domainValue("ci-exceptions", scope, raw)
	if err != nil {
		return nil, err
	}
	id := value.String(op["id"])
	var added value.Map
	switch op["action"] {
	case "reset":
		return nil, nil
	case "add":
		added, err = exceptionEntry(value.Obj(op["value"]))
		if err != nil {
			return nil, err
		}
		id = value.String(added["id"])
	case "remove":
		if !strings.HasPrefix(id, "ci-") {
			return nil, errors.New("CI exception removal requires an ID")
		}
	default:
		return nil, errors.New("unknown CI exception action")
	}
	entries := []any{}
	old := value.List(value.Obj(previous)["entries"])
	for _, raw := range old {
		if value.Obj(raw)["id"] != id {
			entries = append(entries, raw)
		}
	}
	if added != nil {
		entries = append(entries, added)
	} else if len(old) == len(entries) {
		return nil, errors.New("unknown CI exception ID in this scope")
	}
	data, err := value.Canonical(value.Map{"schema_version": 1, "identity": domainIdentity(scope), "entries": entries})
	return append(data, '\n'), err
}

// CIExceptions selects the whole repository file, even if empty. An absent
// repository file inherits the user file. Both revisions govern freshness.
func (l Loader) CIExceptions(repository string) (value.Map, error) {
	return l.ScopedCIExceptions(repository, "effective")
}

func (l Loader) ScopedCIExceptions(repository, selection string) (value.Map, error) {
	if selection != "effective" && selection != "repo" && selection != "user" {
		return nil, errors.New("CI exception scope must be effective, repo or user")
	}
	if selection == "user" {
		repository = ""
	}
	if repository == "" && selection != "user" {
		return nil, errors.New("repository required for CI exception selection")
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "", "ci-exceptions")...)
	if err != nil {
		return nil, err
	}
	defer release()
	result := value.Map{"entries": []any{}, "configured": false, "source": nil, "file": nil}
	sources := []any{}
	scopes := []string{repository, ""}
	if selection != "effective" {
		scopes = scopes[:1]
	}
	for _, scope := range scopes {
		path, err := l.domainPath("ci-exceptions", scope)
		if err != nil {
			return nil, err
		}
		raw, err := domainBytes(path)
		if err != nil {
			return nil, err
		}
		source := value.Map{"path": path, "sha256": nil}
		sources = append(sources, source)
		if raw == nil {
			continue
		}
		source["sha256"] = value.Hash(raw)
		if result["configured"] == true {
			continue
		}
		saved, err := domainValue("ci-exceptions", scope, raw)
		if err != nil {
			return nil, err
		}
		level := "repo"
		if scope == "" {
			level = "user"
		}
		result = value.Map{"entries": value.Obj(saved)["entries"], "configured": true, "source": level, "file": path}
	}
	result["sources"], result["fingerprint"] = sources, value.MustDigest(sources)
	return result, nil
}
