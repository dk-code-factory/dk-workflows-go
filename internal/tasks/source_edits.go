package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// NewImplementationStore keeps pre-PR originless work in the same existing
// repository-subject namespace with a stable source-checkout identity. No PR
// identity is invented; the original path authority stays in request admission.
func NewImplementationStore(loc storage.Locations, repository, pr, directory string) (*Store, error) {
	if pr != "" {
		return New(loc, repository, pr, directory)
	}
	if strings.HasPrefix(repository, "path:") {
		source := strings.TrimPrefix(repository, "path:")
		if !filepath.IsAbs(source) {
			return nil, errors.New("implementation source identity requires an absolute checkout")
		}
		repository = "local.invalid/development/" + value.Hash([]byte(source))
	}
	return NewRepository(loc, repository, directory)
}

// Source edits extend the original native entry. Content-addressed artifacts in
// its existing results directory keep original captures and observations immutable.
const sourceEditLimit = 32 << 20

func (s *Store) editArtifact(v value.Map) (value.Map, error) {
	b, err := value.Canonical(v)
	if err != nil {
		return nil, err
	}
	if len(b) > sourceEditLimit {
		return nil, errors.New("source edit evidence exceeds bound")
	}
	hash := value.Hash(b)
	name := "source-" + hash + ".json"
	path := filepath.Join(s.Root, "results", name)
	old, _, err := storage.ReadRegular(path, sourceEditLimit)
	if err == nil {
		if string(old) != string(b) {
			return nil, errors.New("immutable source evidence collision")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if err = storage.Atomic(path, b); err != nil {
		return nil, err
	}
	return value.Map{"file": name, "hash": hash}, nil
}
func (s *Store) ReadEditArtifact(ref value.Map) (value.Map, error) {
	hash := value.String(ref["hash"])
	if !workflowHash.MatchString(hash) || ref["file"] != "source-"+hash+".json" {
		return nil, errors.New("damaged source edit reference")
	}
	b, _, err := storage.ReadRegular(filepath.Join(s.Root, "results", value.String(ref["file"])), sourceEditLimit)
	if err != nil {
		return nil, err
	}
	if value.Hash(b) != hash {
		return nil, errors.New("source edit evidence changed")
	}
	return value.Object(b)
}
func (s *Store) BeginSourceEdit(ctx context.Context, c Capture, claim string, intent value.Map) (string, error) {
	generic := value.Clone(intent).(value.Map)
	if err := validateSourceEditIntent(generic); err != nil {
		return "", err
	}
	id := ID()
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		if value.Obj(entry["claim"])["id"] != claim || value.Obj(entry["claim"])["fingerprint"] != c.Fingerprint {
			return errors.New("source edit requires the original active task claim")
		}
		rows := value.List(entry["go_source_edits"])
		if len(rows) >= 256 {
			return errors.New("source edit allowance exhausted")
		}
		for _, raw := range rows {
			row := value.Obj(raw)
			observations := value.List(row["observations"])
			if len(observations) == 0 {
				return errors.New("pending source edit needs read reconciliation")
			}
			last, err := s.ReadEditArtifact(value.Obj(observations[len(observations)-1]))
			if err != nil {
				return err
			}
			if last["disposition"] != "applied" && last["disposition"] != "not-applied" {
				return errors.New("uncertain source edit needs reconciliation")
			}
		}
		envelope := value.Map{"version": 1, "key": c.Key, "claim": claim, "id": id, "fingerprint": c.Fingerprint, "intent": value.Clone(intent)}
		ref, err := s.editArtifact(envelope)
		if err != nil {
			return err
		}
		entry["go_source_edits"] = append(rows, value.Map{"version": 1, "id": id, "claim": claim, "intent": ref, "observations": []any{}})
		return nil
	})
	return id, err
}
func (s *Store) ObserveSourceEdit(ctx context.Context, key, id string, observation value.Map) (value.Map, error) {
	var ref value.Map
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[key])
		for _, raw := range value.List(entry["go_source_edits"]) {
			row := value.Obj(raw)
			if row["id"] != id {
				continue
			}
			observation = value.Merge(observation, value.Map{"version": 1, "key": key, "id": id, "intent": row["intent"]})
			envelope, err := s.ReadEditArtifact(value.Obj(row["intent"]))
			if err != nil {
				return err
			}
			if err = validateSourceEditObservation(value.Obj(envelope["intent"]), observation); err != nil {
				return err
			}
			refs := value.List(row["observations"])
			if len(refs) > 0 {
				old, err := s.ReadEditArtifact(value.Obj(refs[len(refs)-1]))
				if err != nil {
					return err
				}
				if value.Equal(old, observation) {
					ref = value.Obj(refs[len(refs)-1])
					return nil
				}
				if old["disposition"] == "applied" || old["disposition"] == "not-applied" {
					return errors.New("terminal source edit observation is immutable")
				}
			}
			if len(refs) >= 64 {
				return errors.New("source edit reconciliation observations exhausted")
			}
			ref, err = s.editArtifact(observation)
			if err != nil {
				return err
			}
			row["observations"] = append(refs, ref)
			return nil
		}
		return errors.New("unknown source edit; cannot manufacture admission")
	})
	return ref, err
}
func (s *Store) SourceEdits(key string) ([]value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	return s.sourceEditRows(m, key)
}

