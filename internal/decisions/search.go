package decisions

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Query struct {
	Directory    string          `json:"directory,omitempty"`
	Revision     string          `json:"revision,omitempty"`
	Paths        []string        `json:"paths,omitempty"`
	OldPaths     []string        `json:"old_paths,omitempty"`
	Directories  []string        `json:"directories,omitempty"`
	Areas        []string        `json:"areas,omitempty"`
	Query        string          `json:"query,omitempty"`
	Intersection bool            `json:"intersection,omitempty"`
	Branch       string          `json:"branch,omitempty"`
	Version      string          `json:"version,omitempty"`
	PR           string          `json:"pr,omitempty"`
	Conditions   map[string]bool `json:"conditions,omitempty"`
	// AreaAssertions records evaluated task behavior. Search areas are signals;
	// assertions, together with actual behavior/path context, can establish scope.
	AreaAssertions []string        `json:"area_assertions,omitempty"`
	Snapshot       string          `json:"snapshot,omitempty"`
	Continuation   string          `json:"continuation,omitempty"`
	SemanticBudget int             `json:"semantic_budget,omitempty"`
	CommitContext  map[string]bool `json:"-"`
}
type Match struct {
	ID            string   `json:"id"`
	Revision      int      `json:"revision"`
	Status        string   `json:"status"`
	Constraint    string   `json:"constraint"`
	Scope         string   `json:"scope"`
	Reasons       []string `json:"reasons"`
	Applicability string   `json:"applicability"`
	Uncertain     []string `json:"uncertain,omitempty"`
	Exclusions    []string `json:"exclusions,omitempty"`
	Proof         string   `json:"proof"`
}
type searchCursor struct {
	Snapshot, Query string
	Offset          int
}

func (q Query) validate() error {
	for _, p := range append(append(append([]string{}, q.Paths...), q.OldPaths...), q.Directories...) {
		if !relative(p) {
			return errors.New("search paths must be repository relative")
		}
	}
	if len(q.Query) > 16*1024 || len(q.Paths)+len(q.OldPaths)+len(q.Directories) > 1000 {
		return errors.New("search input exceeds admission limit")
	}
	return nil
}
func queryHash(q Query) string {
	q.Directory = ""
	q.Continuation = ""
	q.Snapshot = ""
	q.SemanticBudget = 0
	return value.MustDigest(q)
}
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
func matches(sel Selector, p string) bool {
	return preferences.Matches(value.Map{"type": sel.Kind, "path": sel.Path}, p)
}

// Keep a glob candidate when its literal directory prefix could intersect the
// requested directory. Wildcard components require actual paths for applicability.
func globDirectoryOverlap(pattern, directory string) bool {
	prefix := []string{}
	for _, component := range strings.Split(pattern, "/") {
		if strings.ContainsAny(component, "*?[") {
			break
		}
		prefix = append(prefix, component)
	}
	if len(prefix) == 0 {
		return true
	}
	literal := strings.Join(prefix, "/")
	return under(directory, literal) || under(literal, directory)
}
func pathSignal(d Decision, q Query) bool {
	for _, cl := range d.Scope.Clauses {
		if len(cl.Paths) == 0 && (len(q.Paths)+len(q.OldPaths)+len(q.Directories) > 0) {
			// Behavioral/area clauses have no path restriction. Keep them for
			// applicability evaluation even without a lexical or semantic hit.
			return true
		}
		for _, sel := range cl.Paths {
			for _, p := range append(append([]string{}, q.Paths...), q.OldPaths...) {
				if matches(sel, p) {
					return true
				}
			}
			for _, dir := range q.Directories {
				if sel.Kind == "directory" && (under(dir, sel.Path) || under(sel.Path, dir)) || sel.Kind == "file" && under(sel.Path, dir) || sel.Kind == "glob" && globDirectoryOverlap(sel.Path, dir) {
					return true
				}
			}
		}
	}
	return false
}

