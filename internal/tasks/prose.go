package tasks

import (
	"context"
	"errors"
	"regexp"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Bump the helper revision when candidate selection or completion rules change.
// Keep it in execution options so custom and bundled providers share freshness.
func proseContract() (value.Map, error) {
	doc, err := workflows.Assets.ReadFile("upstream/docs/prose-cleanup.md")
	if err != nil {
		return nil, err
	}
	return value.Map{"revision": 2, "document": value.Hash(doc)}, nil
}

var proseOID = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

func proseTree(ctx context.Context, dir, id string) (string, error) {
	if !proseOID.MatchString(id) {
		return "", errors.New("prose requires immutable commit IDs")
	}
	raw, err := Git(ctx, dir, "--no-replace-objects", "rev-parse", "--verify", id+"^{commit}")
	if err != nil || strings.TrimSpace(string(raw)) != id {
		return "", errors.New("prose commit unavailable or changed")
	}
	tree, err := Git(ctx, dir, "--no-replace-objects", "rev-parse", "--verify", id+"^{tree}")
	return strings.TrimSpace(string(tree)), err
}

func proseOptions(components value.Map) value.Map {
	options := value.Obj(components["options"])
	if nested := value.Obj(options["execution"]); nested != nil && options["prose_cleanup"] == nil {
		return nested
	}
	return options
}

func proseGoverning(c Capture) value.Map {
	copy := value.Obj(value.Clone(c.Components))
	inputs := value.Obj(copy["inputs"])
	delete(inputs, "prose_previous")
	git := value.Obj(inputs["git"])
	delete(git, "diff_sha256")
	for _, key := range []string{"trees", "commits"} {
		delete(value.Obj(git[key]), "head")
	}
	delete(proseOptions(copy), "prose_cleanup")
	return copy
}

func proseRequest(item value.Map) value.Map {
	r := value.Map{"tasks": []any{item}}
	if run := item["run"]; run != nil {
		r["run"] = run
	}
	return r
}

// ProseHandoff selects a content delta without starting work. The managed
// definition always keeps the original base and all governing inputs.
func (s *Store) ProseHandoff(ctx context.Context, item value.Map, key, head string) (value.Map, error) {
	manifest, err := s.Read()
	if err != nil {
		return nil, err
	}
	entries := value.Obj(manifest["entries"])
	if key != "" {
		if len(item) != 0 || head == "" {
			return nil, errors.New("saved prose handoff requires only key and current head")
		}
		item = value.Obj(value.Obj(entries[key])["managed"])
	} else if head != "" {
		return nil, errors.New("explicit prose descriptor owns its head")
	}
	item = value.Obj(value.Clone(item))
	d := value.Obj(item["definition"])
	source := value.Obj(d["git"])
	if source == nil || taskKind(item) != "task" && taskKind(item) != "finalizer" && !(taskKind(item) == "skill" && item["selection"] == "finalizers") || source["history"] != nil && source["history"] != false {
		return nil, errors.New("prose requires a managed content-only Git definition")
	}
	for field := range source {
		switch field {
		case "target", "base", "head", "checkout", "head_sensitive", "history":
		default:
			return nil, errors.New("unknown prose Git field")
		}
	}
	if key != "" {
		source["head"] = head
	}
	options, inputs := value.Obj(d["options"]), value.Obj(d["inputs"])
	if options == nil || inputs == nil {
		return nil, errors.New("explicit prose options and inputs required")
	}
	contract, err := proseContract()
	if err != nil {
		return nil, err
	}
	options["prose_contract"] = contract
	delete(options, "prose_cleanup")
	delete(inputs, "prose_previous")
	spec, err := s.taskDefinition(ctx, item, false)
	if err != nil {
		return nil, err
	}
	dir := value.String(source["checkout"])
	trees := map[string]string{}
	for _, field := range []string{"target", "base", "head"} {
		trees[field], err = proseTree(ctx, dir, value.String(source[field]))
		if err != nil {
			return nil, err
		}
	}
	current, err := CaptureSpec(ctx, spec)
	if err != nil {
		return nil, err
	}
	if key != "" && key != current.Key {
		return nil, errors.New("saved prose identity changed")
	}
	for pendingKey, raw := range entries {
		prior := value.Obj(raw)
		if prior["claim"] != nil && value.Obj(value.Obj(prior["components"])["task"])["id"] == value.Obj(current.Components["task"])["id"] {
			saved := value.Obj(prior["managed"])
			if saved == nil {
				return nil, errors.New("pending prose assignment lacks retained definition")
			}
			return value.Map{"action": "recover_required", "key": pendingKey, "claim": prior["claim"], "reason": "Reconcile the original execution before selecting new candidates.", "request": proseRequest(saved)}, nil
		}
	}
	baseline := value.String(source["base"])
	head = value.String(source["head"])
	mode := "full"
	var previous any
	entry := value.Obj(entries[current.Key])
	if entry != nil && entry["managed"] == nil {
		return nil, errors.New("prior prose assignment lacks retained definition")
	}
	if entry["result"] != nil {
		saved, err := s.Saved(entry)
		if err != nil {
			return nil, err
		}
		if current.Cacheable && value.Equal(current.Components["instruction_policy"], value.Obj(entry["components"])["instruction_policy"]) {
			_, prior, err := s.savedTask(ctx, current.Key, entry)
			if err != nil {
				return nil, err
			}
			status := s.Describe(prior, entry)
			if value.Equal(proseGoverning(current), proseGoverning(prior)) && status["analysis_complete"] == true {
				retained := value.Obj(value.Clone(entry["managed"]))
				old := value.Obj(retained["definition"])
				for _, field := range []string{"checklist", "required", "cacheable"} {
					delete(old, field)
					if v, ok := d[field]; ok {
						old[field] = v
					}
				}
				if value.Obj(status["checklist"])["accepted"] != true || !value.Equal(current.TaskContract, prior.TaskContract) {
					return value.Map{"action": "recheck", "key": current.Key, "reason": "Finish completion checks on the retained analysis.", "request": proseRequest(retained)}, nil
				}
				if status["reusable"] == true {
					baseline = value.String(value.Obj(value.Obj(saved["normalized"])["prose_cleanup"])["output"])
					tree, err := proseTree(ctx, dir, baseline)
					if err != nil {
						return nil, err
					}
					previous = status["result"]
					if tree == trees["head"] {
						return value.Map{"action": "reuse", "key": current.Key, "result": previous, "output": baseline, "patch": "", "request": proseRequest(retained)}, nil
					}
					mode = "delta"
					inputs["prose_previous"] = previous
				}
			}
		}
	}
	options["prose_cleanup"] = value.Map{"baseline": baseline, "head": head}
	patch, err := ProsePatch(ctx, dir, baseline, head)
	if err != nil {
		return nil, err
	}
	return value.Map{"action": "prepare", "mode": mode, "baseline": baseline, "head": head, "previous": previous, "patch": patch, "request": proseRequest(item)}, nil
}

func validateProseReport(ctx context.Context, c Capture, report value.Map) error {
	raw, ok := proseOptions(c.Components)["prose_cleanup"]
	if !ok {
		return nil
	}
	checkout := value.String(c.Provenance["checkout"])
	head := value.String(value.Obj(c.Provenance["commits"])["head"])
	legacy := value.Equal(value.Obj(proseOptions(c.Components)["prose_contract"])["revision"], 1)
	return validateProseOutput(ctx, checkout, head, value.Obj(raw), report, legacy)
}

// ProsePatch returns the same candidate diff for configured and direct passes.
func ProsePatch(ctx context.Context, dir, baseline, head string) (string, error) {
	return ScopedProsePatch(ctx, dir, baseline, head, nil)
}

// ScopedProsePatch treats selected paths literally. An explicit empty scope
// must never become a request for the entire patch.
func ScopedProsePatch(ctx context.Context, dir, baseline, head string, paths *[]string) (string, error) {
	if !proseOID.MatchString(baseline) || !proseOID.MatchString(head) {
		return "", errors.New("immutable prose candidates required")
	}
	args := []string{"--no-replace-objects", "--literal-pathspecs", "diff", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv", "--no-relative", "--no-renames", "--submodule=short", baseline, head, "--"}
	if paths != nil {
		if len(*paths) == 0 {
			return "", nil
		}
		args = append(args, (*paths)...)
	}
	patch, err := Git(ctx, dir, args...)
	return strings.ToValidUTF8(string(patch), "�"), err
}

// ValidateProseOutput checks committed scope. Meaning and syntax still need
// independent review against the supplied candidate patch.
func ValidateProseOutput(ctx context.Context, dir, baseline, head string, report value.Map) error {
	return validateProseOutput(ctx, dir, head, value.Map{"baseline": baseline, "head": head}, report, false)
}

func validateProseOutput(ctx context.Context, dir, head string, expected, report value.Map, legacy bool) error {
	actual := value.Obj(report["prose_cleanup"])
	if len(expected) != 2 || len(actual) != 3 || actual["baseline"] != expected["baseline"] || actual["head"] != expected["head"] || actual["head"] != head {
		return errors.New("prose report does not match assigned commits")
	}
	for _, name := range []string{"changed_locations", "validation", "unresolved_ambiguities", "reference_verification_limits"} {
		if list, ok := report[name].([]any); !ok || name == "validation" && len(list) == 0 {
			return errors.New("missing prose evidence: " + name)
		}
	}

	for _, field := range []string{"baseline", "head", "output"} {
		tree, err := proseTree(ctx, dir, value.String(actual[field]))
		if err != nil {
			return err
		}
		if field == "output" {
			live, err := Git(ctx, dir, "--no-replace-objects", "rev-parse", "--verify", "HEAD^{tree}")
			if err != nil || strings.TrimSpace(string(live)) != tree {
				return errors.New("prose output differs from current committed tree")
			}
		}
	}
	if legacy {
		return nil
	}
	for _, entry := range value.List(report["validation"]) {
		if !value.Text(entry) && len(value.Obj(entry)) == 0 {
			return errors.New("empty prose validation evidence")
		}
	}
	output := value.String(actual["output"])
	if output == head {
		return nil
	}
	return checkProsePaths(ctx, dir, value.String(actual["baseline"]), head, output, value.List(report["changed_locations"]))
}

func checkProsePaths(ctx context.Context, dir, baseline, head, output string, locations []any) error {
	candidates, err := Git(ctx, dir, "--no-replace-objects", "diff", "--name-only", "-z", "--no-relative", "--no-renames", "--no-ext-diff", "--no-textconv", "--diff-filter=AM", baseline, head, "--")
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, path := range strings.Split(string(candidates), "\x00") {
		if path != "" {
			allowed[path] = true
		}
	}
	delta, err := Git(ctx, dir, "--no-replace-objects", "diff", "--raw", "-z", "--no-relative", "--no-renames", "--no-ext-diff", "--no-textconv", head, output, "--")
	if err != nil {
		return err
	}
	if len(delta) == 0 {
		return errors.New("a prose no-op must reference the input head")
	}
	if len(locations) == 0 {
		return errors.New("prose edits require changed locations")
	}
	fields := strings.Split(strings.TrimSuffix(string(delta), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return errors.New("incomplete prose output diff")
	}
	for i := 0; i < len(fields); i += 2 {
		meta := strings.Fields(fields[i])
		if !allowed[fields[i+1]] || len(meta) != 5 || meta[4] != "M" || meta[0] != ":"+meta[1] || (meta[1] != "100644" && meta[1] != "100755") {
			return errors.New("prose output must modify only candidate files and preserve their modes")
		}
	}
	return nil
}