// SourceEditState observes the current admitted generation and immutable effects
// from one validated manifest. It does not create or replace retained state.
func (s *Store) SourceEditState(key string) (value.Map, []value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.sourceEditRows(m, key)
	return value.Obj(value.Obj(m["entries"])[key]), rows, err
}
func (s *Store) sourceEditRows(m value.Map, key string) ([]value.Map, error) {
	rows := []value.Map{}
	for k, raw := range value.Obj(m["entries"]) {
		if key != "" && k != key {
			continue
		}
		for _, raw := range value.List(value.Obj(raw)["go_source_edits"]) {
			row := value.Obj(raw)
			intent, err := s.ReadEditArtifact(value.Obj(row["intent"]))
			if err != nil {
				return nil, err
			}
			out := value.Map{"key": k, "id": row["id"], "claim": row["claim"], "envelope": intent}
			refs := value.List(row["observations"])
			if len(refs) > 0 {
				out["observation"], err = s.ReadEditArtifact(value.Obj(refs[len(refs)-1]))
				if err != nil {
					return nil, err
				}
			}
			rows = append(rows, out)
		}
	}
	return rows, nil
}
func (s *Store) validateSourceEdits(key string, entry value.Map) error {
	raw, exists := entry["go_source_edits"]
	if !exists {
		return nil
	}
	rows := value.List(raw)
	if rows == nil || len(rows) == 0 || len(rows) > 256 {
		return errors.New("damaged source edit history")
	}
	seen := map[string]bool{}
	for _, raw := range rows {
		row := value.Obj(raw)
		id := value.String(row["id"])
		if !projectExecutionID.MatchString(id) || seen[id] || !value.Equal(row["version"], 1) {
			return errors.New("damaged source edit identity")
		}
		seen[id] = true
		admitted := false
		for _, a := range value.List(entry["attempts"]) {
			if value.Obj(a)["id"] == row["claim"] {
				admitted = true
			}
		}
		intent, err := s.ReadEditArtifact(value.Obj(row["intent"]))
		if err != nil {
			return err
		}
		if err := validateSourceEditIntent(value.Obj(intent["intent"])); err != nil {
			return err
		}
		if !workflowHash.MatchString(value.String(intent["fingerprint"])) {
			return errors.New("damaged source edit input identity")
		}
		if !admitted || !value.Equal(intent["version"], 1) || intent["key"] != key || intent["id"] != id || intent["claim"] != row["claim"] || value.Obj(intent["intent"]) == nil {
			return errors.New("damaged source edit admission")
		}
		refs := value.List(row["observations"])
		if refs == nil || len(refs) > 64 {
			return errors.New("damaged source edit observations")
		}
		terminal := false
		for _, ref := range refs {
			obs, err := s.ReadEditArtifact(value.Obj(ref))
			if err != nil {
				return err
			}
			if terminal || !value.Equal(obs["version"], 1) || obs["key"] != key || obs["id"] != id || !value.Equal(obs["intent"], row["intent"]) {
				return errors.New("damaged source edit observation identity")
			}
			if err := validateSourceEditObservation(value.Obj(intent["intent"]), obs); err != nil {
				return err
			}
			switch obs["disposition"] {
			case "applied", "not-applied":
				terminal = true
			case "uncertain":
			default:
				return errors.New("unsupported source edit disposition")
			}
		}
	}
	return nil
}

