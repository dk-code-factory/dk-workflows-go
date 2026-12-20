package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func fixture(t *testing.T) (*Store, storage.Locations) {
	t.Helper()
	root := t.TempDir()
	loc := storage.Locations{Home: root, Env: func(string) string { return "" }}
	s, e := New(loc, "github.com/owner/repo", "")
	if e != nil {
		t.Fatal(e)
	}
	return s, loc
}
func proof(t *testing.T, s *Store, id, kind, content string) Source {
	t.Helper()
	src, e := s.Capture(context.Background(), Source{ID: id, Kind: kind, Author: "user:42", CheckedAt: "2026-12-11T12:00:00Z"}, []byte(content))
	if e != nil {
		t.Fatal(e)
	}
	return src
}
func decision(id string, scope Scope) Decision {
	return Decision{ID: id, Revision: 1, Constraint: "Preserve the awkward coordinator selection", Rationale: "The response flag can be unsupported", UnsafeSimplification: "Assume false always means no", Consequence: "A linearizable read can use the wrong coordinator", Scope: scope, Status: "provisional", Sources: []string{"proof"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
}
func scoped(path string) Scope {
	return Scope{Statement: "Routing requests in " + path, Clauses: []Clause{{Paths: []Selector{{"directory", path}}}}}
}
func put(t *testing.T, s *Store, d Decision) {
	t.Helper()
	if _, e := s.PutDecision(context.Background(), "", d); e != nil {
		t.Fatal(e)
	}
}
func normalize(t *testing.T, m value.Map) value.Map {
	t.Helper()
	b, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	r, e := value.Object(b)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestScopeClausesBoundariesAndUncertainty(t *testing.T) {
	t.Parallel()
	c := Catalog{Areas: map[string][]Area{"routing": {{ID: "routing", Revision: 1}}}}
	tests := []struct {
		name  string
		scope Scope
		q     Query
		want  string
	}{
		{"directory", scoped("src/net"), Query{Paths: []string{"src/net/request.go"}}, "applicable"},
		{"segment", scoped("src/net"), Query{Paths: []string{"src/network/request.go"}}, "excluded"},
		{"rename", scoped("src/net"), Query{Paths: []string{"src/routing/request.go"}, OldPaths: []string{"src/net/request.go"}}, "applicable"},
		{"and-missing", Scope{Clauses: []Clause{{Paths: []Selector{{"directory", "src/net"}}, Conditions: []string{"tablet maintenance"}}}}, Query{Paths: []string{"src/net/a"}}, "uncertain"},
		{"and-false", Scope{Clauses: []Clause{{Paths: []Selector{{"directory", "src/net"}}, Conditions: []string{"tablet maintenance"}}}}, Query{Paths: []string{"src/net/a"}, Conditions: map[string]bool{"tablet maintenance": false}}, "excluded"},
		{"or", Scope{Clauses: []Clause{{Paths: []Selector{{"directory", "elsewhere"}}}, {Conditions: []string{"LWT"}}}}, Query{Paths: []string{"src/net/a"}, Conditions: map[string]bool{"LWT": true}}, "applicable"},
		{"exclude", Scope{Clauses: []Clause{{Paths: []Selector{{"directory", "src/net"}}, Exclusions: []Selector{{"file", "src/net/a"}}}}}, Query{Paths: []string{"src/net/a"}}, "excluded"},
		{"exclude-one-path", Scope{Clauses: []Clause{{Paths: []Selector{{"directory", "src/net"}}, Exclusions: []Selector{{"file", "src/net/a"}}}}}, Query{Paths: []string{"src/net/a", "src/net/b"}}, "applicable"},
		{"area-only", Scope{Clauses: []Clause{{Areas: []AreaRef{{"routing", 1}}}}}, Query{Areas: []string{"routing"}}, "uncertain"},
		{"area-not-asserted", Scope{Clauses: []Clause{{Areas: []AreaRef{{"routing", 1}}}}}, Query{Paths: []string{"src/net/a"}, Areas: []string{"routing"}}, "uncertain"},
		{"area-asserted", Scope{Clauses: []Clause{{Areas: []AreaRef{{"routing", 1}}}}}, Query{Paths: []string{"src/net/a"}, AreaAssertions: []string{"routing"}}, "applicable"},
		{"branch-unknown", Scope{Clauses: []Clause{{RepositoryWide: true, Branches: []string{"release"}}}}, Query{}, "uncertain"},
		{"branch-excluded", Scope{Clauses: []Clause{{RepositoryWide: true, Branches: []string{"release"}}}}, Query{Branch: "main"}, "excluded"},
		{"version", Scope{Clauses: []Clause{{RepositoryWide: true, Versions: []string{"v2"}}}}, Query{Version: "v2"}, "applicable"},
		{"glob", Scope{Clauses: []Clause{{Paths: []Selector{{"glob", "src/**/route?.go"}}}}}, Query{Paths: []string{"src/net/deep/route1.go"}}, "applicable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _, _ := evaluate(Decision{Scope: tt.scope}, tt.q, c)
			if got != tt.want {
				t.Fatalf("got %s want %s", got, tt.want)
			}
		})
	}
}
func TestAreaRevisionCannotBroadenDecision(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "code", "code")
	a := Area{ID: "routing", Revision: 1, Name: "Routing", Description: "Paxos request routing", Includes: []string{"LWT"}, ConfusedWith: []string{"Raft"}}
	if _, e := s.PutArea(context.Background(), "", a); e != nil {
		t.Fatal(e)
	}
	d := decision("decision", Scope{Statement: "Paxos routing", Clauses: []Clause{{Areas: []AreaRef{{"routing", 1}}}}})
	put(t, s, d)
	a.Revision = 2
	a.Description = "All request routing"
	c, e := s.PutArea(context.Background(), "", a)
	if e != nil {
		t.Fatal(e)
	}
	h := c.Decisions[d.ID]
	if len(h) != 2 || h[1].Status != "stale" || h[1].Scope.Clauses[0].Areas[0].Revision != 1 {
		t.Fatal(h)
	}
}
func TestSearchSignalsPagingAndPinnedSnapshot(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "code", strings.Repeat("oversized proof \"\n", 10000))
	// Seed all 90 valid decisions in one durable fixture snapshot.
	if _, err := s.Update(context.Background(), "", func(c *Catalog) error {
		for n := 0; n < 90; n++ {
			d := decision(fmt.Sprintf("d-%03d", n), scoped("other"))
			d.Constraint = "Unassigned semantic constraint on Paxos SELECT"
			if err := ValidateDecision(d, *c, s.Policy); err != nil {
				return err
			}
			c.Decisions[d.ID] = []Decision{d}
			c.Coverage.Candidates[d.ID] = "origins"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put(t, s, decision("z-target", scoped("src/net")))
	q := Query{Paths: []string{"src/net/a"}, Query: "Paxos", SemanticBudget: 1}
	first, e := s.Search(q)
	if e != nil {
		t.Fatal(e)
	}
	m := normalize(t, first)
	if value.Obj(value.List(m["matches"])[0])["id"] != "z-target" {
		t.Fatal("deterministic path match must precede semantic shards", m)
	}
	if first["semantic_complete"] != false || first["continuation"] == nil {
		t.Fatal(first)
	}
	put(t, s, decision("new-relevant", scoped("src/net")))
	seen := map[string]bool{"z-target": true}
	q.Continuation = value.String(first["continuation"])
	for q.Continuation != "" {
		page, e := s.Search(q)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(page)
		if len(b) > PageBytes {
			t.Fatal(len(b))
		}
		for _, raw := range value.List(normalize(t, page)["matches"]) {
			id := value.String(value.Obj(raw)["id"])
			if seen[id] {
				t.Fatal("duplicate", id)
			}
			seen[id] = true
		}
		q.Continuation = value.String(page["continuation"])
	}
	if len(seen) != 91 || seen["new-relevant"] {
		t.Fatal("snapshot changed", len(seen))
	}
	q.Continuation = value.String(first["continuation"])
	q.Query = "different"
	if _, e = s.Search(q); e == nil {
		t.Fatal("accepted changed query continuation")
	}
	q = Query{Paths: []string{"src/net/a"}, Query: "Paxos", Intersection: true}
	page, e := s.Search(q)
	if e != nil {
		t.Fatal(e)
	}
	if len(value.List(normalize(t, page)["matches"])) != 0 {
		t.Fatal("intersection returned text-only/path-only hits", page)
	}
}
func TestSemanticTopicsAndDirectoryExpansion(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "code", "code")
	for _, x := range []struct{ id, text string }{{"paxos", "Route SERIAL SELECT using Paxos ordinary consistency"}, {"raft", "Global Raft leader preference"}, {"discovery", "Capability negotiation for metadata queries"}, {"snapshot", "Snapshot publication and mutable node lifecycle"}} {
		d := decision(x.id, scoped("src/"+x.id))
		d.Scope.Statement = x.text
		d.Constraint = x.text
		put(t, s, d)
	}
	for query, want := range map[string]string{"linearizable SELECT coordinator": "paxos", "Global leader routing": "raft", "metadata capability negotiation": "discovery", "snapshot publication": "snapshot"} {
		r, e := s.Search(Query{Query: query})
		if e != nil {
			t.Fatal(e)
		}
		m := value.List(normalize(t, r)["matches"])
		if len(m) != 1 || value.Obj(m[0])["id"] != want {
			t.Fatal(query, r)
		}
	}
	r, e := s.Search(Query{Directories: []string{"src"}})
	if e != nil {
		t.Fatal(e)
	}
	if len(value.List(normalize(t, r)["matches"])) != 4 {
		t.Fatal(r)
	}
}
func TestProofPagesPreserveHistoryAfterEdit(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	old := strings.Repeat("single long line\"", 20000)
	proof(t, s, "proof", "user", old)
	put(t, s, decision("d", scoped("src")))
	first, e := s.Get("d", "", "")
	if e != nil {
		t.Fatal(e)
	}
	cursor := value.String(first["continuation"])
	changed := proof(t, s, "proof", "user", "edited")
	if changed.ID == "proof" {
		t.Fatal("overwrote original source")
	}
	var got []byte
	for cursor != "" {
		page, e := s.Get("d", "", cursor)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(page)
		if len(b) > PageBytes {
			t.Fatal(len(b))
		}
		if page["kind"] == "proof" {
			b, e := base64.StdEncoding.DecodeString(value.String(page["data"]))
			if e != nil {
				t.Fatal(e)
			}
			got = append(got, b...)
		}
		cursor = value.String(page["continuation"])
	}
	if string(got) != old {
		t.Fatal("proof changed after pinned pagination")
	}
	c, e := s.Read("")
	if e != nil {
		t.Fatal(e)
	}
	if !c.Sources["proof"].Stale || c.Decisions["d"][1].Status != "stale" {
		t.Fatal("edit did not invalidate consumers")
	}
}
func TestAuthorityDatesAndSupersessionAdmission(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "code", "code")
	c, _ := s.Read("")
	d := decision("d", scoped("src"))
	d.Status = "confirmed"
	d.Verification = "invented"
	d.VerifiedAt = now()
	if e := ValidateDecision(d, c, s.Policy); e == nil {
		t.Fatal("code became confirmed")
	}
	proof(t, s, "statement", "maintainer", "explicit rationale")
	c, _ = s.Read("")
	d.Sources = []string{"statement"}
	if e := ValidateDecision(d, c, s.Policy); e == nil {
		t.Fatal("self-asserted verification accepted")
	}
	d.Status = "provisional"
	d.DecisionDate = "2026-12-11T12:00:00Z"
	d.DateSource = "statement"
	if e := ValidateDecision(d, c, s.Policy); e == nil {
		t.Fatal("guessed date accepted")
	}
	d.DecisionDate = ""
	d.DateSource = ""
	d.Supersedes = []string{"missing"}
	if e := ValidateDecision(d, c, s.Policy); e == nil {
		t.Fatal("implicit supersession")
	}
	if (Policy{Kinds: []string{"code"}}).Authoritative(c.Sources["proof"]) {
		t.Fatal("policy upgraded code")
	}
}
func TestSelectionFingerprintAndScopedAnswers(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "user", "original")
	q := Query{Paths: []string{"src/net/a"}}
	empty, e := s.Resolve(q)
	if e != nil {
		t.Fatal(e)
	}
	put(t, s, decision("unrelated", scoped("other")))
	same, _ := s.Resolve(q)
	if empty["selection_fingerprint"] != same["selection_fingerprint"] {
		t.Fatal("unrelated decision invalidated empty selection")
	}
	d := decision("relevant", scoped("src/net"))
	d.Status = "conflicting"
	d.Conflicts = []string{"question"}
	put(t, s, d)
	before, _ := s.Resolve(q)
	if before["selection_fingerprint"] == empty["selection_fingerprint"] || before["blocked"] != true {
		t.Fatal(before)
	}
	_, e = s.Update(context.Background(), "", func(c *Catalog) error {
		c.Coverage.Questions = []Question{{ID: "question", Text: "Which routing rule applies?", Decisions: []string{"relevant"}, Rounds: 3}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	proof(t, s, "answer", "user", "Use ordinary consistency for this request")
	if _, e = s.ResolveQuestion(context.Background(), "question", "paraphrase", "answer", scoped("src/net/a")); e == nil {
		t.Fatal("lost exact user answer")
	}
	if _, e = s.ResolveQuestion(context.Background(), "question", "Use ordinary consistency for this request", "answer", scoped("src/net/a")); e != nil {
		t.Fatal(e)
	}
	resolved, e := s.Resolve(q)
	if e != nil {
		t.Fatal(e)
	}
	if resolved["blocked"] != false {
		t.Fatal(resolved)
	}
	outside, e := s.Resolve(Query{Paths: []string{"src/net/b"}})
	if e != nil {
		t.Fatal(e)
	}
	if outside["blocked"] != true {
		t.Fatal("answer broadened authority", outside)
	}
}
func TestPrivateStoreConcurrencyIdentityAndCAS(t *testing.T) {
	t.Parallel()
	s, loc := fixture(t)
	proof(t, s, "proof", "user", "source")
	c, _ := s.Read("")
	stale := Snapshot(c)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for n := 0; n < 12; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, e := s.PutDecision(context.Background(), "", decision(fmt.Sprintf("d-%d", n), scoped("src")))
			errs <- e
		}(n)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	reopened, e := New(loc, "github.com/OWNER/REPO.git", "")
	if e != nil {
		t.Fatal(e)
	}
	c, e = reopened.Read("")
	if e != nil || len(c.Decisions) != 12 {
		t.Fatal(c, e)
	}
	if _, e = s.PutDecision(context.Background(), stale, decision("cas", scoped("src"))); e == nil {
		t.Fatal("accepted stale CAS")
	}
	fork, e := New(loc, "github.com/fork/repo", "")
	if e != nil || fork.Root == s.Root {
		t.Fatal("forks shared state", e)
	}
	info, e := os.Stat(filepath.Join(s.Root, "head.json"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
}

type fixtureInvestigator struct {
	mu    sync.Mutex
	calls map[string]int
}

func (w *fixtureInvestigator) Investigate(ctx context.Context, phase string, input value.Map) (value.Map, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls[phase]++
	switch phase {
	case "plan-areas":
		return value.Map{"areas": []Area{}}, nil
	case "discover":
		var i Interval
		b, _ := json.Marshal(input["interval"])
		_ = json.Unmarshal(b, &i)
		d := decision("proposal", scoped(i.Path))
		return value.Map{"candidates": []Decision{d}, "boundaries": []Question{}}, nil
	case "verify":
		return value.Map{"supported": true, "explanation": "independently inspected current source; historical intent unknown", "execution_evidence": "fixture-native-receipt"}, nil
	default:
		return value.Map{"questions": []any{}}, nil
	}
}
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	b, e := tasks.Git(context.Background(), dir, args...)
	if e != nil {
		t.Fatal(e)
	}
	return strings.TrimSpace(string(b))
}
func TestBootstrapResumeLargeLinesNewFilesAndSharedCheckout(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	if e := os.WriteFile(filepath.Join(dir, "large.go"), []byte(strings.Repeat("a", IntervalBytes*4+17)), 0600); e != nil {
		t.Fatal(e)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "source")
	w := &fixtureInvestigator{calls: map[string]int{}}
	r := Controller{Store: s, Directory: dir, Worker: w, Budget: 2}
	c, e := r.Bootstrap(context.Background(), "HEAD")
	if e == nil || c.Coverage.Complete {
		t.Fatal("budget stop declared complete")
	}
	if w.calls["discover"] != 1 {
		t.Fatal(w.calls)
	}
	for _, i := range c.Coverage.Intervals {
		if i.End-i.Start > IntervalBytes {
			t.Fatal("whole-file exemption", i)
		}
	}
	r.Budget = 100
	c, e = r.Bootstrap(context.Background(), "HEAD")
	if e != nil {
		t.Fatal(e)
	}
	if !c.Coverage.Complete || w.calls["discover"] != 5 || w.calls["verify"] != 5 {
		t.Fatal(c.Coverage, w.calls)
	}
	for _, h := range c.Decisions {
		if h[len(h)-1].Status != "provisional" {
			t.Fatal("code-only conclusion became confirmed")
		}
	}
	before := w.calls["discover"]
	c, e = r.Bootstrap(context.Background(), "HEAD")
	if e != nil || !c.Coverage.Complete || w.calls["discover"] != before {
		t.Fatal("repeated paid discovery", e, w.calls)
	}
	if e := os.WriteFile(filepath.Join(dir, "new.go"), []byte("new behavior"), 0600); e != nil {
		t.Fatal(e)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "new file")
	c, e = r.Bootstrap(context.Background(), "HEAD")
	if e != nil || !c.Coverage.Complete || w.calls["discover"] != before+1 {
		t.Fatal(e, w.calls)
	}
}

func TestSourcedSupersessionRequiresIndependentScopeBinding(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "older", "maintainer", "Keep the old selection")
	quote := "Replace the old selection for this exact path"
	proof(t, s, "newer", "maintainer", quote)
	confirm := func(d Decision, source, statement string) Decision {
		d.Status = "confirmed"
		d.VerifiedAt = now()
		d.Sources = []string{source}
		d.Verification = "assessment-" + d.ID
		_, err := s.Update(context.Background(), "", func(c *Catalog) error {
			c.Assessments[d.Verification] = Assessment{Decision: d.ID, Supported: true, Explanation: "fixture independent assessment", Execution: "fixture-native-" + d.ID, At: d.VerifiedAt, AuthoritySource: source, AuthorityQuote: statement, Subject: AssessmentSubject(d)}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		put(t, s, d)
		return d
	}
	old := decision("old", scoped("src"))
	old.Scope.Clauses[0].Branches = []string{"main"}
	old.MergeCommit = "old-merge"
	old = confirm(old, "older", "Keep the old selection")
	newer := decision("new", Scope{Statement: "This one path", Clauses: []Clause{{Paths: []Selector{{Kind: "file", Path: "src/a"}}, Branches: []string{"main"}}}})
	newer.MergeCommit = "new-merge"
	newer.Supersedes = []string{old.ID}
	newer.SupersessionSource = "newer"
	newer.SupersessionQuote = quote
	newer = confirm(newer, "newer", quote)
	q := Query{Paths: []string{"src/a"}, Branch: "topic", CommitContext: map[string]bool{"old-merge": true, "new-merge": true}}
	r, e := s.Resolve(q)
	if e != nil {
		t.Fatal(e)
	}
	rows := value.List(normalize(t, r)["commitments"])
	historical := false
	for _, raw := range rows {
		m := value.Obj(raw)
		historical = historical || m["historical_decision"] == "old"
	}
	if !historical {
		t.Fatal("sourced replacement did not govern descendant topic branch", r)
	}
	q.Paths = []string{"src/b"}
	r, e = s.Resolve(q)
	if e != nil {
		t.Fatal(e)
	}
	rows = value.List(normalize(t, r)["commitments"])
	if len(rows) != 1 || value.Obj(value.Obj(rows[0])["decision"])["id"] != "old" {
		t.Fatal("narrow revision broadened authority", r)
	}
	q.Paths = []string{"src/a"}
	q.CommitContext["new-merge"] = false
	r, e = s.Resolve(q)
	if e != nil {
		t.Fatal(e)
	}
	rows = value.List(normalize(t, r)["commitments"])
	if len(rows) != 1 || value.Obj(value.Obj(rows[0])["decision"])["id"] != "old" {
		t.Fatal("newer choice applied before its integration", r)
	}
	newer.Revision++
	newer.Scope = Scope{Statement: "Broadened scope", Clauses: []Clause{{RepositoryWide: true}}}
	newer.RevisionSource = "newer"
	newer.RevisionQuote = quote
	if _, e = s.PutDecision(context.Background(), "", newer); e == nil {
		t.Fatal("old verification authorized a broader scope")
	}
}
func TestConcurrentBootstrapAndReturningSourceContent(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	file := filepath.Join(dir, "source.go")
	if e := os.WriteFile(file, []byte("original behavior"), 0600); e != nil {
		t.Fatal(e)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "original")
	w := &fixtureInvestigator{calls: map[string]int{}}
	r := Controller{Store: s, Directory: dir, Worker: w, Budget: 100}
	errs := make(chan error, 2)
	var group sync.WaitGroup
	for i := 0; i < 2; i++ {
		group.Add(1)
		go func() { defer group.Done(); _, e := r.Bootstrap(context.Background(), "HEAD"); errs <- e }()
	}
	group.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	if w.calls["discover"] != 1 || w.calls["verify"] != 1 {
		t.Fatal("simultaneous bootstrap repeated paid work", w.calls)
	}
	for _, text := range []string{"changed behavior", "original behavior"} {
		if e := os.WriteFile(file, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-m", "change")
		c, e := r.Bootstrap(context.Background(), "HEAD")
		if e != nil || !c.Coverage.Complete {
			t.Fatal("returning content broke recovery", e, c.Coverage)
		}
	}
}

func TestSupersessionCannotCycleOrReuseAnotherProjection(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "Replace this selection")
	a := decision("first", scoped("src"))
	put(t, s, a)
	b := decision("second", scoped("src"))
	b.Supersedes = []string{a.ID}
	b.SupersessionSource, b.SupersessionQuote = "proof", "Replace this selection"
	put(t, s, b)
	before := AssessmentSubject(a)
	a.Revision++
	a.Supersedes = []string{b.ID}
	a.SupersessionSource, a.SupersessionQuote = "proof", "Replace this selection"
	if before == AssessmentSubject(a) {
		t.Fatal("supersession escaped the independently assessed projection")
	}
	if _, err := s.PutDecision(context.Background(), "", a); err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatal("cyclic supersession admitted", err)
	}
}

func TestReconciliationReverifiesItsNewSupersession(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "Replace this selection")
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	git(t, dir, "commit", "--allow-empty", "-m", "fixture")
	r := Controller{Store: s, Directory: dir, Budget: 10}
	if _, err := r.Inventory(context.Background(), "HEAD"); err != nil {
		t.Fatal(err)
	}
	a, b := decision("first", scoped("src")), decision("second", scoped("src"))
	put(t, s, a)
	put(t, s, b)
	if _, err := s.Update(context.Background(), "", func(c *Catalog) error {
		c.Coverage.Candidates[a.ID] = "accepted"
		c.Coverage.Candidates[b.ID] = "reconcile"
		c.Assessments[b.Verification] = Assessment{Subject: AssessmentSubject(b)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	verified, reconciled := 0, 0
	r.Worker = investigatorFunc(func(_ context.Context, phase string, _ value.Map) (value.Map, error) {
		switch phase {
		case "verify":
			verified++
			return value.Map{"supported": true, "explanation": "checked this exact replacement independently", "execution_evidence": "fresh-native-verification", "authority_source": "proof", "authority_quote": "Replace this selection"}, nil
		case "reconcile":
			reconciled++
			return value.Map{"supersedes": []any{a.ID}, "supersession_source": "proof", "supersession_quote": "Replace this selection", "questions": []any{}}, nil
		default:
			t.Fatal("unexpected phase", phase)
			return nil, nil
		}
	})
	c, err := r.Bootstrap(context.Background(), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	h := c.Decisions[b.ID]
	latest := h[len(h)-1]
	if !c.Coverage.Complete || verified != 1 || reconciled != 2 || latest.Status != "confirmed" || c.Assessments[latest.Verification].Subject != AssessmentSubject(latest) {
		t.Fatal("replacement escaped fresh independent verification", c.Coverage, verified, reconciled, latest)
	}
}

func TestVerifyAndReconcileRetainOneConflictWithoutSettlingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := fixture(t)
	workflowProof := proof(t, s, "proof", "code", "Run the Go suite on the pull request head")
	testProof := proof(t, s, "test-proof", "code", "Skip the fixture round only when its marker is present")
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	git(t, dir, "commit", "--allow-empty", "-m", "fixture")
	r := Controller{Store: s, Directory: dir, Budget: 5}
	if _, err := r.Inventory(ctx, "HEAD"); err != nil {
		t.Fatal(err)
	}
	d := decision("fixture-round", scoped("src"))
	reported := Question{Kind: "contradiction", Text: "Does the fixture round run on every pull request head?", Decisions: []string{d.ID}, Proofs: []string{workflowProof.ID, testProof.ID}}
	conflict := reported
	conflict.ID = "q-" + value.MustDigest([]any{d.ID, reported.Text})[:24]
	related := decision("fixture-runner", scoped("src"))
	put(t, s, d)
	put(t, s, related)
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.Candidates[d.ID] = "verify"
		c.Coverage.Candidates[related.ID] = "accepted"
		c.Coverage.Questions = []Question{
			{ID: "q-unrelated", Kind: "intent", Text: "What originally motivated this choice?", Decisions: []string{d.ID}, Disposition: "investigated", Answer: "unrelated resolution"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	verifies, reconciles, boundaries := 0, 0, 0
	r.Worker = investigatorFunc(func(_ context.Context, phase string, input value.Map) (value.Map, error) {
		switch phase {
		case "verify":
			verifies++
			return value.Map{"supported": true, "explanation": "Code supports the constraint.",
				"execution_evidence": "verify-receipt", "questions": []any{reported}}, nil
		case "reconcile":
			reconciles++
			want := []value.Map{{"id": conflict.ID, "kind": conflict.Kind, "text": conflict.Text, "decisions": conflict.Decisions, "proofs": conflict.Proofs, "disposition": ""}}
			if !value.Equal(input["retained_conflicts"], want) || !value.Equal(input["proof_handles"], d.Sources) {
				t.Fatalf("wrong retained conflict or primary proof references: %v", input)
			}
			if !value.Equal(input["connected_candidates"], []value.Map{{"id": related.ID, "scope": related.Scope.Statement, "constraint": related.Constraint, "proofs": related.Sources}}) || input["more_connected"] != false {
				t.Fatalf("retained conflict changed the connected candidates: %v", input)
			}
			return value.Map{"questions": []any{reported}}, nil
		case "boundary":
			boundaries++
			assigned := input["question"].(Question)
			if assigned.ID != conflict.ID || !value.Equal(input["proof_handles"], conflict.Proofs) || input["retained_conflicts"] != nil {
				t.Fatalf("wrong boundary assignment: %v", input)
			}
			return value.Map{"settled": true, "explanation": "A native assertion alone cannot settle a contradiction."}, nil
		default:
			t.Fatalf("unexpected investigation phase %s", phase)
			return nil, nil
		}
	})
	c, err := r.Bootstrap(ctx, "HEAD")
	if err == nil || !strings.Contains(err.Error(), "unresolved decision question "+conflict.ID) || verifies != 1 || reconciles != 1 || boundaries != 3 || c.Coverage.Complete {
		t.Fatalf("contradiction gate changed: verifies=%d reconciles=%d boundaries=%d coverage=%+v err=%v", verifies, reconciles, boundaries, c.Coverage, err)
	}
	conflict.Rounds = 3
	if len(c.Coverage.Questions) != 2 || !value.Equal(c.Coverage.Questions[1], conflict) || !value.Equal(c.Sources[workflowProof.ID], workflowProof) || !value.Equal(c.Sources[testProof.ID], testProof) {
		t.Fatal("reconciliation changed retained questions or captured proof", c.Coverage.Questions)
	}
	history := c.Decisions[d.ID]
	if latest := history[len(history)-1]; latest.Status != "conflicting" || !value.Equal(latest.Conflicts, []string{conflict.ID}) {
		t.Fatal("reconciliation duplicated or dropped an active conflict", latest)
	}
}

func TestCandidateQuestionKeepsSavedStateAndSeparatesDifferentEvidence(t *testing.T) {
	t.Parallel()
	const owner = "d-candidate"
	saved := Question{
		Kind: "contradiction", Text: "Can this operation use the other path?",
		Decisions: []string{owner, owner}, Proofs: []string{"proof-z", "proof-a"},
		Rounds: 3, Disposition: "user_resolved", Source: "user-proof", Answer: "Keep this path.",
		Scope: &Scope{Statement: "Only the original path"}, Governing: "retained",
	}
	saved.ID = "q-" + value.MustDigest([]any{owner, saved.Text})[:24]
	c := Catalog{Coverage: Coverage{Questions: []Question{saved}}}
	proposal := Question{Kind: saved.Kind, Text: saved.Text, Proofs: []string{"proof-a", "proof-z", "proof-a"}}
	if id := retainCandidateQuestion(&c, owner, proposal); id != saved.ID || !value.Equal(c.Coverage.Questions, []Question{saved}) {
		t.Fatal("an exact repeat changed the recorded resolution or its progress", c.Coverage.Questions)
	}
	proposal.Proofs = []string{"proof-new"}
	distinct := retainCandidateQuestion(&c, owner, proposal)
	if distinct == saved.ID || retainCandidateQuestion(&c, owner, proposal) != distinct || len(c.Coverage.Questions) != 2 {
		t.Fatal("different evidence erased a material question or was duplicated", c.Coverage.Questions)
	}
	next := c.Coverage.Questions[1]
	if next.Kind != saved.Kind || next.Rounds != 0 || next.Disposition != "" || !value.Equal(next.Decisions, []string{owner}) ||
		!value.Equal(next.Proofs, proposal.Proofs) || !value.Equal(c.Coverage.Questions[0], saved) {
		t.Fatal("a different question inherited unrelated resolution or lost evidence", c.Coverage.Questions)
	}
	proposal.Kind = "intent"
	intent := retainCandidateQuestion(&c, owner, proposal)
	if intent == distinct || retainCandidateQuestion(&c, owner, proposal) != intent || len(c.Coverage.Questions) != 3 {
		t.Fatal("an intent question overwrote or duplicated a material contradiction", c.Coverage.Questions)
	}
}
