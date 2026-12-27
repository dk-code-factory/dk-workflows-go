package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IntegrationSource is supplied by a live controller observation. Reobserve
// must verify lifecycle, permissions and these exact refs before each effect.
type IntegrationSource struct{ Head, Target, Evidence string }
type IntegrationFile struct {
	Mode string `json:"mode"`
	Blob string `json:"blob"`
}
type IntegrationChange struct {
	Path                  string `json:"path"`
	Before, After         IntegrationFile
	BeforeHash, AfterHash string
	BeforeMode, AfterMode uint32
}
type IntegrationConflict struct {
	Path               string `json:"path"`
	Base, Ours, Theirs IntegrationFile
}
type IntegrationRepairProof struct {
	Assignment       string
	Native           value.Map
	Report           string
	Decisions, Setup string
	Output           string
	Mode             uint32
	Delete           bool
}
type IntegrationPlan struct {
	Version                                                                     int `json:"version"`
	ID, Ours, Theirs, Target, Base, Commit, Tree, WorkTree, IndexTree, Evidence string
	Before, After                                                               WorkspaceSnapshot
	Changes                                                                     []IntegrationChange
	Conflicts                                                                   []IntegrationConflict
	Previous                                                                    string
	ConflictKind                                                                string
	RepairEvidence                                                              map[string]string
	RepairModes                                                                 map[string]uint32
	RepairProofs                                                                map[string]IntegrationRepairProof
	OwnershipBefore, ReceiptBefore                                              string
	RepairOutputs                                                               map[string]IntegrationFile
	RepairHistory                                                               []string `json:",omitempty"`
	ForeignPreserved                                                            []string
	Directories                                                                 map[string]IntegrationDirectory `json:",omitempty"`
	Parents                                                                     map[string]string
}
type IntegrationResult struct {
	ID, State, Head string
	Changed         []string
	Conflicts       []IntegrationConflict
}
type IntegrationGate func(context.Context, IntegrationPlan, string) error

// IntegrationConflictError identifies retained independently attributable repair
// work. Repeated observations return the same plan rather than a new assignment.
type IntegrationConflictError struct{ Plan IntegrationPlan }

func (e *IntegrationConflictError) Error() string {
	return "external integration requires bounded semantic repair: " + e.Plan.ID
}

type integrationRecord struct {
	Version        int
	Plan           IntegrationPlan
	State          string
	Error          string `json:",omitempty"`
	Resolutions    map[string]IntegrationFile
	RepairEvidence map[string]string
	RepairModes    map[string]uint32
	RepairDigest   string
	RepairProofs   map[string]IntegrationRepairProof
	SupersededFrom string `json:",omitempty"`
	AfterParents   map[string]string
}

func controllerGit(ctx context.Context, directory, index string, input []byte, args ...string) ([]byte, error) {
	if err := workspaceEnvironment(); err != nil {
		return nil, err
	}
	return tasks.ControllerGit(ctx, directory, index, input, args...)
}
func integrationTree(ctx context.Context, dir, tree string) (map[string]IntegrationFile, error) {
	raw, err := workspaceGit(ctx, dir, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return nil, err
	}
	result := map[string]IntegrationFile{}
	for _, record := range bytes.Split(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, path, ok := bytes.Cut(record, []byte{'\t'})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 3 || !safeWorkspacePath(string(path)) || len(result) >= 100000 {
			return nil, errors.New("invalid or excessive integration tree")
		}
		if fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000") {
			return nil, errors.New("integration supports bounded regular files only")
		}
		result[string(path)] = IntegrationFile{fields[0], fields[2]}
	}
	return result, nil
}
func integrationBlob(ctx context.Context, dir string, f IntegrationFile) ([]byte, error) {
	if f.Blob == "" {
		return nil, nil
	}
	if !oid.MatchString(f.Blob) {
		return nil, errors.New("invalid integration blob")
	}
	raw, err := workspaceGit(ctx, dir, "cat-file", "-s", f.Blob)
	if err != nil {
		return nil, err
	}
	size, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || size < 0 || size > 8<<20 {
		return nil, errors.New("integration blob exceeds bound")
	}
	return workspaceGit(ctx, dir, "cat-file", "blob", f.Blob)
}