// wordOffsets maps each normalized term to its first token in the original bytes.
func wordOffsets(s string) map[string]int {
	m := map[string]int{}
	next := 0
	for token := range strings.FieldsFuncSeq(s, func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) }) {
		start := next + strings.Index(s[next:], token)
		next = start + len(token)
		w := strings.ToLower(token)
		switch w {
		case "the", "a", "an", "to", "of", "for", "in", "and", "or", "how", "is", "with", "does", "choose":
			continue
		case "linearizable", "serial", "paxos", "lwt":
			w = "paxos"
		case "global", "raft":
			w = "raft"
		case "negotiation", "capability", "capabilities", "discovery":
			w = "capability"
		case "snapshot", "publication", "publish":
			w = "snapshot"
		}
		if _, seen := m[w]; !seen {
			m[w] = start
		}
	}
	return m
}

// Text matching is bounded by candidate shards, includes unassigned decisions,
// and keeps uncertain candidates. It is a retrieval signal, never authority.
func textMatch(q, text string) bool {
	a, b := wordOffsets(q), wordOffsets(text)
	for _, specific := range []string{"paxos", "raft", "snapshot", "capability"} {
		_, requested := a[specific]
		if _, found := b[specific]; requested && !found {
			return false
		}
	}
	for w := range a {
		if _, found := b[w]; found {
			return true
		}
	}
	return false
}
func areaSignal(d Decision, q Query, c Catalog) (bool, []string) {
	wanted := map[string]bool{}
	for _, a := range q.Areas {
		wanted[a] = true
	}
	for id, h := range c.Areas {
		a := h[len(h)-1]
		alias := func(s string) bool {
			if strings.EqualFold(s, a.ID) || strings.EqualFold(s, a.Name) {
				return true
			}
			for _, v := range a.Aliases {
				if strings.EqualFold(s, v) {
					return true
				}
			}
			return false
		}
		for _, requested := range q.Areas {
			if alias(requested) {
				wanted[id] = true
			}
		}
		if q.Query != "" && (alias(q.Query) || textMatch(q.Query, a.Name+" "+strings.Join(a.Aliases, " "))) {
			wanted[id] = true
		}
	}
	expanded := map[string]bool{}
	for id := range wanted {
		expanded[id] = true
		h := c.Areas[id]
		if len(h) > 0 {
			for _, r := range h[len(h)-1].Related {
				expanded[r] = true
			}
		}
	}
	var reasons []string
	for _, cl := range d.Scope.Clauses {
		for _, a := range cl.Areas {
			if expanded[a.ID] {
				reason := "area " + a.ID
				if !wanted[a.ID] {
					reason += " (related retrieval only)"
				}
				reasons = append(reasons, reason)
			}
		}
	}
	return len(reasons) > 0, reasons
}
func evaluate(d Decision, q Query, c Catalog) (string, []string, []string) {
	if d.OverlayPR != "" && d.OverlayPR != q.PR {
		return "excluded", nil, []string{"unmerged PR overlay"}
	}
	var uncertainties, exclusions []string
	for _, cl := range d.Scope.Clauses {
		possible, uncertain := true, []string{}
		paths := append(append([]string{}, q.Paths...), q.OldPaths...)
		if len(cl.Paths) > 0 {
			found := false
			for _, p := range paths {
				for _, sel := range cl.Paths {
					found = found || matches(sel, p)
				}
			}
			if !found {
				if len(paths) > 0 {
					possible = false
				} else {
					uncertain = append(uncertain, "actual task paths required")
				}
			}
		}
		for _, a := range cl.Areas {
			h := c.Areas[a.ID]
			if len(h) == 0 || len(h) != a.Revision {
				uncertain = append(uncertain, "area boundary changed: "+a.ID)
			}
			if !contains(q.AreaAssertions, a.ID) {
				uncertain = append(uncertain, "evaluate behavior in area "+a.ID)
			}
		}
		for _, condition := range cl.Conditions {
			v, ok := q.Conditions[condition]
			if !ok {
				uncertain = append(uncertain, condition)
			} else if !v {
				possible = false
				exclusions = append(exclusions, "condition false: "+condition)
			}
		}
		for _, condition := range cl.ExcludedConditions {
			v, ok := q.Conditions[condition]
			if !ok {
				uncertain = append(uncertain, "exclude if "+condition)
			} else if v {
				possible = false
				exclusions = append(exclusions, condition)
			}
		}
		// An exclusion removes only that path, not other included task paths.
		if len(cl.Exclusions) > 0 {
			remaining := len(paths) == 0
			for _, p := range paths {
				included := len(cl.Paths) == 0
				for _, sel := range cl.Paths {
					included = included || matches(sel, p)
				}
				excluded := false
				for _, sel := range cl.Exclusions {
					if matches(sel, p) {
						excluded = true
						exclusions = append(exclusions, p+" excluded by "+sel.Path)
					}
				}
				remaining = remaining || included && !excluded
			}
			possible = possible && remaining
		}
		if len(cl.Branches) > 0 {
			inherited, known := q.CommitContext[d.MergeCommit]
			if d.MergeCommit != "" && !known {
				uncertain = append(uncertain, "evaluate integration commit ancestry: "+d.MergeCommit)
			} else if d.MergeCommit != "" && !inherited {
				possible = false
				exclusions = append(exclusions, "decision integration commit is outside requested revision")
			} else if inherited && d.MergeCommit != "" {
				// A sourced branch-line decision also governs its descendants.
			} else if q.Branch == "" {
				uncertain = append(uncertain, "branch required")
			} else if !contains(cl.Branches, q.Branch) {
				possible = false
				exclusions = append(exclusions, "branch outside scope")
			}
		}
		if len(cl.Versions) > 0 {
			if q.Version == "" {
				uncertain = append(uncertain, "version required")
			} else if !contains(cl.Versions, q.Version) {
				possible = false
				exclusions = append(exclusions, "version outside scope")
			}
		}
		if len(paths) == 0 && !cl.RepositoryWide && len(cl.Areas) > 0 && len(cl.Conditions) == 0 {
			uncertain = append(uncertain, "area membership alone does not establish task applicability")
		}
		if possible && len(uncertain) == 0 {
			return "applicable", nil, exclusions
		}
		if possible {
			uncertainties = append(uncertainties, uncertain...)
		}
	}
	if len(uncertainties) > 0 {
		return "uncertain", uncertainties, exclusions
	}
	return "excluded", nil, exclusions
}
func orderedIDs(c Catalog, q Query) []string {
	ids := make([]string, 0, len(c.Decisions))
	for id := range c.Decisions {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := c.Decisions[ids[i]], c.Decisions[ids[j]]
		da, db := a[len(a)-1], b[len(b)-1]
		as, _ := areaSignal(da, q, c)
		bs, _ := areaSignal(db, q, c)
		am, bm := pathSignal(da, q) || as, pathSignal(db, q) || bs
		if am != bm {
			return am
		}
		return ids[i] < ids[j]
	})
	return ids
}
func candidates(c Catalog, q Query, offset, budget int, semantic map[string]bool, policy Policy, forceGlobal bool) ([]Match, int, bool) {
	ids := orderedIDs(c, q)
	var out []Match
	end := len(ids)
	if q.Query != "" && budget > 0 && end > offset+budget {
		end = offset + budget
	}
	for i := offset; i < end; i++ {
		h := c.Decisions[ids[i]]
		d := h[len(h)-1]
		reasons := []string{}
		signals, matched := 0, 0
		if len(q.Paths)+len(q.OldPaths)+len(q.Directories) > 0 {
			signals++
			if pathSignal(d, q) {
				matched++
				reasons = append(reasons, "path scope (including rename/ancestor/descendant)")
			}
		}
		if len(q.Areas) > 0 {
			signals++
			if area, why := areaSignal(d, Query{Areas: q.Areas}, c); area {
				matched++
				reasons = append(reasons, why...)
			}
		}
		if q.Query != "" {
			signals++
			queryArea, why := areaSignal(d, Query{Query: q.Query}, c)
			for _, reason := range why {
				if !contains(reasons, reason) {
					reasons = append(reasons, reason)
				}
			}
			text := d.Scope.Statement + " " + d.Constraint
			for _, cl := range d.Scope.Clauses {
				text += " " + strings.Join(cl.Conditions, " ")
				for _, ref := range cl.Areas {
					ah := c.Areas[ref.ID]
					if len(ah) > 0 {
						x := ah[len(ah)-1]
						text += " " + x.Description + " " + strings.Join(x.Includes, " ")
					}
				}
			}
			if textMatch(q.Query, text) || queryArea || semantic[d.ID] {
				matched++
				reasons = append(reasons, "bounded scope/condition text match")
			}
		}
		if signals > 0 && (matched == 0 || q.Intersection && matched < signals) {
			global := false
			for _, cl := range d.Scope.Clauses {
				global = global || len(cl.Paths)+len(cl.Areas) == 0
			}
			if !global || q.Intersection && !forceGlobal {
				continue
			}
			reasons = append(reasons, "explicit repository-wide constraint")
		}
		app, u, ex := evaluate(d, q, c)
		status := effectiveStatus(c, d, policy)
		out = append(out, Match{d.ID, d.Revision, status, clip(d.Constraint, 300), clip(d.Scope.Statement, 200), concise(reasons), app, concise(u), concise(ex), "decision:" + d.ID})
	}
	return out, end, end == len(ids)
}
func effectiveStatus(c Catalog, d Decision, policy Policy) string {
	status := d.Status
	if status == "confirmed" && hasOpenConflict(c, d) {
		status = "conflicting"
	}
	if status == "confirmed" {
		a := c.Assessments[d.Verification]
		if a.Subject != AssessmentSubject(d) || !policy.Authoritative(c.Sources[a.AuthoritySource]) {
			status = "provisional"
		}
	}
	for _, src := range activeProofIDs(d) {
		if status != "retired" && c.Sources[src].Stale {
			status = "stale"
		}
	}
	if staleResolution(c, d.ID) {
		status = "stale"
	}
	return status
}
func verifiedReplacement(c Catalog, d Decision, policy Policy, pr string) bool {
	return (d.OverlayPR == "" || d.OverlayPR == pr) && policy.Authoritative(c.Sources[d.SupersessionSource]) && effectiveStatus(c, d, policy) == "confirmed"
}

