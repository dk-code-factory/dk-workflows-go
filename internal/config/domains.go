package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var settingsDomains = []string{"workflow", "rules", "drafting", "completion", "commit-policy", "pr-size", "ci-exceptions"}

func domainOwners(domain, repository, upstream string) []string {
	if domain == "preferences" || domain == "instruction-sources" {
		return []string{repository}
	}
	if domain == "ci-exceptions" {
		return unique([]string{"", repository})
	}
	return unique([]string{"", repository, upstream})
}

func domainIdentity(scope string) string {
	if scope == "" {
		return "user"
	}
	if strings.HasPrefix(scope, "path:") {
		return scope
	}
	return "remote:" + sourceIdentity(scope)
}

// domainPath is shared by inspection and mutation. No operation accepts a
// filesystem path or an owner supplied by a native assessment.
func (l Loader) domainPath(domain, scope string) (string, error) {
	if domain == "preferences" {
		store, err := preferences.New(l.Locations, "", domainIdentity(scope))
		return store.Path, err
	}
	if domain == "instruction-sources" {
		return l.admissionPath(scope, domain)
	}
	if domain == "pr-partition" {
		_, relative, err := partitionIdentity(scope)
		if err != nil {
			return "", err
		}
		root, err := l.Locations.Path("policies")
		return filepath.Join(root, "pr-partition", relative), err
	}
	if skillDomainEdit(domain) {
		return l.ScopePath(scope)
	}
	if !slices.Contains(settingsDomains, domain) {
		return "", errors.New("unsupported settings domain")
	}
	if domain == "workflow" {
		return l.ScopePath(scope)
	}
	identity := domainIdentity(scope)
	if domain == "completion" {
		root, err := l.Locations.Path("completion")
		if scope == "" {
			return filepath.Join(root, "user.txt"), err
		}
		return filepath.Join(root, "repositories", value.Hash([]byte(identity))[:24]+".txt"), err
	}
	root, err := l.Locations.Path("policies")
	if scope != "" {
		root = filepath.Join(root, value.Hash([]byte(identity))[:24])
	} else if domain == "rules" || domain == "pr-size" || domain == "ci-exceptions" {
		root = filepath.Join(root, "user")
	}
	return filepath.Join(root, domain+".json"), err
}

func validatePolicy(v any) error {
	if m := value.Obj(v); m != nil {
		if prompt, ok := m["prompt"]; ok {
			if len(m) != 1 || !value.Text(prompt) {
				return errors.New("literal commit policy requires only a nonempty prompt")
			}
			return nil
		}
	}
	_, err := ParseInvocation(v)
	return err
}

func validateDomain(domain, scope string, v any) error {
	m := value.Obj(v)
	switch domain {
	case "completion":
		if !value.Text(v) {
			return errors.New("completion requires a nonempty prompt")
		}
	case "commit-policy":
		return validatePolicy(v)
	case "workflow", "skill", "behavior":
		if m == nil {
			return errors.New("workflow requires a settings object")
		}
		return validateScope(m)
	case "rules", "drafting":
		if len(m) == 0 {
			return errors.New("nonempty domain settings object required")
		}
		if domain == "drafting" {
			for role, call := range m {
				if role == "$schema" {
					if !value.Text(call) {
						return errors.New("invalid drafting schema reference")
					}
					continue
				}
				if _, err := ParseInvocation(call); err != nil {
					return err
				}
			}
		}
	case "instruction-sources":
		_, err := decodeSourcePolicy(scope, m)
		return err
	case "pr-partition":
		return validatePartition(m, scope)
	case "ci-exceptions":
		return validateExceptions(m, scope)
	case "pr-size":
		options := value.Obj(m["pr_size"])
		if len(m) != 3 || !value.Equal(m["schema_version"], 1) || m["identity"] != domainIdentity(scope) || options == nil {
			return errors.New("invalid PR size identity or schema")
		}
		if _, ok := options["$schema"]; ok {
			return errors.New("unexpected PR size field")
		}
		return ValidateOptions("dk-workflows:dk-pr-split", options)
	default:
		return errors.New("unsupported settings domain")
	}
	return nil
}

func domainBytes(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("settings must be a regular file")
	}
	return os.ReadFile(path)
}
func domainValue(domain, scope string, raw []byte) (any, error) {
	if raw == nil {
		return nil, nil
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("settings require valid UTF-8")
	}
	var v any = string(raw)
	if domain != "completion" {
		var err error
		v, err = value.Decode(raw)
		if err != nil {
			return nil, err
		}
	}
	if domain == "preferences" {
		return preferences.ValidateCatalog(value.Obj(v))
	}
	return v, validateDomain(domain, scope, v)
}
func domainRevision(raw []byte) string {
	if raw == nil {
		return "absent"
	}
	return value.Hash(raw)
}

