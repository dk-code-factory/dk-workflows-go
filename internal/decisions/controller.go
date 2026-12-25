package decisions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const IntervalBytes = 12 * 1024

// Investigator must create a fresh conversation for each call and enforce
// broker-only tools. The runtime supplies native receipts and retained claims.
type Investigator interface {
	Investigate(context.Context, string, value.Map) (value.Map, error)
}
type Controller struct {
	Store     *Store
	Directory string
	Worker    Investigator
	Budget    int
	PR        string
}

func (r *Controller) Inventory(ctx context.Context, revision string) (Catalog, error) {
	if revision == "" {
		return Catalog{}, errors.New("inventory requires pinned default-branch revision")
	}
	b, err := tasks.Git(ctx, r.Directory, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return Catalog{}, err
	}
	commit := strings.TrimSpace(string(b))
	c, err := r.Store.Read("")
	if err != nil {
		return c, err
	}
	if c.Coverage.Commit == commit {
		return c, nil
	}
	if c.Coverage.Commit != "" && !c.Coverage.Complete {
		return c, errors.New("unfinished discovery pins a different commit; resume it first")
	}
	b, err = tasks.Git(ctx, r.Directory, "ls-tree", "-rz", "--full-tree", commit)
	if err != nil {
		return c, err
	}
	intervals := []Interval{}
	previous := map[string]Interval{}
	for _, i := range c.Coverage.Intervals {
		previous[i.ID] = i
	}
	for _, entry := range strings.Split(string(b), "\x00") {
		if entry == "" {
			continue
		}
		pair := strings.SplitN(entry, "\t", 2)
		if len(pair) != 2 {
			return c, errors.New("invalid Git tree record")
		}
		header := strings.Fields(pair[0])
		if len(header) != 3 {
			return c, errors.New("invalid Git tree header")
		}
		name, blob := pair[1], header[2]
		if header[1] != "blob" || header[0] == "120000" {
			intervals = append(intervals, Interval{ID: value.Hash([]byte(entry)), Path: name, Blob: blob, Disposition: "excluded", Reason: "non-regular source (symlink or submodule)"})
			continue
		}
		data, e := tasks.Git(ctx, r.Directory, "cat-file", "blob", blob)
		if e != nil {
			return c, e
		}
		if strings.IndexByte(string(data), 0) >= 0 {
			intervals = append(intervals, Interval{ID: value.Hash([]byte(entry)), Path: name, Blob: blob, End: len(data), SHA256: value.Hash(data), Disposition: "excluded", Reason: "binary source"})
			continue
		}
		if len(data) == 0 {
			intervals = append(intervals, Interval{ID: value.Hash([]byte(entry)), Path: name, Blob: blob, Disposition: "empty", Reason: "empty file"})
			continue
		}
		for start := 0; start < len(data); {
			end := start + IntervalBytes
			if end > len(data) {
				end = len(data)
			}
			// Prefer a line boundary, but a huge single line still splits by bytes.
			if end < len(data) {
				if n := strings.LastIndexByte(string(data[start:end]), '\n'); n > IntervalBytes/2 {
					end = start + n + 1
				}
			}
			for end-start > 1 {
				encoded, _ := json.Marshal(string(data[start:end]))
				if len(encoded) <= IntervalBytes+2 {
					break
				}
				end = start + (end-start)/2
			}
			id := value.MustDigest([]any{name, blob, start, end})
			i := Interval{ID: id, Path: name, Blob: blob, Start: start, End: end, SHA256: value.Hash(data[start:end])}
			if old, ok := previous[id]; ok {
				i.Disposition = old.Disposition
				i.Reason = old.Reason
			}
			intervals = append(intervals, i)
			start = end
		}
	}
	return r.Store.Update(ctx, Snapshot(c), func(c *Catalog) error {
		oldBlobs, newBlobs := map[string]string{}, map[string]string{}
		for _, i := range c.Coverage.Intervals {
			oldBlobs[i.Path] = i.Blob
		}
		for _, i := range intervals {
			newBlobs[i.Path] = i.Blob
		}
		for id, h := range c.Decisions {
			d := h[len(h)-1]
			drift := false
			for _, sid := range d.Sources {
				src := c.Sources[sid]
				drift = drift || src.Kind == "code" && oldBlobs[src.Path] != "" && oldBlobs[src.Path] != newBlobs[src.Path]
			}
			if drift && d.Status != "retired" {
				d.Revision++
				d.Status = "stale"
				c.Decisions[id] = append(h, d)
				c.Coverage.Candidates[id] = "verify"
			}
		}
		c.Coverage.Commit = commit
		c.Coverage.PlanPages = 0
		c.Coverage.Intervals = intervals
		c.Coverage.Complete = false
		return nil
	})
}
func (r *Controller) Bootstrap(ctx context.Context, revision string) (Catalog, error) {
	if r.Worker == nil {
		return Catalog{}, errors.New("repository decisions require restricted native investigators; no host fallback")
	}
	unlock, err := storage.Lock(ctx, r.Store.Root+"/.bootstrap.lock")
	if err != nil {
		return Catalog{}, err
	}
	defer unlock()
	c, err := r.Inventory(ctx, revision)
	if err != nil {
		return c, err
	}
	if c.Coverage.Complete {
		return c, nil
	}
	budget := r.Budget
	if budget <= 0 {
		budget = 100
	}
	// Plan reusable behavioral areas from paged inventory metadata. The planner
	// does not make path anchors into ownership or applicability boundaries.
	for offset := c.Coverage.PlanPages * 24; offset < len(c.Coverage.Intervals); offset += 24 {
		if budget <= 0 {
			return c, errors.New("area-planning budget exhausted; dependent work remains paused")
		}
		end := offset + 24
		if end > len(c.Coverage.Intervals) {
			end = len(c.Coverage.Intervals)
		}
		batch := c.Coverage.Intervals[offset:end]
		report, e := r.Worker.Investigate(ctx, "plan-areas", value.Map{"intervals": batch, "instruction": "Plan behavioral areas from this inventory page; inspect pinned source as needed. Return areas array (stable id, revision, name, description, aliases, includes, commonly_confused_behavior, optional anchors and related). Areas may overlap and span directories. Skip incidental patterns. Existing area IDs can be found with search_decisions; do not broaden existing boundaries."})
		budget--
		if e != nil {
			return c, e
		}
		var areas []Area
		b, _ := json.Marshal(report["areas"])
		if e = json.Unmarshal(b, &areas); e != nil || report["areas"] == nil {
			return c, errors.New("area planner requires explicit areas array")
		}
		for _, a := range areas {
			current, e := r.Store.Read("")
			if e != nil {
				return c, e
			}
			if len(current.Areas[a.ID]) > 0 {
				continue
			}
			a.Revision = 1
			if _, e = r.Store.PutArea(ctx, "", a); e != nil {
				return c, e
			}
		}
		c, e = r.Store.Update(ctx, "", func(c *Catalog) error { c.Coverage.PlanPages++; return nil })
		if e != nil {
			return c, e
		}
	}
	for n, i := range c.Coverage.Intervals {
		if i.Disposition != "" {
			continue
		}
		if budget <= 0 {
			return c, errors.New("decision discovery budget exhausted; dependent work remains paused")
		}
		data, e := tasks.Git(ctx, r.Directory, "cat-file", "blob", i.Blob)
		if e != nil {
			return c, e
		}
		if i.End > len(data) || value.Hash(data[i.Start:i.End]) != i.SHA256 {
			return c, errors.New("inventory bytes changed")
		}
		src := Source{ID: "code-" + i.ID[:24], Kind: "code", Commit: c.Coverage.Commit, Path: i.Path, Start: i.Start, End: i.End, Author: "git-blob:" + i.Blob, CheckedAt: now()}
		src, e = r.Store.Capture(ctx, src, data[i.Start:i.End])
		if e != nil {
			return c, e
		}
		// Output is persisted before interval disposition. Candidate work survives
		// crashes without repeating completed sibling intervals.
		report, e := r.Worker.Investigate(ctx, "discover", value.Map{"interval": i, "source": src, "content": string(data[i.Start:i.End]), "area_catalog": areaContext(c), "instruction": "Propose only surprising constraints with concrete unsafe-change consequences. Evidence location is not applicability. Return candidates (Decision objects with id, constraint, rationale, unsafe_simplification, consequence, scope, sources), and boundaries (Question objects with kind boundary/intent/contradiction for split call paths requiring investigation). Use applicable area revisions when known, or explicit behavior/path clauses; missing area assignment never excludes a choice. Read area:<id> through get_decision for full boundaries. Return no routine patterns. Do not infer intent or dates from code."})
		budget--
		if e != nil {
			return c, e
		}
		c, e = r.Store.Update(ctx, "", func(c *Catalog) error {
			proposed, boundaries, err := BindDiscoveryReport(*c, i.ID, report)
			if err != nil {
				return err
			}
			for _, d := range proposed {
				if history := c.Decisions[d.ID]; len(history) > 0 {
					old := history[len(history)-1]
					if old.Status == "retired" {
						continue
					}
					old.Revision++
					old.Status = "stale"
					c.Decisions[d.ID] = append(history, old)
					c.Coverage.Candidates[d.ID] = "origins"
					continue
				}
				d.Revision = 1
				d.Status = "provisional"
				d.DiscoveredAt = now()
				d.VerifiedAt = ""
				d.Verification = ""
				d.DecisionDate = ""
				d.DateSource = ""
				d.Supersedes = nil
				d.SupersessionSource = ""
				d.Sources = []string{src.ID}
				if err := ValidateDecision(d, *c, r.Store.Policy); err != nil {
					return err
				}
				c.Decisions[d.ID] = []Decision{d}
				c.Coverage.Candidates[d.ID] = "origins"
			}
			for _, q := range boundaries {
				base := "q-" + value.MustDigest([]any{i.ID, q.Text})[:24]
				retainQuestion(c, "", base, q)
			}
			c.Coverage.Intervals[n].Disposition = "discovered"
			return nil
		})
		if e != nil {
			return c, e
		}
	}
	ids := []string{}
	for id := range c.Coverage.Candidates {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		for c.Coverage.Candidates[id] != "accepted" && c.Coverage.Candidates[id] != "rejected" {
			if budget <= 0 {
				return c, errors.New("decision investigation budget exhausted; dependent work remains paused")
			}
			phase := c.Coverage.Candidates[id]
			h := c.Decisions[id]
			d := h[len(h)-1]
			if phase == "verify" && c.Coverage.AssessmentGenerations[id] == "" {
				c, err = r.recoverLegacyAssessmentGeneration(ctx, c, id)
				if err != nil {
					return c, err
				}
			}
			input := value.Map{"decision": d, "proof_handles": d.Sources, "instruction": "Use captured proof tools. Do not guess source authority, intent, or dates. Report sources (captured source IDs), supported (boolean), counterevidence (IDs), explanation, and questions (connected material conflicts/boundary questions). Origins: locate authoritative statements. Verify: independently check current code and every rationale; code alone remains provisional. Reconcile: distinguish duplicate, evolution, exception and contradiction without silently superseding. supported=false rejects an unsupported constraint."}
			input["authority_instruction"] = "Confirmation additionally requires authority_source (one captured source ID) and authority_quote (an exact explicit statement supporting this rationale). Repository role alone and code-only inference do not establish a decision. Missing historical intent stays provisional."
			input["replacement_instruction"] = "During independent verify, replaced_sources may list stale supporting source IDs only after newly captured current evidence establishes the same recorded intent. Historical originals remain retained. Source edits cannot rewrite constraint, rationale or scope."
			input["supersession_instruction"] = "Verify must quote the complete explicit authoritative statement, including any revision of an earlier choice. Reconcile may return supersedes (IDs), supersession_source, and supersession_quote only for an explicit scoped replacement covered by that independently verified statement. Preserve unaffected choices and history. Maintainer statements cannot supersede user instructions without a sourced user answer."
			var staleSupportingSources []string
			if phase == "verify" {
				input["supersession_instruction"] = "If you find an explicit authoritative statement, quote it completely, including any revision of an earlier choice. Preserve unaffected choices and history. Maintainer statements cannot supersede user instructions without a sourced user answer."
				staleSupportingSources = []string{}
				for _, sid := range d.Sources {
					if c.Sources[sid].Stale {
						staleSupportingSources = append(staleSupportingSources, sid)
					}
				}
				slices.Sort(staleSupportingSources)
				staleSupportingSources = slices.Compact(staleSupportingSources)
				input["stale_supporting_sources"] = staleSupportingSources
				input["replacement_instruction"] = "Omit replaced_sources when stale_supporting_sources is empty or no replacement was established. Otherwise list only IDs from stale_supporting_sources, and only after newly captured current evidence establishes the same recorded intent. Keep current supporting proofs even if another proof also supports the constraint. Historical originals remain retained. Source edits cannot rewrite constraint, rationale or scope."
			}
			if phase == "verify" || phase == "reconcile" {
				if generation := c.Coverage.AssessmentGenerations[id]; generation != "" {
					input["assessment_generation"] = generation
				}
			}
			topicEnd, topicTotal := 0, 0
			if phase == "reconcile" {
				if questions := retainedConflicts(c.Coverage.Questions, d.Conflicts); len(questions) > 0 {
					input["retained_conflicts"] = questions
					input["retained_conflict_instruction"] = "Use the retained conflict records and their proof handles when evaluating the assigned candidate. Refer to an existing conflict by ID instead of repeating it as a new question. Report newly discovered material questions normally. Establish authority only with the required captured proof. The controller continues to investigate and resolve retained questions separately."
				}
				all := connected(c, d)
				topicTotal = len(all)
				start := c.Coverage.TopicPages[id]
				if start > len(all) {
					return c, errors.New("connected topic inventory changed during reconciliation")
				}
				topicEnd = start
				for topicEnd < len(all) {
					b, _ := value.Canonical(all[start : topicEnd+1])
					if len(b) > 6000 {
						break
					}
					topicEnd++
				}
				if topicEnd == start && start < len(all) {
					return c, errors.New("connected proof summary exceeds page admission; narrow topic")
				}
				input["connected_candidates"] = all[start:topicEnd]
				input["topic_offset"] = start
				input["more_connected"] = topicEnd < len(all)
			}
			input["current_commit"] = c.Coverage.Commit
			report, e := r.Worker.Investigate(ctx, phase, input)
			budget--
			if e != nil {
				return c, e
			}
			c, e = r.Store.Update(ctx, "", func(c *Catalog) error {
				h := c.Decisions[id]
				d := h[len(h)-1]
				d.Revision++
				for _, raw := range value.List(report["sources"]) {
					sid := value.String(raw)
					if _, ok := c.Sources[sid]; !ok {
						return fmt.Errorf("investigator cited uncaptured source %s", sid)
					}
					if !contains(d.Sources, sid) {
						d.Sources = append(d.Sources, sid)
					}
				}
				for _, raw := range value.List(report["counterevidence"]) {
					sid := value.String(raw)
					if _, ok := c.Sources[sid]; !ok {
						return errors.New("uncaptured counterevidence")
					}
					if !contains(d.Counterevidence, sid) {
						d.Counterevidence = append(d.Counterevidence, sid)
					}
				}
				switch phase {
				case "origins":
					c.Coverage.Candidates[id] = "verify"
				case "verify":
					for _, raw := range value.List(report["replaced_sources"]) {
						sid := value.String(raw)
						if !contains(staleSupportingSources, sid) || !c.Sources[sid].Stale || !contains(d.Sources, sid) {
							return errors.New("only independently assessed stale supporting sources can move to history")
						}
						kept := []string{}
						for _, source := range d.Sources {
							if source != sid {
								kept = append(kept, source)
							}
						}
						d.Sources = kept
						d.HistoricalSources = append(d.HistoricalSources, sid)
					}
					if _, ok := report["supported"].(bool); !ok {
						return errors.New("verification requires explicit supported verdict")
					}
					d.VerifiedAt = now()
					explanation := value.String(report["explanation"])
					if explanation == "" || !value.Text(report["execution_evidence"]) {
						return errors.New("independent verification needs explanation")
					}
					d.Verification = "assessment-" + value.MustDigest([]any{id, report["execution_evidence"]})[:24]
					c.Assessments[d.Verification] = Assessment{Decision: id, Supported: report["supported"] == true, Explanation: explanation, Execution: value.String(report["execution_evidence"]), At: d.VerifiedAt, Subject: AssessmentSubject(d)}
					if report["supported"] == false {
						hadConfirmed := false
						for _, old := range h {
							hadConfirmed = hadConfirmed || old.Status == "confirmed"
						}
						if hadConfirmed {
							q := Question{ID: "drift-" + value.MustDigest([]any{id, c.Coverage.Commit})[:24], Kind: "contradiction", Text: "Current code no longer supports the recorded sourced decision: " + explanation, Decisions: []string{id}, Proofs: d.Sources}
							questionID := retainQuestion(c, id, q.ID, q)
							d.Status = "conflicting"
							if !contains(d.Conflicts, questionID) {
								d.Conflicts = append(d.Conflicts, questionID)
							}
							c.Coverage.Candidates[id] = "accepted"
						} else {
							d.Status = "retired"
							c.Coverage.Candidates[id] = "rejected"
						}
					} else {
						d.Status = "provisional"
						if c.Coverage.TopicPages == nil {
							c.Coverage.TopicPages = map[string]int{}
						}
						c.Coverage.TopicPages[id] = 0
						c.Coverage.Candidates[id] = "reconcile"
						sid, quote := value.String(report["authority_source"]), value.String(report["authority_quote"])
						if contains(d.Sources, sid) && r.Store.Policy.Authoritative(c.Sources[sid]) && quote != "" {
							if err := r.Store.checkQuote(c.Sources[sid], quote); err != nil {
								return err
							}
							a := c.Assessments[d.Verification]
							a.AuthoritySource = sid
							a.AuthorityQuote = quote
							c.Assessments[d.Verification] = a
							d.Status = "confirmed"
						}
					}
				case "reconcile":
					if ids := value.List(report["supersedes"]); len(ids) > 0 {
						for _, raw := range ids {
							target := value.String(raw)
							if !contains(d.Supersedes, target) {
								d.Supersedes = append(d.Supersedes, target)
							}
						}
						d.SupersessionSource = value.String(report["supersession_source"])
						d.SupersessionQuote = value.String(report["supersession_quote"])
						if err := r.Store.checkQuote(c.Sources[d.SupersessionSource], d.SupersessionQuote); err != nil {
							return err
						}
					}
					if c.Coverage.TopicPages == nil {
						c.Coverage.TopicPages = map[string]int{}
					}
					c.Coverage.TopicPages[id] = topicEnd
					if topicEnd >= topicTotal {
						c.Coverage.Candidates[id] = "accepted"
					}
				default:
					return errors.New("unknown retained discovery phase")
				}
				for _, raw := range value.List(report["questions"]) {
					var q Question
					b, _ := json.Marshal(raw)
					if e := json.Unmarshal(b, &q); e != nil {
						return e
					}
					if q.Text == "" {
						return errors.New("empty investigation question")
					}
					if q.Kind == "" {
						q.Kind = "contradiction"
					}
					if q.Kind != "contradiction" && q.Kind != "intent" && q.Kind != "boundary" {
						return errors.New("unknown investigation question kind")
					}
					questionID := retainCandidateQuestion(c, id, q)
					if q.Kind == "contradiction" {
						d.Status = "conflicting"
						if !contains(d.Conflicts, questionID) {
							d.Conflicts = append(d.Conflicts, questionID)
						}
					}
				}
				if phase == "reconcile" {
					subject := AssessmentSubject(d)
					if c.Assessments[d.Verification].Subject != subject {
						// The accepted transition retains the old assessment
						// and admits a separate exact verification sequence.
						recordAssessmentGeneration(c, d.Verification, subject, id)
						d.Status = "provisional"
						c.Coverage.Candidates[id] = "verify"
					}
				}
				if (d.Status == "provisional" || d.Status == "confirmed") && hasOpenConflict(*c, d) {
					d.Status = "conflicting"
				}
				if e := ValidateDecision(d, *c, r.Store.Policy); e != nil {
					return e
				}
				c.Decisions[id] = append(h, d)
				return nil
			})
			if e != nil {
				return c, e
			}
		}
	}
	for n := range c.Coverage.Questions {
		q := c.Coverage.Questions[n]
		// Question positions are append-only. ResolveQuestion can commit while
		// the investigator runs, so check the disposition under the store lock.
		updateOpen := func(apply func(*Catalog, *Question)) error {
			var e error
			c, e = r.Store.Update(ctx, "", func(c *Catalog) error {
				v := &c.Coverage.Questions[n]
				if v.Disposition == "" {
					apply(c, v)
				}
				return nil
			})
			if e == nil {
				q = c.Coverage.Questions[n]
			}
			return e
		}
		if q.Disposition == "" && q.Kind == "contradiction" {
			for id, h := range c.Decisions {
				// Avoid writing a snapshot on each retry of an unresolved
				// contradiction. Recheck any match against the live catalog.
				if !settlesQuestion(c, h[len(h)-1], q, r.Store.Policy) {
					continue
				}
				if err := updateOpen(func(c *Catalog, v *Question) {
					history := c.Decisions[id]
					d := history[len(history)-1]
					if !settlesQuestion(*c, d, *v, r.Store.Policy) {
						return
					}
					v.Disposition = "sourced_revision"
					v.Answer = d.SupersessionQuote
					v.Source = d.SupersessionSource
					v.Scope = &d.Scope
					v.Proofs = append(v.Proofs, "decision:"+id)
				}); err != nil {
					return c, err
				}
				break
			}
		}
		if q.Disposition != "" {
			continue
		}
		for q.Rounds < 3 {
			if budget <= 0 {
				return c, errors.New("reconciliation budget exhausted; dependent work remains paused")
			}
			report, e := r.Worker.Investigate(ctx, "boundary", boundaryInput(c, q))
			budget--
			if e != nil {
				return c, e
			}
			e = updateOpen(func(_ *Catalog, v *Question) {
				v.Rounds++
				if report["settled"] == true {
					// A model's settlement alone cannot resolve a material contradiction.
					if v.Kind != "contradiction" && value.Text(report["explanation"]) {
						v.Disposition = "investigated"
						v.Answer = value.String(report["explanation"])
					}
				}
			})
			if e != nil {
				return c, e
			}
			if q.Disposition != "" {
				break
			}
		}
		if q.Disposition == "" {
			if q.Kind != "contradiction" {
				e := updateOpen(func(_ *Catalog, v *Question) {
					v.Disposition = "provisional"
					v.Answer = "Historical intent or boundary evidence remains incomplete after three independent rounds"
				})
				if e != nil {
					return c, e
				}
				continue
			}
			return c, fmt.Errorf("unresolved decision question %s: %s; explicit scoped user resolution required", q.ID, q.Text)
		}
	}
	return r.Store.Update(ctx, "", func(c *Catalog) error {
		// Selection-time evidence validation can reopen an already processed
		// candidate without taking the bootstrap lock. Check the live queue while
		// holding the catalog lock before declaring discovery complete.
		for _, phase := range c.Coverage.Candidates {
			if phase != "accepted" && phase != "rejected" {
				return errors.New("decision investigation remains pending; resume discovery")
			}
		}
		for _, question := range c.Coverage.Questions {
			if question.Disposition == "" {
				return errors.New("decision question remains pending; resume discovery")
			}
		}
		c.Coverage.Complete = true
		return nil
	})
}