// A repository-wide settlement with identical scope clauses resolves the
// contradiction even when the task has not established applicability yet.
// Keep both commitments visible until the replacement covers the task.
func currentSettlement(c Catalog, question Question, id string, task Query, policy Policy) bool {
	if question.Disposition != "sourced_revision" || !contains(question.Decisions, id) || len(question.Proofs) == 0 {
		return false
	}
	resolver, ok := strings.CutPrefix(question.Proofs[len(question.Proofs)-1], "decision:")
	history := c.Decisions[resolver]
	if !ok || len(history) == 0 {
		return false
	}
	d := history[len(history)-1]
	if question.Source != d.SupersessionSource || question.Answer != d.SupersessionQuote || !settlesQuestion(c, d, question, policy) {
		return false
	}
	app, _, _ := evaluate(d, task, c)
	return app != "excluded"
}

func concise(xs []string) []string { return conciseWithGetter(xs, "get_decision") }

func conciseWithGetter(xs []string, getter string) []string {
	out := []string{}
	for i, x := range xs {
		if i == 4 {
			out = append(out, "additional detail in "+getter)
			break
		}
		out = append(out, clip(x, 180))
	}
	return out
}
func coversTask(scope Scope, q Query, c Catalog) bool {
	return coversDecisionTask(Decision{Scope: scope}, q, c)
}
func coversDecisionTask(d Decision, q Query, c Catalog) bool {
	paths := append(append([]string{}, q.Paths...), q.OldPaths...)
	if len(paths) == 0 {
		app, _, _ := evaluate(d, q, c)
		return app == "applicable"
	}
	for _, p := range paths {
		single := q
		single.Paths = []string{p}
		single.OldPaths = nil
		app, _, _ := evaluate(d, single, c)
		if app != "applicable" {
			return false
		}
	}
	return true
}
func runeBoundary(s string, limit int) int {
	end := min(limit, len(s))
	for end > 0 && end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	return end
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	end := runeBoundary(s, n)
	for pos := end; pos > n/2; {
		r, _ := utf8.DecodeRuneInString(s[pos:])
		if unicode.IsSpace(r) {
			end = pos
			break
		}
		_, size := utf8.DecodeLastRuneInString(s[:pos])
		pos -= size
	}
	return strings.ToValidUTF8(s[:end], "") + "…"
}
func (s *Store) Search(q Query) (value.Map, error) {
	return s.SearchContext(context.Background(), q)
}
func (s *Store) SearchContext(ctx context.Context, q Query) (value.Map, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	hash := queryHash(q)
	p := searchCursor{Snapshot: q.Snapshot, Query: hash}
	if q.Continuation != "" {
		if err := decodeCursor(q.Continuation, &p); err != nil {
			return nil, err
		}
		if p.Query != hash {
			return nil, errors.New("continuation query mismatch")
		}
		if q.Snapshot != "" && q.Snapshot != p.Snapshot {
			return nil, errors.New("continuation snapshot mismatch")
		}
	}
	c, err := s.Read(p.Snapshot)
	if err != nil {
		return nil, err
	}
	p.Snapshot = Snapshot(c)
	budget := q.SemanticBudget
	if budget <= 0 || budget > 64 {
		budget = 64
	}
	// Candidate shards and serialized pages bound catalog delivery.
	ids := len(c.Decisions)
	if p.Offset < 0 || p.Offset > ids {
		return nil, errors.New("invalid search continuation")
	}
	semantic, available, err := s.semantic(ctx, c, q, p.Offset, p.Offset+budget)
	if err != nil {
		return nil, err
	}
	matches, end, complete := candidates(c, q, p.Offset, budget, semantic, s.Policy, false)
	r := value.Map{"snapshot": p.Snapshot, "query_fingerprint": hash, "matches": []Match{}, "semantic_complete": complete && available, "coverage_complete": c.Coverage.Complete, "matching": "deterministic paths/areas, bounded scope text, optional native semantic matching"}
	if !available {
		r["semantic_unavailable"] = true
		r["semantic_gap"] = "No native matcher configured; text-only results do not establish absence of a semantic match."
	}
	consumed := end
	for i, m := range matches {
		trial := append(r["matches"].([]Match), m)
		r["matches"] = trial
		if b, _ := value.Canonical(r); len(b) > PageBytes-1200 {
			r["matches"] = trial[:len(trial)-1]
			if i == 0 {
				return nil, errors.New("candidate explanation exceeds page limit; use get_decision")
			}
			// Resume at the first undelivered catalog ID, preserving deterministic order.
			all := orderedIDs(c, q)
			for n, id := range all {
				if id == m.ID {
					consumed = n
					break
				}
			}
			break
		}
	}
	if consumed < len(c.Decisions) {
		p.Offset = consumed
		r["continuation"] = encodeCursor(p)
		r["semantic_complete"] = false
	}
	return bounded(r)
}

