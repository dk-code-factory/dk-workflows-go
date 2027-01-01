package feedback

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const evidenceContract = "dk-pr-evidence-v1"

func validateThreads(inline value.Map, repo, pr string) error {
	meta := value.Obj(inline["pullRequest"])
	for _, key := range []string{"number", "url", "state", "title", "description", "headRefName", "headRefOid", "headRepository", "baseRefName", "baseRefOid", "closingIssuesReferences", "isCrossRepository"} {
		if _, exists := meta[key]; !exists {
			return fmt.Errorf("missing PR metadata %s", key)
		}
	}
	_, text := meta["description"].(string)
	n := value.Int(meta["number"])
	threads := value.List(inline["threads"])
	if !text || !value.Text(meta["title"]) || !value.Text(meta["headRefOid"]) || !strings.EqualFold(value.String(meta["url"]), pr) || n < 1 || !value.Equal(meta["number"], n) || !strings.HasSuffix(pr, "/"+strconv.Itoa(n)) || threads == nil || !strings.EqualFold(value.String(inline["repository"]), repo) {
		return errors.New("invalid thread metadata")
	}
	seen := map[string]bool{}
	for _, raw := range threads {
		t := value.Obj(raw)
		id := value.String(t["id"])
		_, resolved := t["isResolved"].(bool)
		if id == "" || seen[id] || !resolved || value.List(t["comments"]) == nil {
			return errors.New("invalid thread identity, resolution or comments")
		}
		seen[id] = true
		for _, c := range value.List(t["comments"]) {
			if _, ok := value.Obj(c)["text"].(string); !ok || !value.Text(value.Obj(c)["reference"]) {
				return errors.New("invalid thread source")
			}
		}
	}
	anchor := ""
	if selection := value.Obj(inline["selection"]); selection != nil {
		anchor = value.String(selection["commentReference"])
		if anchor == "" {
			anchor = value.String(selection["reviewReference"])
		}
		if !threadAnchor.MatchString(anchor) {
			return errors.New("invalid thread selection")
		}
	}
	expected, err := threadView(meta, value.String(inline["repository"]), threads, anchor)
	if err != nil || !value.Equal(expected, inline) {
		return errors.New("thread selection, derived items or hashes disagree with snapshot")
	}
	return nil
}

func validateConversation(top value.Map, pr, head string) error {
	meta := value.Obj(top["pullRequest"])
	items, reviews, comments := value.List(top["items"]), value.List(top["reviews"]), value.List(top["comments"])
	unsigned := maps.Clone(top)
	delete(unsigned, "sha256")
	digest, err := snapshotHash(unsigned)
	if err != nil || top["sha256"] != digest || top["complete"] != true || !strings.EqualFold(value.String(meta["url"]), pr) || meta["headRefOid"] != head || reviews == nil || comments == nil || items == nil || !value.Equal(top["itemCount"], len(items)) || !value.Equal(top["reviewCount"], len(reviews)) || !value.Equal(top["commentCount"], len(comments)) || !value.Equal(items, append(append([]any{}, reviews...), comments...)) {
		return errors.New("conversation identity, counts, items or digest changed")
	}
	seen := map[string]bool{}
	for _, raw := range items {
		item := value.Obj(raw)
		id := value.String(item["reference"])
		if _, ok := item["text"].(string); !ok || id == "" || seen[id] {
			return errors.New("invalid conversation reference or text")
		}
		seen[id] = true
	}
	return nil
}

func (s Snapshots) pair(ctx context.Context, input value.Map, live bool) (value.Map, value.Map, error) {
	subject, err := tasks.Identity(s.Repository, s.PR)
	if err != nil {
		return nil, nil, err
	}
	pr := value.String(subject["pr"])
	_, repo, _ := strings.Cut(value.String(subject["repository"]), "/")
	var threads, top value.Map
	if raw, ok := input["threads"]; !ok && live {
		threads, err = s.Threads(ctx, nil)
	} else {
		threads, err = s.load("threads", value.Obj(raw))
	}
	if err != nil {
		return nil, nil, err
	}
	if err = validateThreads(threads, repo, pr); err != nil {
		return nil, nil, err
	}
	if raw, ok := input["conversation"]; !ok && live {
		top, err = s.Conversation(ctx, value.Map{"snapshot": threads})
	} else {
		top, err = s.load("conversation", value.Obj(raw))
	}
	if err != nil {
		return nil, nil, err
	}
	if err = validateConversation(top, pr, value.String(value.Obj(threads["pullRequest"])["headRefOid"])); err != nil {
		return nil, nil, err
	}
	return threads, top, nil
}

func readInstruction(path string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	data, _, err := storage.ReadRegular(resolved, snapshotLimit)
	return data, err
}