func validateSourceEditIntent(plan value.Map) error {
	if !value.Equal(plan["version"], 1) || !filepath.IsAbs(value.String(plan["directory"])) {
		return errors.New("unsupported source effect plan")
	}
	for _, field := range []string{"before", "after", "index", "original_resources", "original_routes", "routes"} {
		if value.Obj(plan[field]) == nil {
			return errors.New("partial source effect evidence")
		}
	}
	if raw, exists := plan["original_decision_context"]; exists {
		original := value.Obj(raw)
		if len(original) != 4 || !value.Equal(original["version"], 1) || value.Obj(original["query"]) == nil || !workflowHash.MatchString(value.String(original["selection"])) || !workflowHash.MatchString(value.String(original["contents"])) {
			return errors.New("damaged original source decision context")
		}
	}
	changes := value.List(plan["changes"])
	action := value.Obj(plan["action"])
	if len(changes) != 1 || action["boundary"] != "apply" || value.List(action["changes"]) == nil || !workflowHash.MatchString(value.String(action["evidence"])) {
		return errors.New("ambiguous source effect declaration")
	}
	c := value.Obj(changes[0])
	path := value.String(c["path"])
	safe := func(p string) bool {
		return p != "" && p != "." && p != ".." && !filepath.IsAbs(p) && filepath.ToSlash(filepath.Clean(p)) == p && !strings.HasPrefix(p, "../") && utf8.ValidString(p) && !strings.ContainsRune(p, 0) && p != ".git" && !strings.HasPrefix(p, ".git/")
	}
	if !safe(path) {
		return errors.New("unsafe source effect endpoint")
	}
	kind := value.String(c["kind"])
	switch kind {
	case "add", "modify", "delete", "mode":
		if c["previous_path"] != nil {
			return errors.New("ambiguous source endpoint")
		}
	case "rename":
		if !safe(value.String(c["previous_path"])) || c["previous_path"] == path {
			return errors.New("invalid source rename endpoints")
		}
	default:
		return errors.New("unsupported source effect kind")
	}
	beforeHash, afterHash := value.String(c["before"]), value.String(c["after"])
	mode := func(field string) (int, error) {
		raw, exists := c[field]
		if !exists {
			return 0, nil
		}
		n := value.Int(raw)
		if !value.Equal(raw, n) || n < 0 || n > 0777 {
			return 0, errors.New("invalid source effect mode")
		}
		return n, nil
	}
	beforeMode, err := mode("before_mode")
	if err != nil {
		return err
	}
	afterMode, err := mode("after_mode")
	if err != nil {
		return err
	}
	switch kind {
	case "add":
		if beforeHash != "" || beforeMode != 0 || afterHash == "" || afterMode == 0 {
			return errors.New("partial source creation")
		}
	case "delete":
		if beforeHash == "" || beforeMode == 0 || afterHash != "" || afterMode != 0 {
			return errors.New("partial source deletion")
		}
	default:
		if beforeHash == "" || beforeMode == 0 || afterHash == "" || afterMode == 0 {
			return errors.New("partial source change")
		}
	}
	if (kind == "rename" || kind == "mode") && beforeHash != afterHash {
		return errors.New("source rename/mode cannot replace bytes")
	}
	if (kind == "mode" || kind == "modify") && beforeHash == afterHash && beforeMode == afterMode {
		return errors.New("empty source effect plan")
	}
	if len(value.List(action["changes"])) != 1 {
		return errors.New("ambiguous source action")
	}
	gated := value.Obj(value.List(action["changes"])[0])
	for _, field := range []string{"kind", "path", "previous_path", "before", "after", "before_mode", "after_mode"} {
		if !value.Equal(gated[field], c[field]) {
			return errors.New("source action differs from executable plan")
		}
	}
	before, after := value.Obj(plan["before"]), value.Obj(plan["after"])
	source := path
	if kind == "rename" {
		source = value.String(c["previous_path"])
		if _, exists := before[path]; exists {
			return errors.New("source rename target was not absent")
		}
	}
	prior, present := before[source]
	if beforeHash == "" {
		if present {
			return errors.New("source creation before-state was not absent")
		}
	} else if value.Obj(prior)["kind"] != "file" || value.Obj(prior)["sha256"] != beforeHash || !value.Equal(value.Obj(prior)["mode"], beforeMode) {
		return errors.New("source declaration differs from before-state")
	}
	expected := value.Clone(before).(value.Map)
	if kind == "rename" {
		delete(expected, source)
	}
	if kind == "delete" {
		delete(expected, path)
	} else {
		expected[path] = value.Map{"kind": "file", "sha256": afterHash, "mode": afterMode}
		for parent := filepath.ToSlash(filepath.Dir(path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
			if _, exists := before[parent]; exists {
				break
			}
			expected[parent] = value.Map{"kind": "directory", "mode": 0755}
		}
	}
	if !value.Equal(expected, after) {
		return errors.New("source expected after-state expands the exact plan")
	}
	for _, field := range []string{"before", "after"} {
		if hash := value.String(c[field]); hash != "" && !workflowHash.MatchString(hash) {
			return errors.New("invalid source effect content identity")
		}
	}
	if plan["workspace_before"] == nil || plan["workspace_after"] == nil { // Ordinary managed PR leaves can run in a checkout without an isolated workspace.
		if plan["workspace_before"] != nil || plan["workspace_after"] != nil {
			return errors.New("partial source workspace identity")
		}
	}
	return nil
}

func validateSourceEditObservation(plan, obs value.Map) error {
	switch obs["disposition"] {
	case "applied":
		if !value.Equal(obs["tree"], plan["after"]) || !value.Equal(obs["index"], plan["index"]) {
			return errors.New("applied source receipt differs from original plan")
		}
	case "not-applied":
		if !value.Equal(obs["tree"], plan["before"]) || !value.Equal(obs["index"], plan["index"]) {
			return errors.New("not-applied source receipt differs from original before-state")
		}
	case "uncertain":
		if value.Obj(obs["tree"]) == nil && !value.Text(obs["error"]) {
			return errors.New("uncertain source effect lacks observation")
		}
	default:
		return errors.New("unsupported source edit observation")
	}
	return nil
}