// IntegrationContent reads one bounded blob/mode endpoint for trusted Go
// controllers, including conflict originals and planned integration postimages.
// It grants no model capability and does not establish retention or membership.
func (w *Workspace) IntegrationContent(ctx context.Context, file IntegrationFile) ([]byte, error) {
	r, err := w.load()
	if err != nil {
		return nil, err
	}
	return integrationBlob(ctx, r.Directory, file)
}
func integrationMode(f IntegrationFile) uint32 {
	if f.Blob == "" {
		return 0
	}
	if f.Mode == "100755" {
		return 0755
	}
	return 0644
}
func integrationFileState(ctx context.Context, dir string, f IntegrationFile) (FileState, error) {
	if f.Blob == "" {
		return FileState{Kind: "missing"}, nil
	}
	b, err := integrationBlob(ctx, dir, f)
	if f.Mode == "120000" {
		return FileState{Kind: "symlink", Hash: value.Hash(b)}, err
	}
	return FileState{Kind: "file", Hash: value.Hash(b), Executable: f.Mode == "100755"}, err
}
func treePaths(a, b map[string]IntegrationFile) []string {
	all := map[string]bool{}
	for p := range a {
		all[p] = true
	}
	for p := range b {
		all[p] = true
	}
	paths := []string{}
	for p := range all {
		if a[p] != b[p] {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths
}
func (w *Workspace) integrationPath(id string) string {
	return filepath.Join(w.root, "integrations", id+".json")
}
func (w *Workspace) saveIntegration(record integrationRecord) error {
	return storage.Write(w.integrationPath(record.Plan.ID), record)
}
func (w *Workspace) loadIntegration(id string) (integrationRecord, error) {
	var record integrationRecord
	raw, err := os.ReadFile(w.integrationPath(id))
	if err != nil {
		return record, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(&record); err != nil {
		return record, err
	}
	var trailing any
	if err = d.Decode(&trailing); err != io.EOF {
		return record, errors.New("damaged integration record suffix")
	}
	if record.Version != 1 || record.Plan.Version != 1 || record.Plan.ID != id || !workspaceDigest.MatchString(id) {
		return record, errors.New("damaged integration record")
	}
	plan := record.Plan
	if record.AfterParents != nil {
		if len(record.AfterParents) != len(plan.Parents) {
			return record, errors.New("incomplete integration parent postimage")
		}
		for path := range plan.Parents {
			if _, ok := record.AfterParents[path]; !ok {
				return record, errors.New("integration parent postimage scope changed")
			}
		}
	}
	if record.State == "applied" && record.AfterParents == nil {
		return record, errors.New("missing applied integration parent evidence")
	}
	if !oid.MatchString(plan.Ours) || !oid.MatchString(plan.Theirs) || !oid.MatchString(plan.Target) || !workspaceDigest.MatchString(plan.Evidence) || !workspaceDigest.MatchString(plan.OwnershipBefore) || plan.Before.Head != plan.Ours || plan.Before.Ref != "refs/heads/dk-workflows/"+w.id || plan.Before.Files == nil || plan.Before.Staged == nil || plan.Changes == nil || plan.Conflicts == nil || plan.Parents == nil || plan.ForeignPreserved == nil || len(plan.Changes) > 256 || len(plan.Conflicts) > 32 {
		return record, errors.New("incomplete integration original evidence")
	}
	if record.State != "conflict" && record.State != "resolved" && !(record.State == "superseded" && len(plan.Conflicts) > 0) {
		if !oid.MatchString(plan.Commit) || !oid.MatchString(plan.Tree) || !oid.MatchString(plan.WorkTree) || !oid.MatchString(plan.IndexTree) || plan.After.Files == nil || plan.After.Staged == nil || plan.After.Head != plan.Commit || plan.After.Ref != plan.Before.Ref {
			return record, errors.New("incomplete integration postimage")
		}
	}
	seen := map[string]bool{}
	for _, change := range plan.Changes {
		if !safeWorkspacePath(change.Path) || seen[change.Path] || change.BeforeMode & ^uint32(0777) != 0 || change.AfterMode & ^uint32(0777) != 0 {
			return record, errors.New("invalid integration effect")
		}
		seen[change.Path] = true
	}
	plan.ID = ""
	if value.MustDigest(plan) != id {
		return record, errors.New("integration intent changed")
	}
	if record.State == "superseded" && record.SupersededFrom != "conflict" && record.SupersededFrom != "resolved" && record.SupersededFrom != "prepared" && record.SupersededFrom != "not-applied" {
		return record, errors.New("missing no-effect supersession provenance")
	}
	switch record.State {
	case "prepared", "applying", "applied", "not-applied", "conflict", "resolved", "uncertain", "failed", "superseded":
	default:
		return record, errors.New("unsupported integration disposition")
	}
	if record.State == "resolved" || record.SupersededFrom == "resolved" || record.RepairDigest != "" {
		if record.Resolutions == nil || record.RepairEvidence == nil || record.RepairModes == nil || record.RepairProofs == nil || len(record.RepairProofs) != len(record.Plan.Conflicts) || len(record.RepairModes) != len(record.Plan.Conflicts) || len(record.Resolutions) != len(record.Plan.Conflicts) || len(record.RepairEvidence) != len(record.Plan.Conflicts) || record.RepairDigest != value.MustDigest(value.Map{"resolutions": record.Resolutions, "evidence": record.RepairEvidence, "modes": record.RepairModes, "proofs": record.RepairProofs}) {
			return record, errors.New("damaged accepted integration repair")
		}
	}
	return record, nil
}

func mergeIntegration(ctx context.Context, dir, ours, theirs string) (string, []IntegrationConflict, error) {
	config, configErr := workspaceGit(ctx, dir, "config", "--null", "--list")
	if configErr != nil {
		return "", nil, configErr
	}
	for _, entry := range bytes.Split(config, []byte{0}) {
		key, setting, _ := bytes.Cut(entry, []byte{'\n'})
		name := strings.ToLower(string(key))
		if strings.HasPrefix(name, "merge.") && strings.HasSuffix(name, ".driver") && len(bytes.TrimSpace(setting)) > 0 {
			return "", nil, errors.New("configured external Git merge drivers require a supported controller; no driver command was run")
		}
	}
	raw, err := controllerGit(ctx, dir, "", nil, "merge-tree", "--write-tree", "--messages", "-z", ours, theirs)
	parts := bytes.Split(raw, []byte{0})
	if len(parts) == 0 || !oid.Match(parts[0]) {
		return "", nil, errors.Join(err, errors.New("merge-tree did not provide complete evidence"))
	}
	tree := string(parts[0])
	conflicts := []IntegrationConflict{}
	byPath := map[string]*IntegrationConflict{}
	for _, part := range parts[1:] {
		if len(part) == 0 {
			break
		}
		header, path, ok := bytes.Cut(part, []byte{'\t'})
		if !ok {
			return "", nil, errors.Join(err, errors.New("malformed merge conflict"))
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || !safeWorkspacePath(string(path)) || !oid.MatchString(fields[1]) {
			return "", nil, errors.New("invalid merge conflict evidence")
		}
		p := string(path)
		c := byPath[p]
		if c == nil {
			c = &IntegrationConflict{Path: p}
			byPath[p] = c
		}
		f := IntegrationFile{fields[0], fields[1]}
		switch fields[2] {
		case "1":
			c.Base = f
		case "2":
			c.Ours = f
		case "3":
			c.Theirs = f
		default:
			return "", nil, errors.New("unknown conflict stage")
		}
	}
	names := []string{}
	for p := range byPath {
		names = append(names, p)
	}
	sort.Strings(names)
	if len(names) > 32 {
		return "", nil, errors.New("integration conflict scope exceeds 32 paths; subdivide controller work")
	}
	for _, p := range names {
		conflicts = append(conflicts, *byPath[p])
	}
	if err != nil && len(conflicts) == 0 {
		return "", nil, err
	}
	return tree, conflicts, nil
}
func integrationCommit(ctx context.Context, dir, tree string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	raw, err := controllerGit(ctx, dir, "", []byte("Integrate external branch changes\n"), args...)
	id := strings.TrimSpace(string(raw))
	if err == nil && !oid.MatchString(id) {
		err = errors.New("invalid integration commit")
	}
	return id, err
}
func integrationIndexTree(ctx context.Context, dir, index, head string, files map[string]IntegrationFile) (string, error) {
	if !oid.MatchString(head) {
		return "", errors.New("integration index requires an exact admitted object identity")
	}
	if _, err := controllerGit(ctx, dir, index, nil, "read-tree", head); err != nil {
		return "", err
	}
	paths := []string{}
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var input bytes.Buffer
	for _, p := range paths {
		f := files[p]
		mode, blob := f.Mode, f.Blob
		if blob == "" {
			mode = "0"
			blob = strings.Repeat("0", len(head))
		}
		fmt.Fprintf(&input, "%s %s\t%s%c", mode, blob, p, 0)
	}
	if _, err := controllerGit(ctx, dir, index, input.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	raw, err := controllerGit(ctx, dir, index, nil, "write-tree")
	return strings.TrimSpace(string(raw)), err
}

func (p IntegrationPlan) matchesOwnership(r workspaceRecord) bool {
	return r.Expected != nil && r.Receipt == p.ReceiptBefore && value.MustDigest(*r.Expected) == p.OwnershipBefore
}

// PlanIntegration computes physical three-way merges without touching the active
// index, working files or ref. Dirty owned bytes form a separate overlay; they
// never enter a published merge commit. Foreign dirty paths are preserved and
// must be disjoint from all effects. The fixed limits bound semantic work.
func (w *Workspace) PlanIntegration(ctx context.Context, source IntegrationSource) (IntegrationPlan, error) {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return IntegrationPlan{}, err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return IntegrationPlan{}, err
	}
	if r.Integration != "" {
		record, err := w.loadIntegration(r.Integration)
		if err != nil {
			return IntegrationPlan{}, err
		}
		if record.State == "prepared" || record.State == "not-applied" {
			if record.Plan.Theirs == source.Head && record.Plan.Target == source.Target && record.Plan.Evidence == source.Evidence && record.Plan.matchesOwnership(r) {
				return record.Plan, nil
			}
			current, e := inspectWorkspaceWithModes(ctx, r.Directory, &record.Plan.Before)
			if e != nil || !value.Equal(current, record.Plan.Before) {
				return record.Plan, errors.Join(e, errors.New("changed source or ownership cannot replace unresolved integration effects"))
			}
			record.State = "not-applied"
			record.Error = "source or ownership changed before dispatch; original exact preimage observed"
			if e = w.saveIntegration(record); e != nil {
				return record.Plan, e
			}
		}
		if record.State != "applied" && record.State != "not-applied" && record.State != "resolved" && record.State != "superseded" {
			return record.Plan, errors.New("pending integration requires reconciliation before another attempt")
		}
	}
	if err = w.verifyIdentity(ctx, r); err != nil {
		return IntegrationPlan{}, err
	}
	before, err := inspectWorkspaceWithModes(ctx, r.Directory, r.Expected)
	if err != nil {
		return IntegrationPlan{}, err
	}
	// Integration effects bind full ordinary permission modes, including group
	// bits that the legacy workspace snapshot intentionally did not record.
	legacyBefore := before
	legacyBefore.Files = map[string]FileState{}
	for p, f := range before.Files {
		legacyBefore.Files[p] = f
		if f.Kind == "file" {
			info, e := os.Lstat(filepath.Join(r.Directory, p))
			if e != nil {
				return IntegrationPlan{}, e
			}
			mode := uint32(info.Mode().Perm())
			f.Mode = &mode
			before.Files[p] = f
		}
	}
	if before.Head != r.Base || before.Ref != r.Branch {
		return IntegrationPlan{}, errors.New("unexpected workspace ref movement")
	}
	if !oid.MatchString(source.Head) || !oid.MatchString(source.Target) || !workspaceDigest.MatchString(source.Evidence) {
		return IntegrationPlan{}, errors.New("complete current integration source required")
	}
	plan := IntegrationPlan{Version: 1, Ours: before.Head, Theirs: source.Head, Target: source.Target, Evidence: source.Evidence, Before: before, Previous: r.Integration, Changes: []IntegrationChange{}, Conflicts: []IntegrationConflict{}, OwnershipBefore: value.MustDigest(*r.Expected), ReceiptBefore: r.Receipt, ForeignPreserved: []string{}}
	repairs := []integrationRecord{}
	for id, depth := r.Integration, 0; id != ""; depth++ {
		if depth >= 100000 {
			return plan, errors.New("integration repair history exceeds bound")
		}
		record, e := w.loadIntegration(id)
		if e != nil {
			return plan, e
		}
		if record.State == "applied" || record.State == "superseded" || record.Plan.Ours != plan.Ours || record.Plan.Theirs != plan.Theirs || record.Plan.Target != plan.Target || record.Plan.Evidence != plan.Evidence || record.Plan.OwnershipBefore != plan.OwnershipBefore || record.Plan.ReceiptBefore != plan.ReceiptBefore {
			break
		}
		if record.State == "resolved" {
			repairs = append(repairs, record)
		}
		id = record.Plan.Previous
	}
	foreign, err := w.protectedForeignPaths(ctx, r)
	if err != nil {
		return plan, err
	}
	for _, p := range changedWorkspacePaths(*r.Expected, legacyBefore) {
		foreign[p] = true
	}
	for p := range foreign {
		plan.ForeignPreserved = append(plan.ForeignPreserved, p)
	}
	sort.Strings(plan.ForeignPreserved)
	checkForeign := func(paths []string) error {
		for _, path := range paths {
			for protected := range foreign {
				if integrationPathsOverlap(path, protected) {
					return fmt.Errorf("integration conflicts with foreign path %s", protected)
				}
			}
		}
		return nil
	}
	workingModes := map[string]uint32{}
	resolve := func(kind, tree string, conflicts []IntegrationConflict) (string, []IntegrationConflict, error) {
		plan.ConflictKind = kind
		for _, conflict := range conflicts {
			if err := checkForeign([]string{conflict.Path}); err != nil {
				return "", nil, err
			}
		}
		if len(conflicts) == 0 {
			return tree, conflicts, nil
		}
		for _, record := range repairs {
			if record.Plan.ConflictKind != kind || !value.Equal(conflicts, record.Plan.Conflicts) {
				continue
			}
			temp, e := os.MkdirTemp(w.root, "repair-index-")
			if e != nil {
				return "", nil, e
			}
			defer os.RemoveAll(temp)
			resolved, e := integrationIndexTree(ctx, r.Directory, filepath.Join(temp, "index"), tree, record.Resolutions)
			if e != nil {
				return "", nil, e
			}
			plan.RepairHistory = append(plan.RepairHistory, record.Plan.ID)
			plan.RepairEvidence, plan.RepairModes, plan.RepairProofs, plan.RepairOutputs = record.RepairEvidence, record.RepairModes, record.RepairProofs, record.Resolutions
			if kind != "index" {
				for path, mode := range record.RepairModes {
					workingModes[path] = mode
				}
			}
			return resolved, []IntegrationConflict{}, nil
		}
		return tree, conflicts, nil
	}
	// Integrate head and base movement, preserving both original DAGs. Already
	// reachable heads require no ref or file effect.
	merged := before.Head
	for sourceIndex, theirs := range []string{source.Head, source.Target} {
		if _, err = workspaceGit(ctx, r.Directory, "merge-base", "--is-ancestor", theirs, merged); err == nil {
			continue
		}
		base, baseErr := workspaceGit(ctx, r.Directory, "merge-base", merged, theirs)
		if baseErr != nil {
			return plan, baseErr
		}
		plan.Base = strings.TrimSpace(string(base))
		tree, conflicts, e := mergeIntegration(ctx, r.Directory, merged, theirs)
		if e == nil {
			kind := "head"
			if sourceIndex == 1 {
				kind = "target"
			}
			tree, conflicts, e = resolve(kind, tree, conflicts)
		}
		if e != nil {
			return plan, e
		}
		if len(conflicts) > 0 {
			plan.Conflicts = conflicts
			plan.Tree = tree
			break
		}
		if _, e = workspaceGit(ctx, r.Directory, "merge-base", "--is-ancestor", merged, theirs); e == nil {
			merged = theirs
		} else {
			merged, e = integrationCommit(ctx, r.Directory, tree, merged, theirs)
			if e != nil {
				return plan, e
			}
		}
	}
	plan.Commit = merged
	if len(plan.Conflicts) > 0 {
		return w.retainIntegrationPlan(ctx, &r, plan, "conflict")
	}
	plan.Tree, err = Resolve(ctx, r.Directory, merged, "tree")
	if err != nil {
		return plan, err
	}
	original, err := integrationTree(ctx, r.Directory, before.Head)
	if err != nil {
		return plan, err
	}
	next, err := integrationTree(ctx, r.Directory, plan.Tree)
	if err != nil {
		return plan, err
	}
	owned := map[string]bool{}
	for _, p := range r.Owned {
		owned[p] = true
	}
	overlays := map[string]IntegrationFile{}
	staged := map[string]IntegrationFile{}
	for p, state := range before.Files {
		expected := r.Expected.Files[p]
		if !owned[p] || foreign[p] {
			continue
		}
		if !value.Equal(state.Index, expected.Index) {
			return plan, errors.New("owned index changed outside accepted effects")
		}
		f := original[p]
		originalState, e := integrationFileState(ctx, r.Directory, f)
		if e != nil {
			return plan, e
		}
		if state.Kind == originalState.Kind && state.Hash == originalState.Hash && state.Executable == originalState.Executable {
			continue
		}
		if state.Kind == "missing" {
			overlays[p] = IntegrationFile{}
			continue
		}
		if state.Kind != "file" {
			return plan, errors.New("unsupported owned integration overlay")
		}
		raw, _, e := storage.ReadRegular(filepath.Join(r.Directory, p), 8<<20)
		if e != nil {
			return plan, e
		}
		blob, e := controllerGit(ctx, r.Directory, "", raw, "hash-object", "-w", "--stdin")
		if e != nil {
			return plan, e
		}
		mode := "100644"
		if state.Executable {
			mode = "100755"
		}
		overlays[p] = IntegrationFile{mode, strings.TrimSpace(string(blob))}
	}
	for p := range before.Staged {
		if owned[p] && !foreign[p] {
			state := before.Files[p]
			if len(state.Index) == 0 {
				staged[p] = IntegrationFile{}
			} else {
				fields := strings.Fields(state.Index[0])
				if len(fields) != 4 || fields[3] != "0" || fields[0] != "H" {
					return plan, errors.New("unsupported owned index flags")
				}
				staged[p] = IntegrationFile{fields[1], fields[2]}
			}
		}
	}
	tmp, err := os.MkdirTemp(w.root, "integration-index-")
	if err != nil {
		return plan, err
	}
	defer os.RemoveAll(tmp)
	overlayMerge := func(files map[string]IntegrationFile) (string, []IntegrationConflict, error) {
		if len(files) == 0 {
			return plan.Tree, []IntegrationConflict{}, nil
		}
		tree, e := integrationIndexTree(ctx, r.Directory, filepath.Join(tmp, "index"), before.Head, files)
		if e != nil {
			return "", nil, e
		}
		commit, e := integrationCommit(ctx, r.Directory, tree, before.Head)
		if e != nil {
			return "", nil, e
		}
		return mergeIntegration(ctx, r.Directory, commit, merged)
	}
	plan.WorkTree, plan.Conflicts, err = overlayMerge(overlays)
	if err == nil {
		plan.WorkTree, plan.Conflicts, err = resolve("working", plan.WorkTree, plan.Conflicts)
	}
	if err != nil {
		return plan, err
	}
	if len(plan.Conflicts) > 0 {
		return w.retainIntegrationPlan(ctx, &r, plan, "conflict")
	}
	plan.IndexTree, plan.Conflicts, err = overlayMerge(staged)
	if err == nil {
		plan.IndexTree, plan.Conflicts, err = resolve("index", plan.IndexTree, plan.Conflicts)
	}
	if err != nil {
		return plan, err
	}
	if len(plan.Conflicts) > 0 {
		return w.retainIntegrationPlan(ctx, &r, plan, "conflict")
	}
	working, err := integrationTree(ctx, r.Directory, plan.WorkTree)
	if err != nil {
		return plan, err
	}
	index, err := integrationTree(ctx, r.Directory, plan.IndexTree)
	if err != nil {
		return plan, err
	}
	pathsMap := map[string]bool{}
	for _, p := range treePaths(original, next) {
		pathsMap[p] = true
	}
	for _, p := range treePaths(original, working) {
		if overlays[p] != working[p] {
			pathsMap[p] = true
		}
	}
	paths := []string{}
	for p := range pathsMap {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if err := checkForeign(paths); err != nil {
		return plan, err
	}
	if len(paths) > 256 {
		return plan, errors.New("integration effects exceed 256 paths")
	}
	plan.After = before
	plan.After.Files = map[string]FileState{}
	for p, f := range before.Files {
		plan.After.Files[p] = f
	}
	plan.After.Staged = map[string]string{}
	for p, h := range before.Staged {
		plan.After.Staged[p] = h
	}
	plan.After.Head = merged
	for _, p := range paths {
		if info, e := os.Lstat(filepath.Join(r.Directory, p)); e == nil && info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return plan, errors.New("integration effects cannot replace special permission modes")
		}
		if original[p].Mode == "120000" || next[p].Mode == "120000" || working[p].Mode == "120000" || index[p].Mode == "120000" {
			return plan, fmt.Errorf("integration requires scoped symlink reconciliation for %s", p)
		}
		if foreign[p] || (!owned[p] && (before.Staged[p] != "" || before.Files[p].Kind == "file" && original[p].Blob == "")) {
			return plan, fmt.Errorf("integration conflicts with foreign path %s", p)
		}
		// A foreign tracked unstaged modification is likewise never overwritten.
		if !owned[p] {
			s, e := integrationFileState(ctx, r.Directory, original[p])
			if e != nil {
				return plan, e
			}
			actual := before.Files[p]
			if actual.Kind == "" {
				actual.Kind = "missing"
			}
			if actual.Kind != s.Kind || actual.Hash != s.Hash || actual.Executable != s.Executable {
				return plan, fmt.Errorf("integration protects foreign preimage %s", p)
			}
		}
		state, e := integrationFileState(ctx, r.Directory, working[p])
		if e != nil {
			return plan, e
		}
		if state.Kind == "file" {
			// A clean target or working merge can still change executable
			// status after a repair supplied the ordinary permissions.
			mode := integrationMode(working[p])
			if before.Files[p].Mode != nil {
				mode = *before.Files[p].Mode
			}
			if repaired := workingModes[p]; repaired != 0 {
				mode = repaired
			}
			if state.Executable != (mode&0100 != 0) {
				if state.Executable {
					mode |= 0111
				} else {
					mode &^= 0111
				}
			}
			state.Mode = &mode
		}
		idx := index[p]
		if idx.Blob != "" {
			state.Index = []string{"H " + idx.Mode + " " + idx.Blob + " 0"}
		}
		if state.Kind == "missing" && len(state.Index) == 0 {
			delete(plan.After.Files, p)
		} else {
			plan.After.Files[p] = state
		}
		delete(plan.After.Staged, p)
		// Owned staged overlays stay staged relative to the new head.
		if idx != next[p] {
			old := next[p]
			status := "M"
			if old.Blob == "" {
				status = "A"
			}
			if idx.Blob == "" {
				status = "D"
			}
			oldMode, newMode := old.Mode, idx.Mode
			if oldMode == "" {
				oldMode = "000000"
			}
			if newMode == "" {
				newMode = "000000"
			}
			plan.After.Staged[p] = ":" + oldMode + " " + newMode + " " + integrationOID(old.Blob, len(plan.Ours)) + " " + integrationOID(idx.Blob, len(plan.Ours)) + " " + status
		}
		plan.Changes = append(plan.Changes, IntegrationChange{Path: p, Before: original[p], After: working[p], BeforeHash: before.Files[p].Hash, AfterHash: state.Hash, BeforeMode: filePermission(before.Files[p]), AfterMode: filePermission(state)})
	}
	return w.retainIntegrationPlan(ctx, &r, plan, "prepared")
}
func filePermission(f FileState) uint32 {
	if f.Kind != "file" {
		return 0
	}
	if f.Mode != nil {
		return *f.Mode
	}
	if f.Executable {
		return 0755
	}
	return 0644
}
func (w *Workspace) retainIntegrationPlan(ctx context.Context, r *workspaceRecord, plan IntegrationPlan, state string) (IntegrationPlan, error) {
	if plan.Directories == nil {
		var err error
		plan.Directories, err = integrationDirectories(r.Directory, plan.Changes)
		if err != nil {
			return plan, err
		}
	}
	if plan.Parents == nil {
		var err error
		plan.Parents, err = integrationParents(r.Directory, plan.Changes)
		if err != nil {
			return plan, err
		}
	}
	plan.ID = ""
	plan.ID = value.MustDigest(plan)
	record := integrationRecord{Version: 1, Plan: plan, State: state}
	if err := w.saveIntegration(record); err != nil {
		return plan, err
	}
	objects := map[string]string{"ours": plan.Ours, "theirs": plan.Theirs, "target": plan.Target, "commit": plan.Commit, "tree": plan.Tree, "working": plan.WorkTree, "index": plan.IndexTree}
	for i, c := range plan.Conflicts {
		objects[fmt.Sprintf("conflict-%d-base", i)] = c.Base.Blob
		objects[fmt.Sprintf("conflict-%d-ours", i)] = c.Ours.Blob
		objects[fmt.Sprintf("conflict-%d-theirs", i)] = c.Theirs.Blob
	}
	for name, object := range objects {
		if object == "" {
			continue
		}
		ref := "refs/dk-workflows/integration-objects/" + w.id + "/" + plan.ID + "/" + name
		raw, readErr := workspaceGit(ctx, r.Directory, "rev-parse", "--verify", "--end-of-options", ref)
		if readErr == nil {
			if strings.TrimSpace(string(raw)) != object {
				return plan, errors.New("retained integration object ref changed")
			}
			continue
		}
		if _, err := workspaceGit(ctx, r.Directory, "update-ref", ref, object, strings.Repeat("0", len(object))); err != nil {
			return plan, err
		}
	}
	r.Integration = plan.ID
	if err := storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
		return plan, err
	}
	if state == "conflict" {
		return plan, &IntegrationConflictError{plan}
	}
	return plan, nil
}

// ApplyIntegration executes a retained exact intent. No Git merge/reset/stash or
// wholesale index replacement runs in the active checkout. Reconciliation is
// mandatory before a second attempt; partial effects stay restrictive.
func (w *Workspace) ApplyIntegration(ctx context.Context, id string, gate IntegrationGate, fault func(string) error) (IntegrationResult, error) {
	result := IntegrationResult{ID: id}
	record, err := w.loadIntegration(id)
	if err != nil {
		return result, err
	}
	plan := record.Plan
	if _, err := w.IntegrationRepairs(plan); err != nil {
		return result, err
	}
	paths := []string{}
	for _, c := range plan.Changes {
		paths = append(paths, c.Path)
	}
	r, err := w.load()
	if err != nil {
		return result, err
	}
	lockPaths := []string{}
	for _, path := range paths {
		blocked := false
		for _, other := range paths {
			if strings.HasPrefix(path, other+"/") {
				blocked = true
				break
			}
		}
		if !blocked {
			lockPaths = append(lockPaths, path)
		}
	}
	release, err := LockSourceEdits(ctx, filepath.Dir(filepath.Dir(w.root)), r.Directory, lockPaths)
	if err != nil {
		return result, err
	}
	defer release()
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return result, err
	}
	defer unlock()
	r, err = w.load()
	if err != nil {
		return result, err
	}
	if r.Integration != id {
		return result, errors.New("integration superseded")
	}
	record, err = w.loadIntegration(id)
	if err != nil {
		return result, err
	}
	if record.State == "applied" {
		result.State = "applied"
		result.Head = plan.Commit
		return result, nil
	}
	if record.State == "conflict" {
		return result, &IntegrationConflictError{plan}
	}
	if record.State != "prepared" && record.State != "not-applied" {
		return result, errors.New("unresolved integration effect; reconcile before another attempt")
	}
	if gate == nil {
		return result, errors.New("integration requires current controller and scoped decision authority")
	}
	if !plan.matchesOwnership(r) {
		return result, errors.New("integration lost original ownership preimage")
	}
	if err := w.checkSourceOwnership(ctx, r, paths); err != nil {
		return result, err
	}
	if err = w.verifyIdentity(ctx, r); err != nil {
		return result, err
	}
	current, err := inspectWorkspaceWithModes(ctx, r.Directory, &plan.Before)
	if err != nil || !value.Equal(current, plan.Before) {
		return result, errors.Join(err, errors.New("integration preimage changed"))
	}
	observedParents, parentErr := integrationParents(r.Directory, plan.Changes)
	sameKeys := len(observedParents) == len(plan.Parents)
	for path := range observedParents {
		if _, ok := plan.Parents[path]; !ok {
			sameKeys = false
		}
	}
	if parentErr != nil || !sameKeys {
		return result, errors.Join(parentErr, errors.New("integration original parent identities changed"))
	}
	if err = verifyIntegrationParents(r.Directory, plan.Parents); err != nil {
		return result, err
	}
	parents := map[string]string{}
	for path, identity := range plan.Parents {
		parents[path] = identity
	}
	directories, directoryErr := integrationDirectories(r.Directory, plan.Changes)
	if directoryErr != nil || !value.Equal(directories, plan.Directories) {
		return result, errors.Join(directoryErr, errors.New("integration original directory topology changed"))
	}
	if err = gate(ctx, plan, "apply"); err != nil {
		return result, err
	}
	record.State = "applying"
	if err = w.saveIntegration(record); err != nil {
		return result, err
	}
	fail := func(e error) (IntegrationResult, error) {
		record.Error = e.Error()
		_ = w.saveIntegration(record)
		return result, e
	}
	if fault != nil {
		if err = fault("before-effects"); err != nil {
			return fail(err)
		}
	}
	topologyObserved := func(point string) error {
		record.AfterParents = parents
		if e := w.saveIntegration(record); e != nil {
			return e
		}
		if fault != nil {
			return fault(point)
		}
		return nil
	}
	ordered := integrationEffectOrder(plan.Changes)
	directoriesRemoved := false
	for _, c := range ordered {
		if c.AfterHash != "" && !directoriesRemoved {
			if err = removeIntegrationDirectories(ctx, r.Directory, plan, parents, gate, topologyObserved); err != nil {
				return fail(err)
			}
			directoriesRemoved = true
		}
		if err = ctx.Err(); err != nil {
			return fail(err)
		}
		if err = gate(ctx, plan, "apply"); err != nil {
			return fail(err)
		}
		if c.BeforeHash != c.AfterHash || c.BeforeMode != c.AfterMode {
			if err = applyIntegrationFile(ctx, r.Directory, c, parents, topologyObserved); err != nil {
				return fail(err)
			}
		}
		if fault != nil {
			if err = fault("after-file:" + c.Path); err != nil {
				return fail(err)
			}
		}
	}

	// Preserve every unrelated index entry, flag and staged blob. Input records
	// replace only the explicitly planned paths.
	if err = gate(ctx, plan, "stage"); err != nil {
		return fail(err)
	}
	var input bytes.Buffer
	for _, c := range ordered {
		state := plan.After.Files[c.Path]
		mode, blob := "0", strings.Repeat("0", len(plan.Ours))
		if len(state.Index) > 0 {
			f := strings.Fields(state.Index[0])
			mode, blob = f[1], f[2]
		}
		fmt.Fprintf(&input, "%s %s\t%s%c", mode, blob, c.Path, 0)
	}
	if input.Len() > 0 {
		if _, err = controllerGit(ctx, r.Directory, "", input.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return fail(err)
		}
	}
	if fault != nil {
		if err = fault("after-index"); err != nil {
			return fail(err)
		}
	}
	if err = verifyIntegrationParents(r.Directory, parents); err != nil {
		return fail(err)
	}
	record.AfterParents = parents
	if err = w.saveIntegration(record); err != nil {
		return fail(err)
	}
	if err = gate(ctx, plan, "commit"); err != nil {
		return fail(err)
	}
	if plan.Commit != plan.Ours {
		if _, err = workspaceGit(ctx, r.Directory, "merge-base", "--is-ancestor", plan.Ours, plan.Commit); err != nil {
			return fail(err)
		}
		for _, parent := range []string{plan.Theirs, plan.Target} {
			if _, err = workspaceGit(ctx, r.Directory, "merge-base", "--is-ancestor", parent, plan.Commit); err != nil {
				return fail(err)
			}
		}
		if _, err = workspaceGit(ctx, r.Directory, "update-ref", "-m", "dk-workflows integration "+id, r.Branch, plan.Commit, plan.Ours); err != nil {
			return fail(err)
		}
	}
	if fault != nil {
		if err = fault("after-ref"); err != nil {
			return fail(err)
		}
	}
	current, err = inspectWorkspaceWithModes(ctx, r.Directory, &plan.After)
	if err != nil || !value.Equal(current, plan.After) {
		return fail(errors.Join(err, errors.New("integration postimage differs; preserve all effects")))
	}
	if err = w.acceptIntegration(ctx, &r, record); err != nil {
		return fail(err)
	}
	if fault != nil {
		if err = fault("after-ownership"); err != nil {
			return fail(err)
		}
	}
	record.State = "applied"
	record.Error = ""
	if err = w.saveIntegration(record); err != nil {
		return result, err
	}
	result.State = "applied"
	result.Head = plan.Commit
	result.Changed = paths
	// The applied receipt is retained even if a concurrent remote push or closure
	// makes its evidence stale. A later attempt must reobserve, never resend it.
	return result, gate(ctx, plan, "observed")
}
func integrationParents(dir string, changes []IntegrationChange) (map[string]string, error) {
	parents := map[string]string{}
	for _, c := range changes {
		for p := filepath.Dir(filepath.Join(dir, filepath.FromSlash(c.Path))); ; p = filepath.Dir(p) {
			resolved, err := integrationPhysicalParent(p)
			if err != nil || resolved != p {
				return nil, errors.Join(err, errors.New("integration parent aliases are restrictive"))
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, errors.New("integration parent escapes workspace")
			}
			id, err := integrationParentIdentity(p)
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			if strings.HasPrefix(id, "file:") {
				planned := false
				for _, effect := range changes {
					if effect.Path == filepath.ToSlash(rel) && effect.BeforeHash != "" && effect.AfterHash == "" {
						planned = true
						break
					}
				}
				if !planned {
					return nil, errors.New("integration parent file is not a planned deletion")
				}
			}
			parents[filepath.ToSlash(rel)] = id
			if p == dir {
				break
			}
		}
	}
	return parents, nil
}
func verifyIntegrationParents(dir string, parents map[string]string) error {
	for rel, expected := range parents {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		current, err := integrationParentIdentity(path)
		// Retained pre-topology plans used the original device:inode shape.
		if expected != "" && !strings.HasPrefix(expected, "file:") && !strings.HasPrefix(expected, "dir:") {
			current, err = storage.DirectoryIdentity(path)
		}
		if expected == "" && current == "" && err == nil {
			continue
		}
		resolved, resolveErr := integrationPhysicalParent(path)
		if err != nil || resolveErr != nil || resolved != path || current != expected {
			return errors.Join(err, resolveErr, errors.New("integration parent identity changed"))
		}
	}
	return nil
}
func applyIntegrationFile(ctx context.Context, dir string, c IntegrationChange, parents map[string]string, observed func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verifyIntegrationParents(dir, parents); err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.FromSlash(c.Path))
	parent := filepath.Dir(path)
	resolved, err := storage.ResolveExisting(parent)
	if err != nil || resolved != parent {
		return errors.Join(err, errors.New("integration parent aliases are restrictive"))
	}
	check := func() error {
		info, statErr := os.Lstat(path)
		if statErr == nil && info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errors.New("integration endpoint gained special permission bits")
		}
		raw, mode, e := storage.ReadRegular(path, 8<<20)
		if c.BeforeHash == "" {
			if !os.IsNotExist(e) {
				return errors.New("integration creation endpoint exists")
			}
			return nil
		}
		if e != nil || value.Hash(raw) != c.BeforeHash || uint32(mode) != c.BeforeMode {
			return errors.Join(e, fmt.Errorf("integration file preimage changed for %s (content %t, mode %o/%o)", c.Path, value.Hash(raw) == c.BeforeHash, uint32(mode), c.BeforeMode))
		}
		return nil
	}
	if err = check(); err != nil {
		return err
	}
	if c.After.Blob == "" {
		if err := verifyIntegrationParents(dir, parents); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		if _, ok := parents[c.Path]; ok {
			parents[c.Path] = ""
		}
		return nil
	}
	raw, err := integrationBlob(ctx, dir, c.After)
	if err != nil || value.Hash(raw) != c.AfterHash {
		return errors.Join(err, errors.New("integration output blob changed"))
	}
	// Parent creation is bounded by already validated relative paths and repeated
	// physical checks. Existing non-directory/symlink endpoints fail restrictive.
	missing := []string{}
	for p := parent; p != dir; p = filepath.Dir(p) {
		info, e := os.Lstat(p)
		if os.IsNotExist(e) {
			missing = append(missing, p)
			continue
		}
		if e != nil || !info.IsDir() {
			return errors.New("integration parent changed")
		}
		break
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err = verifyIntegrationParents(dir, parents); err != nil {
			return err
		}
		if err = os.Mkdir(missing[i], 0755); err != nil {
			return err
		}
		created, e := os.Lstat(missing[i])
		if e != nil {
			return e
		}
		opened, e := os.Open(missing[i])
		if e != nil {
			return e
		}
		openedInfo, e := opened.Stat()
		if e == nil && openedInfo.IsDir() && os.SameFile(created, openedInfo) {
			e = opened.Chmod(0755)
		} else {
			e = errors.Join(e, errors.New("integration created parent replaced"))
		}
		closeErr := opened.Close()
		if e != nil || closeErr != nil {
			return errors.Join(e, closeErr)
		}
		rel, _ := filepath.Rel(dir, missing[i])
		parents[filepath.ToSlash(rel)], err = integrationParentIdentity(missing[i])
		if err != nil {
			return err
		}
		if err = observed("after-directory:" + filepath.ToSlash(rel)); err != nil {
			return err
		}
	}
	identity, err := storage.DirectoryIdentity(parent)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(parent, ".workflow-integration-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err = temp.Chmod(os.FileMode(c.AfterMode)); err == nil {
		_, err = temp.Write(raw)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err := verifyIntegrationParents(dir, parents); err != nil {
		return err
	}
	current, e := storage.DirectoryIdentity(parent)
	if e != nil || current != identity {
		return errors.New("integration parent replaced")
	}
	if err = check(); err != nil {
		return err
	}
	if c.BeforeHash == "" {
		if err = os.Link(temp.Name(), path); err != nil {
			return err
		}
		if err = os.Remove(temp.Name()); err != nil {
			return err
		}
	} else if err = os.Rename(temp.Name(), path); err != nil {
		return err
	}
	if _, ok := parents[c.Path]; ok {
		parents[c.Path], err = integrationParentIdentity(path)
	}
	return err
}
func (w *Workspace) acceptIntegration(ctx context.Context, r *workspaceRecord, record integrationRecord) error {
	plan := record.Plan
	if value.Equal(r.Expected, &plan.After) && r.Base == plan.Commit {
		return nil
	}
	if !plan.matchesOwnership(*r) {
		return errors.New("integration lost original ownership preimage")
	}
	// The historical owned-path union stays intact for receipt verification.
	// Foreign-preserved receipts override that historical set when deriving
	// current write/repair authority; retaining a name never adopts new bytes.
	paths := []string{}
	owned := map[string]bool{}
	for _, p := range r.Owned {
		owned[p] = true
	}
	for _, c := range plan.Changes {
		paths = append(paths, c.Path)
		owned[c.Path] = true
	}
	if err := w.checkSourceOwnership(ctx, *r, paths); err != nil {
		return err
	}
	receipt := value.Map{"schema": 1, "before": value.MustDigest(*r.Expected), "after": value.MustDigest(plan.After), "paths": paths, "previous": r.Receipt, "integration": plan.ID, "foreign_preserved": plan.ForeignPreserved}
	id, err := w.saveEvidence("receipts", receipt)
	if err != nil {
		return err
	}
	r.Receipt = id
	r.Expected = &plan.After
	r.Base = plan.Commit
	r.ForeignPending = false
	r.Owned = []string{}
	for p := range owned {
		r.Owned = append(r.Owned, p)
	}
	sort.Strings(r.Owned)
	return storage.Write(filepath.Join(w.root, "workspace.json"), r)
}

// ReconcileIntegration is read-only with respect to Git and source. A complete
// postimage can close a lost receipt; a complete preimage proves not-applied.
// Mixed or changed files/index/ref remain uncertain and cannot replay.
func (w *Workspace) ReconcileIntegration(ctx context.Context) (IntegrationResult, error) {
	if err := workspaceEnvironment(); err != nil {
		return IntegrationResult{}, err
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return IntegrationResult{}, err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return IntegrationResult{}, err
	}
	if r.Integration == "" {
		return IntegrationResult{State: "none"}, nil
	}
	record, err := w.loadIntegration(r.Integration)
	if err != nil {
		return IntegrationResult{}, err
	}
	p := record.Plan
	result := IntegrationResult{ID: p.ID, State: record.State, Head: p.Commit, Conflicts: p.Conflicts}
	if record.State == "conflict" {
		return result, &IntegrationConflictError{p}
	}
	if record.State == "applied" {
		return result, nil
	}
	if record.State == "prepared" || record.State == "not-applied" || record.State == "resolved" || record.State == "superseded" {
		return result, nil
	}
	current, afterErr := inspectWorkspaceWithModes(ctx, r.Directory, &p.After)
	if afterErr == nil && value.Equal(current, p.After) && record.AfterParents != nil && verifyIntegrationParents(r.Directory, record.AfterParents) == nil {
		// A receipt can become durable before the final applied record.
		if record.State != "applying" && record.State != "applied" {
			record.State = "applying"
			if err = w.saveIntegration(record); err != nil {
				return result, err
			}
		}
		if err = w.acceptIntegration(ctx, &r, record); err != nil {
			return result, err
		}
		record.State = "applied"
		record.Error = ""
	} else {
		// A previous attempt may already have written the receipt. Never
		// invalidate its provenance when the checkout changes afterwards.
		if r.Receipt != p.ReceiptBefore {
			result.State = "uncertain"
			return result, errors.New("integration workspace changed after ownership advanced")
		}
		// Deleted endpoints need their original full-mode pins for a no-effect
		// observation; postimage pins intentionally no longer contain them.
		before, beforeErr := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
		if beforeErr == nil && value.Equal(before, p.Before) && r.Base == p.Ours && verifyIntegrationParents(r.Directory, p.Parents) == nil {
			record.State = "not-applied"
			record.Error = ""
		} else {
			record.State = "uncertain"
			record.Error = "integration files/topology/index/ref differ from both original preimage and intended postimage; no replay"
		}
	}
	if err = w.saveIntegration(record); err != nil {
		return result, err
	}
	result.State = record.State
	if record.State == "uncertain" {
		return result, errors.New(record.Error)
	}
	return result, nil
}

func integrationOID(id string, length int) string {
	if id == "" {
		return strings.Repeat("0", length)
	}
	return id
}

type IntegrationResolution struct {
	Path, Content string
	Mode          uint32
	Delete        bool
	Evidence      string
	Proof         IntegrationRepairProof
}

// ValidateContent checks a single proposed file before recording a successful
// conflict resolution or accepting it into the integration.
func (r IntegrationResolution) ValidateContent() error {
	if len(r.Content) > 8<<20 {
		return errors.New("repair content exceeds bound")
	}
	if r.Delete && (r.Content != "" || r.Mode != 0) {
		return errors.New("delete repair cannot contain bytes/mode")
	}
	if !r.Delete && (r.Mode == 0 || r.Mode > 0777) {
		return errors.New("regular repair mode required")
	}
	return nil
}

// CheckIntegrationRepairOwnership verifies current foreign exclusions and the
// affected original preimages before a semantic assignment can be dispatched.
func (w *Workspace) CheckIntegrationRepairOwnership(ctx context.Context, id string) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	record, err := w.loadIntegration(id)
	if err != nil {
		return err
	}
	if r.Integration != id {
		return errors.New("repair lost current integration original")
	}
	return w.checkIntegrationRepairOwnership(ctx, r, record.Plan)
}
func (w *Workspace) checkIntegrationRepairOwnership(ctx context.Context, r workspaceRecord, plan IntegrationPlan) error {
	paths := []string{}
	for _, conflict := range plan.Conflicts {
		paths = append(paths, conflict.Path)
	}
	if err := w.checkSourceOwnership(ctx, r, paths); err != nil {
		return err
	}
	current, err := inspectWorkspaceWithModes(ctx, r.Directory, &plan.Before)
	if err != nil {
		return err
	}
	for _, changed := range changedWorkspacePaths(plan.Before, current) {
		for _, path := range paths {
			if integrationPathsOverlap(changed, path) {
				return fmt.Errorf("foreign change invalidated original repair preimage: %s", path)
			}
		}
	}
	return nil
}