func (s Snapshots) Collect(ctx context.Context, input value.Map) (value.Map, error) {
	threads, top, err := s.pair(ctx, input, true)
	if err != nil {
		return nil, err
	}
	snapshots := value.Map{}
	for kind, snapshot := range map[string]value.Map{"threads": threads, "conversation": top} {
		snapshots[kind], err = s.save(kind, snapshot)
		if err != nil {
			return nil, err
		}
	}
	dir, err := s.allocate()
	if err != nil {
		return nil, err
	}
	sources := []any{}
	if raw, ok := input["instructions"]; ok && value.List(raw) == nil {
		return nil, errors.New("instruction paths must be an array")
	}
	for i, raw := range value.List(input["instructions"]) {
		if !value.Text(raw) {
			return nil, errors.New("instruction path required")
		}
		source := value.String(raw)
		if !filepath.IsAbs(source) {
			source = filepath.Join(s.Directory, source)
		}
		source, err = filepath.Abs(source)
		if err != nil {
			return nil, err
		}
		data, err := readInstruction(source)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, fmt.Sprintf("instructions-%d.txt", i))
		if err = storage.Atomic(path, data); err != nil {
			return nil, err
		}
		sources = append(sources, value.Map{"source": source, "path": path, "bytes": len(data), "sha256": value.Hash(data)})
	}
	subject, err := tasks.Identity(s.Repository, s.PR)
	if err != nil {
		return nil, err
	}
	header := value.Merge(subject, value.Map{"head": value.Obj(threads["pullRequest"])["headRefOid"], "contract": evidenceContract, "complete": true, "snapshots": snapshots})
	data, err := encoded(value.Merge(header, value.Map{"instructions": sources}))
	if err != nil || len(data) > snapshotLimit {
		return nil, errors.New("invalid or oversized PR handoff")
	}
	path := filepath.Join(dir, "evidence.json")
	if err = storage.Atomic(path, data); err != nil {
		return nil, err
	}
	return value.Merge(header, value.Map{"path": path, "sha256": value.Hash(data), "instructionCount": len(sources)}), nil
}

func (s Snapshots) Evidence(ctx context.Context, input value.Map, verify bool) (value.Map, error) {
	path := value.String(input["handoff"])
	if err := s.owned(path, "evidence.json"); err != nil {
		return nil, err
	}
	raw, mode, err := storage.ReadRegular(path, snapshotLimit)
	if err != nil || mode.Perm()&0077 != 0 || input["sha256"] != value.Hash(raw) {
		return nil, errors.New("missing or changed PR evidence handoff")
	}
	record, err := value.Object(raw)
	if err != nil {
		return nil, err
	}
	subject, err := tasks.Identity(s.Repository, s.PR)
	if err != nil || record["contract"] != evidenceContract || record["complete"] != true || record["repository"] != subject["repository"] || record["pr"] != subject["pr"] || !value.Text(input["head"]) || input["head"] != record["head"] || value.List(record["instructions"]) == nil {
		return nil, errors.New("PR evidence subject or head mismatch")
	}
	refs := value.Obj(record["snapshots"])
	for _, kind := range []string{"threads", "conversation"} {
		if value.Obj(refs[kind])["contract"] != artifact {
			return nil, errors.New("private snapshot receipt required")
		}
	}
	inline, top, err := s.pair(ctx, refs, false)
	if err != nil {
		return nil, err
	}
	if value.Obj(inline["pullRequest"])["headRefOid"] != record["head"] {
		return nil, errors.New("snapshot and handoff heads disagree")
	}
	if verify {
		current, conversation, err := s.pair(ctx, nil, true)
		if err != nil {
			return nil, err
		}
		delete(inline, "selection")
		if !value.Equal(current, inline) || !value.Equal(conversation, top) {
			return nil, errors.New("PR evidence changed; recollect before acceptance")
		}
	}
	for i, raw := range value.List(record["instructions"]) {
		row := value.Obj(raw)
		copyPath := filepath.Join(filepath.Dir(path), fmt.Sprintf("instructions-%d.txt", i))
		if row["path"] != copyPath || !filepath.IsAbs(value.String(row["source"])) {
			return nil, errors.New("invalid private instruction reference")
		}
		data, mode, err := storage.ReadRegular(copyPath, snapshotLimit)
		if err != nil || mode.Perm()&0077 != 0 || !value.Equal(row["bytes"], len(data)) || row["sha256"] != value.Hash(data) {
			return nil, errors.New("instruction artifact changed")
		}
		if verify {
			current, err := readInstruction(value.String(row["source"]))
			if err != nil || value.Hash(current) != row["sha256"] {
				return nil, errors.New("governing instruction changed")
			}
		}
	}
	if verify {
		return value.Map{"complete": true, "unchanged": true, "pr": record["pr"], "head": record["head"], "publicationAuthority": false}, nil
	}
	role := value.String(input["role"])
	if role != "decisions" && role != "feedback" {
		return nil, errors.New("feedback or decisions role required")
	}
	out := value.Map{"complete": true, "role": role, "pullRequest": inline["pullRequest"], "threads": inline["threads"], "conversation": top["items"], "instructions": record["instructions"]}
	if inline["selection"] != nil {
		out["selection"] = inline["selection"]
	}
	if role == "feedback" {
		refs := []any{}
		for _, item := range value.List(inline["items"]) {
			refs = append(refs, value.Obj(item)["reference"])
		}
		out["unresolvedReferences"] = refs
	}
	return out, nil
}