// Only a verified repository replacement with identical authority boundaries
// can settle a contradiction globally.
func settlesQuestion(c Catalog, d Decision, q Question, policy Policy) bool {
	if len(q.Decisions) == 0 || len(d.Supersedes) == 0 || !verifiedReplacement(c, d, policy, "") {
		return false
	}
	for _, id := range q.Decisions {
		old := c.Decisions[id]
		if len(old) == 0 || !contains(d.Supersedes, id) || !value.Equal(old[len(old)-1].Scope.Clauses, d.Scope.Clauses) {
			return false
		}
	}
	return true
}

func hasOpenConflict(c Catalog, d Decision) bool {
	for _, id := range d.Conflicts {
		if !slices.ContainsFunc(c.Coverage.Questions, func(q Question) bool {
			return q.ID == id && q.Disposition != ""
		}) {
			return true
		}
	}
	return false
}

func retainCandidateQuestion(c *Catalog, owner string, proposed Question) string {
	return retainQuestion(c, owner, "q-"+value.MustDigest([]any{owner, proposed.Text})[:24], proposed)
}

func retainQuestion(c *Catalog, owner, base string, proposed Question) string {
	links := slices.Clone(proposed.Decisions)
	if owner != "" {
		links = append(links, owner)
	}
	slices.Sort(links)
	proofs := slices.Clone(proposed.Proofs)
	slices.Sort(proofs)
	q := Question{
		Kind: proposed.Kind, Text: proposed.Text,
		Decisions: slices.Compact(links), Proofs: slices.Compact(proofs),
	}
	q.ID = base
	// Use the original ID for exact repeats. Discovery and maintenance
	// questions have a source context but no implicit decision owner.
	contextID := owner
	if contextID == "" {
		contextID = base
		// Missing and explicitly empty link lists compare equal below.
		q.Decisions = append([]string{}, q.Decisions...)
		q.Proofs = append([]string{}, q.Proofs...)
	}
	distinct := "q-" + value.MustDigest([]any{contextID, q.Kind, q.Text, q.Decisions, q.Proofs})
	for _, retained := range c.Coverage.Questions {
		if retained.ID != base && retained.ID != distinct {
			continue
		}
		retainedLinks := slices.Clone(retained.Decisions)
		slices.Sort(retainedLinks)
		retainedProofs := slices.Clone(retained.Proofs)
		// A sourced settlement appends the resolver after the original
		// proof list. It is not part of the reported question's identity.
		if n := len(retainedProofs); retained.Disposition == "sourced_revision" && n > 0 && strings.HasPrefix(retainedProofs[n-1], "decision:") {
			retainedProofs = retainedProofs[:n-1]
		}
		slices.Sort(retainedProofs)
		if retained.Kind == q.Kind && retained.Text == q.Text &&
			slices.Equal(slices.Compact(retainedLinks), q.Decisions) &&
			slices.Equal(slices.Compact(retainedProofs), q.Proofs) {
			return retained.ID
		}
		q.ID = distinct
	}
	if owner == "" {
		// Keep the original link order in the boundary assignment.
		q.Decisions, q.Proofs = proposed.Decisions, proposed.Proofs
	}
	c.Coverage.Questions = append(c.Coverage.Questions, q)
	return q.ID
}