// ResolveIntegrationConflicts retains independently accepted bounded proposals.
// It writes only immutable Git objects; source effects still require all current
// action/lifecycle gates when the resulting plan is applied.
func (w *Workspace) ResolveIntegrationConflicts(ctx context.Context, id string, resolutions []IntegrationResolution) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	record, err := w.loadIntegration(id)
	if err != nil {
		return err
	}
	if r.Integration != id || (record.State != "conflict" && record.State != "resolved") {
		return errors.New("repair no longer matches current original conflict")
	}
	if err := w.checkIntegrationRepairOwnership(ctx, r, record.Plan); err != nil {
		return err
	}
	if len(resolutions) != len(record.Plan.Conflicts) || len(resolutions) > 32 {
		return errors.New("repair must cover exactly the bounded conflict assignment")
	}
	files := map[string]IntegrationFile{}
	evidence := map[string]string{}
	modes := map[string]uint32{}
	proofs := map[string]IntegrationRepairProof{}
	total := 0
	// Retaining multiple phases must not renew the original aggregate output
	// allowance. Prior consumed proposals count even when the path is the same.
	if len(record.Plan.RepairHistory) > 0 {
		prior, err := w.IntegrationRepairs(record.Plan)
		if err != nil {
			return err
		}
		for _, original := range prior {
			for _, file := range original.RepairOutputs {
				content, err := integrationBlob(ctx, r.Directory, file)
				if err != nil {
					return err
				}
				total += len(content)
				if total > 16<<20 {
					return errors.New("retained repair content exceeds aggregate bound")
				}
			}
		}
	}
	for _, resolution := range resolutions {
		matched := false
		for _, c := range record.Plan.Conflicts {
			matched = matched || c.Path == resolution.Path
		}
		if !matched || evidence[resolution.Path] != "" || !workspaceDigest.MatchString(resolution.Evidence) {
			return errors.New("invalid repair attribution or scope")
		}
		if err := resolution.ValidateContent(); err != nil {
			return err
		}
		total += len(resolution.Content)
		if total > 16<<20 {
			return errors.New("repair content exceeds bound")
		}
		if resolution.Delete {
			files[resolution.Path] = IntegrationFile{}
		} else {
			raw, e := controllerGit(ctx, r.Directory, "", []byte(resolution.Content), "hash-object", "-w", "--stdin")
			if e != nil {
				return e
			}
			mode := "100644"
			if resolution.Mode&0100 != 0 {
				mode = "100755"
			}
			files[resolution.Path] = IntegrationFile{mode, strings.TrimSpace(string(raw))}
		}
		evidence[resolution.Path] = resolution.Evidence
		modes[resolution.Path] = resolution.Mode
		proofs[resolution.Path] = resolution.Proof
	}
	if record.State == "resolved" {
		if !value.Equal(record.Resolutions, files) || !value.Equal(record.RepairEvidence, evidence) || !value.Equal(record.RepairModes, modes) || !value.Equal(record.RepairProofs, proofs) {
			return errors.New("original accepted repair cannot be replaced")
		}
		return nil
	}
	for path, file := range files {
		if file.Blob == "" {
			continue
		}
		ref := "refs/dk-workflows/integration-objects/" + w.id + "/" + id + "/resolution-" + value.Hash([]byte(path))
		existing, e := workspaceGit(ctx, r.Directory, "rev-parse", "--verify", "--end-of-options", ref)
		if e == nil {
			if strings.TrimSpace(string(existing)) != file.Blob {
				return errors.New("original repair object changed")
			}
		} else if _, e = workspaceGit(ctx, r.Directory, "update-ref", ref, file.Blob, strings.Repeat("0", len(file.Blob))); e != nil {
			return e
		}
	}
	record.Resolutions = files
	record.RepairEvidence = evidence
	record.RepairModes = modes
	record.RepairProofs = proofs
	record.RepairDigest = value.MustDigest(value.Map{"resolutions": files, "evidence": evidence, "modes": modes, "proofs": proofs})
	record.State = "resolved"
	return w.saveIntegration(record)
}

