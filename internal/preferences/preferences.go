// Package preferences preserves the upstream catalog and path/condition logic.
// Conditional applicability is a semantic input; this package never invents it.
package preferences

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Store struct {
	locations        storage.Locations
	Path, Repository string
	Defaults         []any
}

func New(loc storage.Locations, checkout, repository string) (Store, error) {
	root, e := loc.Path("config")
	if e != nil {
		return Store{}, e
	}
	path := filepath.Join(root, "preferences.json")
	if checkout != "" {
		if e = storage.OutsideCheckout(path, checkout); e != nil {
			return Store{}, e
		}
	}
	if !(strings.HasPrefix(repository, "remote:") || strings.HasPrefix(repository, "path:")) || len(strings.SplitN(repository, ":", 2)[1]) == 0 {
		return Store{}, errors.New("repository identity required")
	}
	return Store{loc, path, repository, []any{"implementation", "review"}}, nil
}
func keys(m value.Map, required []string, optional ...string) bool {
	allowed := map[string]bool{}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			return false
		}
		allowed[k] = true
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return false
		}
	}
	return m != nil
}
func RelativePath(v string, root bool) error {
	if root && v == "." {
		return nil
	}
	if v == "" || strings.HasPrefix(v, "/") || strings.Contains(v, "\\") || (len(v) > 1 && v[1] == ':' && unicode.IsLetter(rune(v[0]))) {
		return errors.New("repository-relative POSIX path required")
	}
	for _, r := range v {
		if r < 32 || r == 127 {
			return errors.New("control character in preference path")
		}
	}
	for _, p := range strings.Split(v, "/") {
		if p == "" || p == "." || p == ".." {
			return errors.New("dot, empty and parent components forbidden")
		}
	}
	return nil
}
func selector(v any) (value.Map, error) {
	m := value.Obj(v)
	kind := value.String(m["type"])
	p, ok := m["path"].(string)
	if !keys(m, []string{"type", "path"}) || !ok || (kind != "file" && kind != "directory" && kind != "glob") {
		return nil, errors.New("selector requires file, directory or glob and path")
	}
	if e := RelativePath(p, kind == "directory"); e != nil {
		return nil, e
	}
	if kind == "glob" {
		for _, part := range strings.Split(p, "/") {
			if strings.Contains(part, "**") && part != "**" {
				return nil, errors.New("glob ** must occupy complete component")
			}
		}
	}
	return value.Map{"type": kind, "path": p}, nil
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func Record(v any) (value.Map, error) {
	m := value.Obj(v)
	if !keys(m, []string{"id", "owner", "prompt", "scope"}, "applies_to") || !idPattern.MatchString(value.String(m["id"])) || !value.Text(m["prompt"]) {
		return nil, errors.New("invalid preference id, fields or instruction")
	}
	owner := value.Obj(m["owner"])
	valid := value.Equal(owner, value.Map{"type": "user"})
	if keys(owner, []string{"type", "repository"}) && owner["type"] == "repo" {
		r := value.String(owner["repository"])
		valid = (strings.HasPrefix(r, "remote:") && len(r) > 7) || (strings.HasPrefix(r, "path:") && len(r) > 5)
	}
	if !valid {
		return nil, errors.New("invalid preference owner")
	}
	modes := value.List(m["applies_to"])
	if _, ok := m["applies_to"]; !ok {
		modes = []any{"implementation", "review"}
	}
	if len(modes) == 0 {
		return nil, errors.New("preference modes required")
	}
	seen := map[string]bool{}
	normalizedModes := []any{}
	for _, v := range modes {
		s := value.String(v)
		if (s != "implementation" && s != "review") || seen[s] {
			return nil, errors.New("invalid or duplicate mode")
		}
		seen[s] = true
		normalizedModes = append(normalizedModes, s)
	}
	sort.Slice(normalizedModes, func(i, j int) bool { return value.String(normalizedModes[i]) < value.String(normalizedModes[j]) })
	scope := value.Obj(m["scope"])
	if !keys(scope, []string{"include"}, "exclude", "condition") {
		return nil, errors.New("invalid preference scope")
	}
	normalized := value.Map{}
	for _, k := range []string{"include", "exclude"} {
		items := value.List(scope[k])
		if items == nil {
			if _, ok := scope[k]; ok {
				return nil, errors.New("selectors must be a list")
			}
			items = []any{}
		}
		unique := map[string]value.Map{}
		for _, v := range items {
			s, e := selector(v)
			if e != nil {
				return nil, e
			}
			unique[value.String(s["type"])+"\x00"+value.String(s["path"])] = s
		}
		ordered := []string{}
		for key := range unique {
			ordered = append(ordered, key)
		}
		sort.Strings(ordered)
		list := []any{}
		for _, key := range ordered {
			list = append(list, unique[key])
		}
		normalized[k] = list
	}
	condition := scope["condition"]
	if condition != nil && !value.Text(condition) {
		return nil, errors.New("condition must be null or nonempty text")
	}
	if condition != nil {
		condition = strings.TrimSpace(value.String(condition))
	}
	normalized["condition"] = condition
	if len(value.List(normalized["include"])) == 0 && condition == nil {
		return nil, errors.New("prompt-only scope requires condition")
	}
	return value.Map{"id": m["id"], "owner": value.Clone(owner), "prompt": strings.TrimSpace(value.String(m["prompt"])), "applies_to": normalizedModes, "scope": normalized}, nil
}
func signature(m value.Map) string {
	copy := value.Clone(m).(value.Map)
	delete(copy, "id")
	return value.MustDigest(copy)
}
func (s Store) Read() (value.Map, error) {
	releaseHistory, layoutErr := configlayout.Read(s.locations, configlayout.Scopes(s.Repository, "")...)
	if layoutErr != nil {
		return nil, layoutErr
	}
	defer releaseHistory()
	return s.read()
}
func (s Store) read() (value.Map, error) {
	m, e := storage.Read(s.Path)
	if errors.Is(e, os.ErrNotExist) {
		return value.Map{"version": 1, "revision": 0, "records": []any{}}, nil
	}
	if e != nil {
		return nil, e
	}
	return ValidateCatalog(m)
}

// ValidateCatalog checks a decoded catalog without acquiring any storage locks.
func ValidateCatalog(m value.Map) (value.Map, error) {
	m = value.Merge(m, value.Map{})
	if !keys(m, []string{"version", "revision", "records"}) || !value.Equal(m["version"], 1) || value.Int(m["revision"]) < 0 || !value.Equal(m["revision"], value.Int(m["revision"])) || value.List(m["records"]) == nil {
		return nil, errors.New("malformed or unsupported preference catalog")
	}
	ids, sigs := map[string]bool{}, map[string]bool{}
	records := []any{}
	for _, v := range value.List(m["records"]) {
		r, e := Record(v)
		if e != nil {
			return nil, e
		}
		id, sig := value.String(r["id"]), signature(r)
		if ids[id] || sigs[sig] {
			return nil, errors.New("duplicate preference id or record")
		}
		ids[id], sigs[sig] = true, true
		records = append(records, r)
	}
	m["records"] = records
	return m, nil
}
func (s Store) owned(m value.Map) bool {
	owner := value.Obj(m["owner"])
	return value.Equal(owner, value.Map{"type": "user"}) || value.Equal(owner, value.Map{"type": "repo", "repository": s.Repository})
}
func sortedRecords(records []any) []any {
	sort.Slice(records, func(i, j int) bool {
		return value.String(value.Obj(records[i])["id"]) < value.String(value.Obj(records[j])["id"])
	})
	return records
}
func (s Store) List() (value.Map, error) {
	m, e := s.Read()
	if e != nil {
		return nil, e
	}
	records := []any{}
	for _, r := range value.List(m["records"]) {
		if s.owned(value.Obj(r)) {
			records = append(records, r)
		}
	}
	return value.Map{"repository": s.Repository, "revision": m["revision"], "records": sortedRecords(records)}, nil
}
func (s Store) apply(m, changes value.Map) ([]any, []any, error) {
	if !keys(changes, []string{}, "upsert", "remove") {
		return nil, nil, errors.New("changes require upsert and/or remove lists")
	}
	current := map[string]value.Map{}
	for _, r := range value.List(m["records"]) {
		item := value.Obj(r)
		current[value.String(item["id"])] = item
	}
	ids := map[string]bool{}
	upserts := []value.Map{}
	for _, k := range []string{"upsert", "remove"} {
		if _, ok := changes[k]; ok && value.List(changes[k]) == nil {
			return nil, nil, errors.New("changes must be lists")
		}
	}
	for _, r := range value.List(changes["upsert"]) {
		item, e := Record(r)
		if e != nil {
			return nil, nil, e
		}
		id := value.String(item["id"])
		if ids[id] || !s.owned(item) {
			return nil, nil, errors.New("duplicate change or foreign preference owner")
		}
		ids[id] = true
		upserts = append(upserts, item)
	}
	for _, r := range value.List(changes["remove"]) {
		id, ok := r.(string)
		if !ok || ids[id] || current[id] == nil {
			return nil, nil, errors.New("duplicate or unknown removal")
		}
		ids[id] = true
	}
	for id := range ids {
		if existing := current[id]; existing != nil && !s.owned(existing) {
			return nil, nil, errors.New("cannot change another repository preference")
		}
		delete(current, id)
	}
	sigs := map[string]string{}
	for id, item := range current {
		sigs[signature(item)] = id
	}
	reused := []any{}
	for _, item := range upserts {
		id := value.String(item["id"])
		sig := signature(item)
		if existing, ok := sigs[sig]; ok {
			reused = append(reused, value.Map{"proposed_id": id, "id": existing})
		} else {
			current[id] = item
			sigs[sig] = id
		}
	}
	records := []any{}
	for _, item := range current {
		records = append(records, item)
	}
	return sortedRecords(records), reused, nil
}
func (s Store) Prepare(changes value.Map) (value.Map, error) {
	if changes == nil {
		return nil, errors.New("changes must be an object")
	}
	m, e := s.Read()
	if e != nil {
		return nil, e
	}
	return s.prepare(m, changes)
}

// PrepareCatalog prepares a scoped proposal from a caller-supplied snapshot.
// It never reads live settings or bypasses the configuration history barrier.
func (s Store) PrepareCatalog(catalog, changes value.Map) (value.Map, error) {
	if changes == nil {
		return nil, errors.New("changes must be an object")
	}
	m, err := ValidateCatalog(catalog)
	if err != nil {
		return nil, err
	}
	return s.prepare(m, changes)
}

func (s Store) prepare(m, changes value.Map) (value.Map, error) {
	changes = value.Clone(changes).(value.Map)
	before := map[string]value.Map{}
	for _, r := range value.List(m["records"]) {
		item := value.Obj(r)
		before[value.String(item["id"])] = item
	}
	for _, r := range value.List(changes["upsert"]) {
		item := value.Obj(r)
		if item == nil {
			continue
		}
		if _, ok := item["id"]; !ok {
			var id [16]byte
			rand.Read(id[:])
			item["id"] = "pref-" + hex.EncodeToString(id[:])
		}
		if _, ok := item["applies_to"]; !ok {
			modes := before[value.String(item["id"])]["applies_to"]
			if modes == nil {
				modes = s.Defaults
			}
			item["applies_to"] = value.Clone(modes)
		}
	}
	after, reused, e := s.apply(m, changes)
	if e != nil {
		return nil, e
	}
	upserts, remove := []any{}, []any{}
	selected := map[string]bool{}
	for _, r := range after {
		item := value.Obj(r)
		id := value.String(item["id"])
		selected[id] = true
		if !value.Equal(before[id], item) {
			upserts = append(upserts, item)
		}
	}
	for id := range before {
		if !selected[id] {
			remove = append(remove, id)
		}
	}
	sort.Slice(remove, func(i, j int) bool { return value.String(remove[i]) < value.String(remove[j]) })
	context := []any{}
	for _, r := range value.List(m["records"]) {
		if s.owned(value.Obj(r)) {
			context = append(context, r)
		}
	}
	return value.Map{"repository": s.Repository, "revision": m["revision"], "context": value.Map{"records": sortedRecords(context)}, "changes": value.Map{"upsert": upserts, "remove": remove}, "reused": reused}, nil
}
func (s Store) validateProposal(proposal value.Map) error {
	if !keys(proposal, []string{"repository", "revision", "changes"}, "context", "reused") || proposal["repository"] != s.Repository {
		return errors.New("prepared current-repository proposal required")
	}
	if raw, ok := proposal["reused"]; ok {
		if value.List(raw) == nil {
			return errors.New("malformed duplicate reuse metadata")
		}
		for _, entry := range value.List(raw) {
			row := value.Obj(entry)
			if !keys(row, []string{"proposed_id", "id"}) || value.String(row["id"]) == "" || value.String(row["proposed_id"]) == "" {
				return errors.New("malformed duplicate reuse metadata")
			}
		}
	}
	return nil
}

// Project applies the same checks as Commit to supplied data. Batch callers
// already hold the shared history lock and own catalog persistence.
func (s Store) Project(catalog, proposal value.Map) (value.Map, bool, error) {
	if err := s.validateProposal(proposal); err != nil {
		return nil, false, err
	}
	m, err := ValidateCatalog(catalog)
	if err != nil {
		return nil, false, err
	}
	next, _, changed, err := s.project(m, proposal)
	return next, changed, err
}

func (s Store) project(m, proposal value.Map) (value.Map, []any, bool, error) {
	if !value.Equal(m["revision"], proposal["revision"]) {
		return nil, nil, false, errors.New("stale catalog revision; repeat admission against fresh context")
	}
	records, reused, err := s.apply(m, value.Obj(proposal["changes"]))
	if err != nil {
		return nil, nil, false, err
	}
	changed := !value.Equal(records, sortedRecords(value.List(m["records"])))
	if changed {
		if value.Int(m["revision"]) == int(^uint(0)>>1) {
			return nil, nil, false, errors.New("catalog revision exhausted")
		}
		m["revision"] = value.Int(m["revision"]) + 1
	}
	m["records"] = records
	return m, reused, changed, nil
}

func (s Store) Commit(ctx context.Context, proposal value.Map) (value.Map, error) {
	return s.CommitChecked(ctx, proposal, nil)
}

// CommitChecked holds both the configuration and catalog locks while checking
// the current repository guidance. The callback must not acquire either lock.
func (s Store) CommitChecked(ctx context.Context, proposal value.Map, check func() error) (value.Map, error) {
	return s.commit(ctx, proposal, check, nil)
}
func (s Store) commit(ctx context.Context, proposal value.Map, check func() error, r *receipt) (value.Map, error) {
	if err := s.validateProposal(proposal); err != nil {
		return nil, err
	}
	releaseHistory, e := configlayout.Write(ctx, s.locations, configlayout.Scopes(s.Repository, "")...)
	if e != nil {
		return nil, e
	}
	defer releaseHistory()
	unlock, e := storage.Lock(ctx, strings.TrimSuffix(s.Path, ".json")+".lock")
	if e != nil {
		return nil, e
	}
	defer unlock()
	m, e := s.read()
	if e != nil {
		return nil, e
	}
	if check != nil {
		if err := check(); err != nil {
			return nil, err
		}
	}
	var before string
	var reused []any
	var changed, recovered bool
	if r != nil {
		before = value.MustDigest(m)
		recovered, e = r.recover(before)
		if e != nil {
			return nil, e
		}
	}
	if !recovered {
		m, reused, changed, e = s.project(m, proposal)
		if e != nil {
			return nil, e
		}
		if r != nil && len(reused) > 0 {
			return nil, errors.New("preference request requires normalized changes")
		}
	}
	reused = append(append([]any{}, value.List(proposal["reused"])...), reused...)
	changes := value.Obj(proposal["changes"])
	if len(reused) > 0 {
		visible := map[string]bool{}
		for _, raw := range value.List(m["records"]) {
			item := value.Obj(raw)
			visible[value.String(item["id"])] = s.owned(item)
		}
		for _, entry := range reused {
			if !visible[value.String(value.Obj(entry)["id"])] {
				return nil, errors.New("preference reuse references an unavailable record")
			}
		}
	}
	if r != nil && !recovered {
		if err := r.begin(before, value.MustDigest(m)); err != nil {
			return nil, err
		}
	}
	if changed {
		if e = storage.Write(s.Path, m); e != nil {
			return nil, errors.Join(e, errors.New("preference write uncertain, inspect saved IDs before retrying"))
		}
	}
	saved, e := s.read()
	if e != nil || !value.Equal(saved, m) {
		return nil, errors.Join(e, errors.New("preference readback failed, inspect saved IDs before retrying"))
	}
	visible := []any{}
	for _, r := range value.List(saved["records"]) {
		if s.owned(value.Obj(r)) {
			visible = append(visible, r)
		}
	}
	result := value.Map{"repository": s.Repository, "revision": saved["revision"], "records": visible, "changes": value.Clone(changes), "reused": reused}
	confirmation, err := confirmation(result)
	if err != nil {
		return nil, err
	}
	result["confirmation"] = confirmation
	if r != nil {
		if r.data["state"] != "verified" {
			if err := r.save("verified"); err != nil {
				return nil, errors.Join(err, errors.New("preference receipt incomplete, reconcile with the same request ID"))
			}
		}
		result["recovered"] = recovered
	}
	return result, nil
}

// componentMatch implements Python fnmatchcase, whose bracket negation is !.
func componentMatch(pattern, name string) bool {
	var b strings.Builder
	b.WriteString("^")
	r := []rune(pattern)
	for i := 0; i < len(r); i++ {
		switch r[i] {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(r) && r[j] == '!' {
				j++
			}
			if j < len(r) && r[j] == ']' {
				j++
			}
			for j < len(r) && r[j] != ']' {
				j++
			}
			if j == len(r) {
				b.WriteString(`\[`)
				continue
			}
			part := strings.ReplaceAll(string(r[i+1:j]), "\\", `\\`)
			if strings.HasPrefix(part, "!") {
				part = "^" + part[1:]
			} else if strings.HasPrefix(part, "^") {
				part = "\\" + part
			}
			b.WriteString("[" + part + "]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(r[i])))
		}
	}
	b.WriteString("$")
	re, e := regexp.Compile(b.String())
	return e == nil && re.MatchString(name)
}
func Matches(selector value.Map, path string) bool {
	kind, pattern := value.String(selector["type"]), value.String(selector["path"])
	if kind == "file" {
		return path == pattern
	}
	if kind == "directory" {
		return pattern == "." || path == pattern || strings.HasPrefix(path, pattern+"/")
	}
	parts := strings.Split(path, "/")
	positions := map[int]bool{0: true}
	for _, component := range strings.Split(pattern, "/") {
		next := map[int]bool{}
		if component == "**" {
			// Every reachable suffix is contained in the earliest one.
			first := len(parts)
			for index := range positions {
				first = min(first, index)
			}
			for n := first; n <= len(parts); n++ {
				next[n] = true
			}
		} else {
			for index := range positions {
				if index < len(parts) && componentMatch(component, parts[index]) {
					next[index+1] = true
				}
			}
		}
		positions = next
		if len(positions) == 0 {
			return false
		}
	}
	return positions[len(parts)]
}
func TaskPaths(raw []any) ([]any, error) {
	unique := map[string]bool{}
	for _, v := range raw {
		if s, ok := v.(string); ok {
			if e := RelativePath(s, false); e != nil {
				return nil, e
			}
			unique[s] = true
		} else {
			m := value.Obj(v)
			if !keys(m, []string{"old_path", "new_path"}) {
				return nil, errors.New("paths require strings or rename pairs")
			}
			for _, k := range []string{"old_path", "new_path"} {
				s, ok := m[k].(string)
				if !ok {
					return nil, errors.New("rename path must be text")
				}
				if e := RelativePath(s, false); e != nil {
					return nil, e
				}
				unique[s] = true
			}
		}
	}
	paths := []string{}
	for p := range unique {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	result := []any{}
	for _, p := range paths {
		result = append(result, p)
	}
	return result, nil
}
func (s Store) Resolve(mode string, raw []any) (value.Map, error) {
	if mode != "implementation" && mode != "review" {
		return nil, errors.New("unknown preference mode")
	}
	paths, e := TaskPaths(raw)
	if e != nil {
		return nil, e
	}
	list, e := s.List()
	if e != nil {
		return nil, e
	}
	selected := []any{}
	for _, r := range value.List(list["records"]) {
		item := value.Obj(r)
		allowed := false
		for _, m := range value.List(item["applies_to"]) {
			allowed = allowed || m == mode
		}
		if !allowed {
			continue
		}
		scope := value.Obj(item["scope"])
		include, exclude := value.List(scope["include"]), value.List(scope["exclude"])
		matched := []any{}
		for _, raw := range paths {
			p := value.String(raw)
			yes := len(include) == 0
			for _, sel := range include {
				yes = yes || Matches(value.Obj(sel), p)
			}
			for _, sel := range exclude {
				if Matches(value.Obj(sel), p) {
					yes = false
					break
				}
			}
			if yes {
				matched = append(matched, p)
			}
		}
		if len(matched) > 0 || (len(paths) == 0 && len(include) == 0) {
			selected = append(selected, value.Map{"record": item, "paths": matched, "requires_condition": scope["condition"] != nil})
		}
	}
	return value.Map{"repository": s.Repository, "mode": mode, "paths": paths, "records": selected}, nil
}
func (s Store) Handoff(mode string, paths []any, conditionContext any, previous value.Map, decisions []any) (value.Map, error) {
	selection, e := s.Resolve(mode, paths)
	if e != nil {
		return nil, e
	}
	if raw, ok := previous["selection"]; ok && value.Obj(raw) == nil {
		return nil, errors.New("invalid prior selection")
	}
	oldSelection := value.Obj(previous["selection"])
	if raw, ok := oldSelection["records"]; ok && value.List(raw) == nil {
		return nil, errors.New("invalid prior records")
	}
	if raw, ok := previous["decisions"]; ok && value.List(raw) == nil {
		return nil, errors.New("invalid prior decisions")
	}
	same := oldSelection["repository"] == selection["repository"] && oldSelection["mode"] == mode && value.Equal(previous["condition_context"], conditionContext)
	oldRecords, oldDecisions, provided := map[string]value.Map{}, map[string]value.Map{}, map[string]value.Map{}
	for _, raw := range value.List(oldSelection["records"]) {
		m := value.Obj(raw)
		id := value.String(value.Obj(m["record"])["id"])
		if !value.Text(id) || oldRecords[id] != nil {
			return nil, errors.New("invalid or duplicate previous preference")
		}
		oldRecords[id] = m
	}
	for _, raw := range value.List(previous["decisions"]) {
		m := value.Obj(raw)
		id := value.String(m["id"])
		if !value.Text(id) || oldDecisions[id] != nil {
			return nil, errors.New("invalid or duplicate previous decision")
		}
		oldDecisions[id] = m
	}
	for _, raw := range decisions {
		m := value.Obj(raw)
		id := value.String(m["id"])
		if id == "" || provided[id] != nil {
			return nil, errors.New("duplicate or invalid condition decision")
		}
		provided[id] = m
	}
	retained, pending := []any{}, []any{}
	conditional := map[string]bool{}
	for _, raw := range value.List(selection["records"]) {
		m := value.Obj(raw)
		if m["requires_condition"] != true {
			continue
		}
		id := value.String(value.Obj(m["record"])["id"])
		conditional[id] = true
		decision := provided[id]
		if decision == nil && same && value.Equal(oldRecords[id], m) {
			decision = oldDecisions[id]
		}
		if decision == nil {
			pending = append(pending, m)
			continue
		}
		applicable, ok := decision["applicable"].(bool)
		dp := value.List(decision["paths"])
		valid := keys(decision, []string{"id", "applicable", "paths", "reason"}) && ok && dp != nil && value.Text(decision["reason"])
		allowed := map[string]bool{}
		for _, p := range value.List(m["paths"]) {
			allowed[value.String(p)] = true
		}
		seen := map[string]bool{}
		for _, p := range dp {
			path, ok := p.(string)
			if !ok || !allowed[path] || seen[path] {
				valid = false
			}
			seen[path] = true
		}
		if !applicable && len(dp) > 0 || applicable && len(allowed) > 0 && len(dp) == 0 {
			valid = false
		}
		if !valid {
			return nil, fmt.Errorf("condition decision %s requires applicability, scoped paths and reason", id)
		}
		retained = append(retained, value.Clone(decision))
	}
	for id := range provided {
		if !conditional[id] {
			return nil, errors.New("decision does not identify current conditional preference")
		}
	}
	return value.Map{"complete": len(pending) == 0, "handoff": value.Map{"selection": selection, "condition_context": value.Clone(conditionContext), "decisions": retained}, "pending": pending}, nil
}

// RemovalProposal binds the caller's observed revision to this repository.
// Commit checks the revision and ownership of every ID under the catalog lock.
func (s Store) RemovalProposal(input value.Map) (value.Map, error) {
	if !keys(input, []string{"revision", "ids"}) || len(value.List(input["ids"])) == 0 {
		return nil, errors.New("removal requires revision and nonempty ids")
	}
	return value.Map{"repository": s.Repository, "revision": input["revision"], "changes": value.Map{"remove": input["ids"]}}, nil
}