func areaContext(c Catalog) []value.Map {
	ids := []string{}
	for id := range c.Areas {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []value.Map{}
	for _, id := range ids {
		h := c.Areas[id]
		a := h[len(h)-1]
		item := value.Map{"id": id, "revision": a.Revision, "name": clip(a.Name, 100), "description": clip(a.Description, 250), "proof": "area:" + id}
		next := append(out, item)
		b, _ := value.Canonical(next)
		if len(b) > 6000 {
			break
		}
		out = next
	}
	return out
}
func connected(c Catalog, d Decision) []value.Map {
	out := []value.Map{}
	for id, h := range c.Decisions {
		if id == d.ID {
			continue
		}
		x := h[len(h)-1]
		match := false
		for _, cl := range d.Scope.Clauses {
			for _, xc := range x.Scope.Clauses {
				// Areas may overlap, and behavioral conditions do not establish
				// disjoint paths. Omit a topic only when paths prove separation.
				match = match || cl.RepositoryWide || xc.RepositoryWide || len(cl.Paths) == 0 || len(xc.Paths) == 0
				for _, a := range cl.Areas {
					for _, b := range xc.Areas {
						match = match || a.ID == b.ID
					}
				}
				for _, a := range cl.Paths {
					for _, b := range xc.Paths {
						match = match || selectorsOverlap(a, b)
					}
				}
			}
		}
		if match {
			out = append(out, value.Map{"id": id, "scope": x.Scope.Statement, "constraint": clip(x.Constraint, 300), "proofs": x.Sources})
		}
	}
	sort.Slice(out, func(i, j int) bool { return value.String(out[i]["id"]) < value.String(out[j]["id"]) })
	return out
}

func retainedConflicts(questions []Question, ids []string) []value.Map {
	if len(ids) == 0 {
		return nil
	}
	var out []value.Map
	for _, q := range questions {
		if contains(ids, q.ID) {
			// Include the exact existing question and its proof references, while
			// leaving separately governed resolution data in the catalog.
			out = append(out, value.Map{"id": q.ID, "kind": q.Kind, "text": q.Text, "decisions": q.Decisions, "proofs": q.Proofs, "disposition": q.Disposition})
		}
	}
	return out
}

func selectorsOverlap(a, b Selector) bool {
	if a.Kind == "file" {
		return matches(b, a.Path)
	}
	if b.Kind == "file" {
		return matches(a, b.Path)
	}
	if a.Kind == "glob" || b.Kind == "glob" {
		// Glob/directory and glob/glob overlap cannot be disproved by literal
		// ancestry. Let the bounded investigator assess these candidates.
		return true
	}
	return under(a.Path, b.Path) || under(b.Path, a.Path)
}

func (s *Store) ResolveQuestion(ctx context.Context, id, answer, source string, scope Scope) (Catalog, error) {
	return s.Update(ctx, "", func(c *Catalog) error {
		src, ok := c.Sources[source]
		if !ok || src.Kind != "user" || !s.Policy.Authoritative(src) || strings.TrimSpace(answer) == "" {
			return errors.New("resolution needs exact captured authoritative user answer")
		}
		data, err := os.ReadFile(filepath.Join(s.Root, "proofs", src.SHA256))
		if err != nil {
			return err
		}
		if value.Hash(data) != src.SHA256 || string(data) != answer {
			return errors.New("resolution must preserve the exact captured user answer")
		}
		if err := scope.Validate(*c); err != nil {
			return err
		}
		for n := range c.Coverage.Questions {
			q := &c.Coverage.Questions[n]
			if q.ID != id {
				continue
			}
			if q.Disposition != "" && (q.Disposition != "user_resolved" || resolutionCurrent(*c, *q)) {
				return errors.New("question already resolved")
			}
			q.Governing = questionGoverning(*c, *q)
			q.Answer = answer
			q.Source = source
			q.Scope = &scope
			q.Disposition = "user_resolved"
			// Keep original decisions intact. The exact scoped answer is a new
			// commitment; narrower scopes never implicitly override old constraints.
			decisionID := resolutionID(id)
			d := Decision{ID: decisionID, Revision: len(c.Decisions[decisionID]) + 1, Constraint: answer, Rationale: q.Text, UnsafeSimplification: "Ignore the scoped user resolution", Consequence: "Reintroduce the recorded contradiction", Scope: scope, Status: "confirmed", Sources: []string{source}, DiscoveredAt: now(), VerifiedAt: now(), Verification: "user-resolution-" + value.MustDigest([]any{id, source, scope, q.Governing, len(c.Decisions[decisionID])})[:24], RevisionSource: source, RevisionQuote: answer}
			c.Assessments[d.Verification] = Assessment{Decision: d.ID, Supported: true, Explanation: "Exact sourced user answer", Execution: "user:" + source, At: d.VerifiedAt, AuthoritySource: source, AuthorityQuote: answer, Subject: AssessmentSubject(d)}
			if err := ValidateDecision(d, *c, s.Policy); err != nil {
				return err
			}
			c.Decisions[d.ID] = append(c.Decisions[d.ID], d)
			c.Coverage.Candidates[d.ID] = "accepted"
			return nil
		}
		return errors.New("unknown decision question")
	})
}

// ParsePositive is shared by evidence tools; arbitrary API paths are never
// supplied by workers.
func ParsePositive(s string) (int, error) {
	n, e := strconv.Atoi(s)
	if e != nil || n < 1 {
		return 0, errors.New("positive PR number required")
	}
	return n, nil
}