// SupersedeUnappliedIntegration retains stale conflict/proposal history only
// after a full exact preimage proves none of its active effects was applied.
func (w *Workspace) SupersedeUnappliedIntegration(ctx context.Context, id string) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	record, err := w.loadIntegration(id)
	if err != nil {
		return err
	}
	if r.Integration != id || (record.State != "conflict" && record.State != "resolved" && record.State != "prepared" && record.State != "not-applied") {
		return errors.New("cannot supersede unresolved integration effects")
	}
	current, err := inspectWorkspaceWithModes(ctx, r.Directory, &record.Plan.Before)
	if err != nil {
		return err
	}
	if err = verifyIntegrationParents(r.Directory, record.Plan.Parents); err != nil {
		return err
	}
	if !value.Equal(current, record.Plan.Before) {
		owned, e := inspectWorkspaceWithModes(ctx, r.Directory, r.Expected)
		if e != nil || !value.Equal(owned, *r.Expected) || owned.Head != record.Plan.Ours || owned.Ref != record.Plan.Before.Ref {
			return errors.Join(e, errors.New("original integration preimage changed outside accepted ownership; retain for reconciliation"))
		}
	}

	record.SupersededFrom = record.State
	record.State = "superseded"
	record.Error = "remote evidence superseded before effects; original preimage observed"
	return w.saveIntegration(record)
}