// Resolve consumes all shards internally; its fingerprint omits snapshot IDs so
// unrelated catalog changes preserve reuse, including a previously empty set.
func (s *Store) Resolve(q Query) (value.Map, error) {
	return s.ResolveContext(context.Background(), q)
}
func (s *Store) ResolveContext(ctx context.Context, q Query) (value.Map, error) {
	r, overflow, err := s.ResolveAssignmentContext(ctx, q)
	if err != nil {
		return nil, err
	}
	if overflow {
		r["commitments"] = []any{}
		r["proofs"] = []string{}
		r["requires_paging"] = true
		r["search_query"] = q
		r["summary"] = fmt.Sprintf("%d constraints require paged search/get before dependent work", r["count"])
	}
	return bounded(r)
}

// ResolveAssignmentContext returns private controller data before read-page
// serialization. A large complete selection and incomplete semantic search
// are distinct: only the former can be delivered as a bounded assignment.
func (s *Store) ResolveAssignmentContext(ctx context.Context, q Query) (value.Map, bool, error) {
	r, err := s.resolveContext(ctx, q)
	if err != nil {
		return nil, false, err
	}
	b, err := value.Canonical(r)
	return r, len(b) > PageBytes, err
}

func (s *Store) resolveContext(ctx context.Context, q Query) (value.Map, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	c, err := s.Read(q.Snapshot)
	if err != nil {
		return nil, err
	}
	budget := q.SemanticBudget
	if budget <= 0 {
		budget = 64
	}
	semantic, available := map[string]bool{}, q.Query == "" || s.Semantic != nil
	semanticEnd := len(c.Decisions)
	if q.Query != "" && semanticEnd > budget*32 {
		semanticEnd = budget * 32
	}
	if q.Query != "" && available {
		for start := 0; start < semanticEnd; start += 32 {
			end := start + 32
			if end > semanticEnd {
				end = semanticEnd
			}
			part, ok, e := s.semantic(ctx, c, q, start, end)
			if e != nil {
				return nil, e
			}
			available = available && ok
			for id := range part {
				semantic[id] = true
			}
		}
	}
	matches, _, _ := candidates(c, q, 0, 0, semantic, s.Policy, true)
	// Explicit sourced revisions are connected dependencies even if semantic
	// retrieval did not select newer wording of the same constraint.
	known := map[string]bool{}
	for _, m := range matches {
		known[m.ID] = true
	}
	for changed := true; changed; {
		changed = false
		for id, h := range c.Decisions {
			if known[id] {
				continue
			}
			d := h[len(h)-1]
			connected := false
			for _, old := range d.Supersedes {
				connected = connected || known[old]
			}
			if !connected {
				continue
			}
			app, u, ex := evaluate(d, q, c)
			if app == "excluded" {
				continue
			}
			matches = append(matches, Match{ID: id, Revision: d.Revision, Status: effectiveStatus(c, d, s.Policy), Applicability: app, Uncertain: u, Exclusions: ex, Reasons: []string{"explicit sourced revision dependency"}, Proof: "decision:" + id})
			known[id] = true
			changed = true
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].ID < matches[j].ID })
	projection := []any{}
	blocked := false
	pending := false
	proofs := []string{}
	for _, m := range matches {
		if m.Applicability == "excluded" || m.Status == "retired" {
			continue
		}
		d := c.Decisions[m.ID][m.Revision-1]
		d.Status = m.Status
		state := c.Coverage.Candidates[d.ID]
		srcs := []Source{}
		for _, id := range activeProofIDs(d) {
			srcs = append(srcs, c.Sources[id])
		}
		exceptions := []Question{}
		superseded := []string{}
		for id, h := range c.Decisions {
			latest := h[len(h)-1]
			if contains(latest.Supersedes, d.ID) && verifiedReplacement(c, latest, s.Policy, q.PR) && coversDecisionTask(latest, q, c) {
				superseded = append(superseded, id)
			}
		}
		sort.Strings(superseded)
		if len(superseded) > 0 {
			projection = append(projection, value.Map{"historical_decision": d.ID, "superseded_within_task_by": superseded})
			proofs = append(proofs, m.Proof)
			continue
		}
		pending = pending || state != "" && state != "accepted" && state != "rejected"
		unresolved := false
		for _, id := range d.Conflicts {
			settled := false
			for _, question := range c.Coverage.Questions {
				if question.ID != id {
					continue
				}
				if currentSettlement(c, question, d.ID, q, s.Policy) {
					settled = true
					exceptions = append(exceptions, question)
				}
				if question.Disposition == "user_resolved" && question.Scope != nil && resolutionCurrent(c, question) && s.Policy.Authoritative(c.Sources[question.Source]) {
					scopeDecision := Decision{Scope: *question.Scope}
					if coversTask(scopeDecision.Scope, q, c) && m.Status != "stale" {
						settled = true
						exceptions = append(exceptions, question)
					}
				}
			}
			unresolved = unresolved || !settled
		}
		projection = append(projection, value.Map{"decision": d, "sources": srcs, "applicability": m.Applicability, "uncertain": m.Uncertain, "scoped_resolutions": exceptions, "assessment_state": state, "superseded_within_task_by": superseded})
		proofs = append(proofs, m.Proof)
		blocked = blocked || unresolved || staleResolution(c, d.ID) || m.Status == "conflicting" && len(d.Conflicts) == 0
	}
	hash := value.MustDigest(value.Map{"query": queryHash(q), "projection": projection})
	// The complete projection stays private. Agents receive bounded commitments
	// and handles; callers must follow continuation before accepting a context.
	semanticComplete := q.Query == "" || available && semanticEnd == len(c.Decisions)
	r := value.Map{"selection_fingerprint": hash, "query_fingerprint": queryHash(q), "snapshot": Snapshot(c), "blocked": blocked, "count": len(projection), "commitments": projection, "proofs": proofs, "semantic_complete": semanticComplete, "coverage_complete": c.Coverage.Complete, "pending_assessment": pending}
	if !semanticComplete {
		r["requires_paging"] = true
		r["semantic_gap"] = "Native semantic selection incomplete; use paged search or narrow the task before accepting dependent work."
		r["search_query"] = q
	}
	return r, nil
}