// DomainSnapshot exposes only selected domains and records the exact raw
// revisions, including inherited scopes shadowed by a more local setting.
func (l Loader) DomainSnapshot(domains []string, repository, upstream string) (value.Map, error) {
	return l.DomainSnapshotForPR(domains, repository, upstream, "")
}
func (l Loader) DomainSnapshotForPR(domains []string, repository, upstream, pr string) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, pr, domains...)...)
	if err != nil {
		return nil, err
	}
	defer release()
	result := value.Map{}
	for _, domain := range domains {
		if result[domain] != nil {
			return nil, errors.New("duplicate requested domain")
		}
		layers := value.Map{}
		owners := map[string]string{"user": "", "repo": repository, "upstream": upstream}
		if domain == "preferences" {
			return nil, errors.New("use scoped preference inspection")
		}
		if domain == "instruction-sources" {
			if repository == "" {
				return nil, errors.New("instruction policy requires repository")
			}
			owners = map[string]string{"repo": repository}
		}
		if domain == "pr-partition" {
			base, _, err := partitionIdentity(pr)
			if err != nil || base != sourceIdentity(repository) {
				return nil, errors.New("partition inspection requires matching PR")
			}
			owners = map[string]string{"pr": pr}
		}
		for name, scope := range owners {
			if scope == "" && name != "user" || domain == "ci-exceptions" && name == "upstream" {
				continue
			}
			path, err := l.domainPath(domain, scope)
			if err != nil {
				return nil, err
			}
			raw, err := domainBytes(path)
			if err != nil {
				return nil, err
			}
			v, err := domainValue(domain, scope, raw)
			if err != nil {
				return nil, fmt.Errorf("%s %s settings: %w", name, domain, err)
			}
			layers[name] = value.Map{"revision": domainRevision(raw), "value": v, "address": value.MustDigest(path)}
		}
		result[domain] = layers
	}
	return result, nil
}

func projectionInput(domain, scope string, raw []byte, migrating bool) (any, error) {
	if migrating && domain == "workflow" && raw != nil {
		return value.Object(raw)
	}
	return domainValue(domain, scope, raw)
}

func projectDomain(op value.Map, scope string, raw []byte) ([]byte, error) {
	return projectSettings(op, scope, raw, false)
}

func projectSettings(op value.Map, scope string, raw []byte, migrating bool) ([]byte, error) {
	domain := value.String(op["domain"])
	if skillDomainEdit(domain) {
		return projectSkillDomain(op, raw)
	}
	if domain == "pr-partition" {
		return projectPartition(op, scope, raw)
	}
	if domain == "preferences" {
		return projectPreferences(op, scope, raw)
	}
	if domain == "ci-exceptions" {
		return projectExceptions(op, scope, raw)
	}
	for key := range op {
		if key != "scope" && key != "domain" && key != "action" && key != "value" && !(key == "keys" && domain == "pr-size" && op["action"] == "reset") {
			return nil, errors.New("unsupported configuration operation field")
		}
	}
	v, has := op["value"]
	reset := op["action"] == "reset"
	if reset == has || !reset && op["action"] != "set" {
		return nil, errors.New("set requires a value and reset forbids one")
	}
	old, err := projectionInput(domain, scope, raw, migrating)
	if err != nil {
		return nil, err
	}
	keys := value.List(op["keys"])
	if _, ok := op["keys"]; ok && keys == nil {
		return nil, errors.New("PR size reset keys must be a list")
	}
	if domain == "instruction-sources" {
		if scope == "" || has && v == nil {
			return nil, errors.New("repository instruction policy required")
		}
		envelope := value.Map{"version": 1, "repository": sourceIdentity(scope), "policy": v}
		policy, err := decodeSourcePolicy(scope, envelope)
		if err != nil {
			return nil, err
		}
		if !reset {
			slices.Sort(policy.Include)
			slices.Sort(policy.Exclude)
			envelope["policy"] = value.Clone(policy)
		}
		v = envelope
	} else if reset && len(keys) == 0 {
		return nil, nil
	}
	if domain == "pr-size" {
		settings := value.Obj(value.Obj(old)["pr_size"])
		if settings == nil {
			settings = value.Map{}
		}
		if reset {
			defaults, err := Defaults("dk-workflows:dk-pr-split")
			if err != nil {
				return nil, err
			}
			for _, key := range keys {
				name := value.String(key)
				if _, ok := defaults[name]; !ok {
					return nil, errors.New("unknown PR size setting")
				}
				delete(settings, name)
			}
		} else {
			if len(value.Obj(v)) == 0 {
				return nil, errors.New("PR size set requires nonempty options")
			}
			settings = value.Merge(settings, value.Obj(v))
		}
		v = value.Map{"schema_version": 1, "identity": domainIdentity(scope), "pr_size": settings}
	}
	if err = validateDomain(domain, scope, v); err != nil {
		return nil, err
	}
	if domain == "completion" {
		return []byte(value.String(v)), nil
	}
	b, err := value.Canonical(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