// RetainedIntegration returns immutable original intent for scoped routing. It
// does not grant permission, change ownership or reconcile an uncertain effect.
func (w *Workspace) RetainedIntegration(id string) (IntegrationPlan, error) {
	record, err := w.loadIntegration(id)
	return record.Plan, err
}

// IntegrationCommitChanges describes the exact remote committed transition,
// independently of any local dirty overlay. It cannot stage working files.
func IntegrationCommitChanges(ctx context.Context, directory, before, after string) ([]IntegrationChange, error) {
	a, err := integrationTree(ctx, directory, before)
	if err != nil {
		return nil, err
	}
	b, err := integrationTree(ctx, directory, after)
	if err != nil {
		return nil, err
	}
	paths := treePaths(a, b)
	if len(paths) > 256 {
		return nil, errors.New("integration publication exceeds bounded path scope")
	}
	changes := []IntegrationChange{}
	for _, path := range paths {
		if a[path].Mode == "120000" || b[path].Mode == "120000" {
			return nil, errors.New("integration publication requires scoped symlink reconciliation")
		}
		old, err := integrationBlob(ctx, directory, a[path])
		if err != nil {
			return nil, err
		}
		next, err := integrationBlob(ctx, directory, b[path])
		if err != nil {
			return nil, err
		}
		change := IntegrationChange{Path: path, Before: a[path], After: b[path], BeforeMode: integrationMode(a[path]), AfterMode: integrationMode(b[path])}
		if a[path].Blob != "" {
			change.BeforeHash = value.Hash(old)
		}
		if b[path].Blob != "" {
			change.AfterHash = value.Hash(next)
		}
		changes = append(changes, change)
	}
	return changes, nil
}

// MergePublicationChanges models the clean merge effect against the exact
// target commit for decision policy. It does not touch the index or worktree.
func MergePublicationChanges(ctx context.Context, directory, target, head string) ([]IntegrationChange, error) {
	if !oid.MatchString(target) || !oid.MatchString(head) {
		return nil, errors.New("merge policy requires the full target and head revisions")
	}
	tree, conflicts, err := mergeIntegration(ctx, directory, target, head)
	if err != nil || len(conflicts) != 0 {
		return nil, errors.Join(err, errors.New("cannot establish a clean merge effect for the selected decision policies"))
	}
	return IntegrationCommitChanges(ctx, directory, target, tree)
}

// CheckSourceOwnership keeps preserved foreign dirty files outside every later
// managed write capability. Adoption as an unchanged observation never becomes
// ownership. The same receipt-derived exclusion is consumed by integration
// planning, conflict proposal admission and apply, including after recovery.
// Committed clean files can be assigned normally; active foreign staged,
// unstaged, untracked and ordinary-mode effects remain protected.
func (w *Workspace) CheckSourceOwnership(ctx context.Context, paths []string) error {
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return err
	}
	return w.checkSourceOwnership(ctx, r, paths)
}
func (w *Workspace) checkSourceOwnership(ctx context.Context, r workspaceRecord, paths []string) error {
	protected, err := w.protectedForeignPaths(ctx, r)
	if err != nil {
		return err
	}
	for path := range protected {
		for _, endpoint := range paths {
			if integrationPathsOverlap(endpoint, path) {
				return fmt.Errorf("source effect targets preserved foreign work: %s", path)
			}
		}
	}
	return nil
}
func integrationPathsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
func (w *Workspace) protectedForeignPaths(ctx context.Context, r workspaceRecord) (map[string]bool, error) {
	protected := map[string]bool{}
	seen := map[string]bool{}
	for receipt, depth := r.Receipt, 0; receipt != ""; depth++ {
		if depth >= 100000 {
			return nil, errors.New("workspace receipt chain exceeds bound")
		}
		m, err := w.readEvidence("receipts", receipt)
		if err != nil {
			return nil, err
		}
		for _, raw := range value.List(m["foreign_preserved"]) {
			path := value.String(raw)
			if !safeWorkspacePath(path) {
				return nil, errors.New("damaged preserved foreign path evidence")
			}
			if !seen[path] {
				protected[path] = true
				seen[path] = true
			}
		}
		for _, raw := range value.List(m["paths"]) {
			path := value.String(raw)
			if !seen[path] {
				seen[path] = true
			}
		}
		receipt = value.String(m["previous"])
	}
	if len(protected) == 0 {
		return protected, nil
	}
	committed, err := integrationTree(ctx, r.Directory, r.Base)
	if err != nil {
		return nil, err
	}
	for path := range protected {
		state := r.Expected.Files[path]
		original, err := integrationFileState(ctx, r.Directory, committed[path])
		if err != nil {
			return nil, err
		}
		clean := state.Kind == original.Kind && state.Hash == original.Hash && state.Executable == original.Executable && r.Expected.Staged[path] == "" && (state.Mode == nil || *state.Mode == integrationMode(committed[path]))
		if committed[path].Blob == "" {
			clean = (state.Kind == "missing" || state.Kind == "") && r.Expected.Staged[path] == "" && len(state.Index) == 0
		}
		if clean {
			delete(protected, path)
		}
	}
	return protected, nil
}

// IntegrationAdvance proves that an active scoped editor's old workspace was
// advanced only by accepted controller integrations. It returns exact changed
// endpoints for source projection; it grants no broader write authority.
func (w *Workspace) IntegrationAdvance(ctx context.Context, before WorkspaceSnapshot, selected []string) (WorkspaceSnapshot, []string, error) {
	if selected == nil {
		return WorkspaceSnapshot{}, nil, errors.New("integration continuation requires explicit consumed source scope")
	}
	unlock, err := storage.Lock(ctx, filepath.Join(w.root, ".lock"))
	if err != nil {
		return WorkspaceSnapshot{}, nil, err
	}
	defer unlock()
	r, err := w.load()
	if err != nil {
		return WorkspaceSnapshot{}, nil, err
	}
	current, err := inspectWorkspaceWithModes(ctx, r.Directory, r.Expected)
	if err != nil || !value.Equal(current, *r.Expected) {
		return current, nil, errors.Join(err, errors.New("integration continuation has unaccounted workspace state"))
	}
	wanted := value.MustDigest(before)
	expected := value.MustDigest(current)
	changed := map[string]bool{}
	found := wanted == expected
	for receipt, depth := r.Receipt, 0; !found && receipt != ""; depth++ {
		if depth >= 100000 {
			return current, nil, errors.New("integration continuation exceeds receipt bound")
		}
		m, e := w.readEvidence("receipts", receipt)
		if e != nil {
			return current, nil, e
		}
		if m["after"] != expected {
			return current, nil, errors.New("integration continuation receipt chain differs")
		}
		id := value.String(m["integration"])
		if id == "" {
			return current, nil, errors.New("active source generation includes other task effects; explicit refresh required")
		}
		record, e := w.loadIntegration(id)
		if e != nil {
			return current, nil, e
		}
		if record.State != "applied" {
			return current, nil, errors.New("active integration is unresolved")
		}
		for _, raw := range append(value.List(m["paths"]), value.List(m["foreign_preserved"])...) {
			path := value.String(raw)
			if !safeWorkspacePath(path) {
				return current, nil, errors.New("invalid integration continuation endpoint")
			}
			for _, scope := range selected {
				if path == scope || strings.HasPrefix(path, scope+"/") || strings.HasPrefix(scope, path+"/") {
					return current, nil, errors.New("integration changed the active assignment's consumed source; needs-refresh")
				}
			}
			changed[path] = true
		}
		expected = value.String(m["before"])
		found = expected == wanted
		receipt = value.String(m["previous"])
	}
	if !found {
		return current, nil, errors.New("original active source generation is no longer proven")
	}
	paths := []string{}
	for p := range changed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return current, paths, nil
}

// IntegrationRepairs follows immutable phase-specific references. Each original
// retains its own endpoint set, native outcome and output evidence.
func (w *Workspace) IntegrationRepairs(plan IntegrationPlan) ([]IntegrationPlan, error) {
	if len(plan.RepairHistory) == 0 {
		if len(plan.Conflicts) > 0 {
			record, err := w.loadIntegration(plan.ID)
			if err != nil {
				return nil, err
			}
			if record.State == "resolved" || record.SupersededFrom == "resolved" {
				plan.RepairEvidence, plan.RepairModes, plan.RepairProofs, plan.RepairOutputs = record.RepairEvidence, record.RepairModes, record.RepairProofs, record.Resolutions
			}
		}
		return []IntegrationPlan{plan}, nil
	}
	if len(plan.RepairHistory) > 4 {
		return nil, errors.New("integration repair phase bound exceeded")
	}
	selected := []IntegrationPlan{}
	seen := map[string]bool{}
	for _, id := range plan.RepairHistory {
		if seen[id] {
			return nil, errors.New("duplicate integration repair original")
		}
		seen[id] = true
		record, err := w.loadIntegration(id)
		if err != nil {
			return nil, err
		}
		if record.State != "resolved" || record.Plan.Ours != plan.Ours || record.Plan.Theirs != plan.Theirs || record.Plan.Target != plan.Target || record.Plan.Evidence != plan.Evidence || record.Plan.OwnershipBefore != plan.OwnershipBefore || record.Plan.ReceiptBefore != plan.ReceiptBefore {
			return nil, errors.New("integration repair original authority changed")
		}
		original := record.Plan
		original.RepairEvidence, original.RepairModes, original.RepairProofs, original.RepairOutputs = record.RepairEvidence, record.RepairModes, record.RepairProofs, record.Resolutions
		selected = append(selected, original)
	}
	return selected, nil
}

// IntegrationPhaseChanges separates working effects, actual index transitions
// and the committed tree transition. Equal working bytes do not erase staging
// or commit authority obligations.
func IntegrationPhaseChanges(ctx context.Context, directory string, plan IntegrationPlan, phase string) ([]IntegrationChange, error) {
	if phase == "apply" {
		return plan.Changes, nil
	}
	if phase == "commit" {
		return IntegrationCommitChanges(ctx, directory, plan.Ours, plan.Commit)
	}
	if phase != "stage" {
		return nil, errors.New("unknown integration effect phase")
	}
	changes := []IntegrationChange{}
	parse := func(state FileState) (IntegrationFile, error) {
		if len(state.Index) == 0 {
			return IntegrationFile{}, nil
		}
		if len(state.Index) != 1 {
			return IntegrationFile{}, errors.New("unmerged index cannot establish phase authority")
		}
		fields := strings.Fields(state.Index[0])
		if len(fields) != 4 || fields[0] != "H" || fields[3] != "0" {
			return IntegrationFile{}, errors.New("unsupported index phase evidence")
		}
		return IntegrationFile{Mode: fields[1], Blob: fields[2]}, nil
	}
	for _, working := range plan.Changes {
		before, err := parse(plan.Before.Files[working.Path])
		if err != nil {
			return nil, err
		}
		after, err := parse(plan.After.Files[working.Path])
		if err != nil {
			return nil, err
		}
		if before == after {
			continue
		}
		left, err := integrationFileState(ctx, directory, before)
		if err != nil {
			return nil, err
		}
		right, err := integrationFileState(ctx, directory, after)
		if err != nil {
			return nil, err
		}
		changes = append(changes, IntegrationChange{Path: working.Path, Before: before, After: after, BeforeHash: left.Hash, AfterHash: right.Hash, BeforeMode: integrationMode(before), AfterMode: integrationMode(after)})
	}
	return changes, nil
}
