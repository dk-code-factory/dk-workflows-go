package decisions

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestGlobDirectoryRetrievalKeepsPotentialDescendants(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"src/**/*.go", "src/net/*.go", "src/n?t/*.go", "src/[nm]et/*.go", "**/*.go"} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()
			s, _ := fixture(t)
			proof(t, s, "proof", "maintainer", "keep callbacks ordered")
			put(t, s, decision("glob", Scope{Statement: "source files", Clauses: []Clause{{Paths: []Selector{{Kind: "glob", Path: pattern}}}}}))
			got, err := s.Search(Query{Directories: []string{"src/net/deep"}})
			if err != nil {
				t.Fatal(err)
			}
			ms := got["matches"].([]Match)
			if len(ms) != 1 || ms[0].Applicability != "uncertain" {
				t.Fatal(got)
			}
		})
	}
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "keep callbacks ordered")
	put(t, s, decision("glob", Scope{Statement: "source files", Clauses: []Clause{{Paths: []Selector{{Kind: "glob", Path: "src/**/*.go"}}}}}))
	got, err := s.Search(Query{Directories: []string{"src-other"}})
	if err != nil || len(got["matches"].([]Match)) != 0 {
		t.Fatal(got, err)
	}
}

func TestRevisionDependenciesKeepPRIsolation(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "Replace routing rule")
	old := decision("old", scoped("src"))
	old.Constraint, old.Scope.Statement = "Keep paxos selection", "paxos selection"
	put(t, s, old)
	newer := decision("new", scoped("src"))
	newer.Constraint, newer.Scope.Statement = "Keep callback order", "callback order"
	newer.Supersedes = []string{old.ID}
	newer.SupersessionSource, newer.SupersessionQuote = "proof", "Replace routing rule"
	newer.OverlayPR = "https://github.com/owner/repo/pull/2"
	put(t, s, newer)
	for _, tt := range []struct {
		pr   string
		want int
	}{{"https://github.com/owner/repo/pull/1", 1}, {newer.OverlayPR, 2}, {"", 1}} {
		got, err := s.Resolve(Query{Paths: []string{"src/a.go"}, Query: "paxos", Intersection: true, PR: tt.pr})
		if err != nil || got["count"] != tt.want {
			t.Fatal(tt, got, err)
		}
	}
}

func TestReadToolsPreservePRRepositoryAndUpstreamAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, loc := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "remote", "add", "origin", "https://github.com/fork/repo.git")
	git(t, dir, "remote", "add", "upstream", "https://github.com/owner/repo.git")
	source := proof(t, s, "proof", "maintainer", "Keep callbacks ordered")
	d := decision("upstream", scoped("src"))
	d.Status, d.VerifiedAt, d.Verification = "confirmed", now(), "assessment"
	_, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Assessments[d.Verification] = Assessment{Decision: d.ID, Supported: true, Explanation: "independent check", Execution: "native-fixture", At: d.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: "Keep callbacks ordered", Subject: AssessmentSubject(d)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	put(t, s, d)
	loader := config.Loader{Locations: loc}
	if _, err := loader.ConfigureDecisionOptions(ctx, s.Repository, value.MustDigest(value.Map{}), value.Map{"authority": value.Map{"authors": []any{"user:other"}}}); err != nil {
		t.Fatal(err)
	}
	pr := "https://github.com/owner/repo/pull/3"
	raw, _ := json.Marshal(value.Map{"directory": dir, "pr": pr, "paths": []string{"src/a.go"}})
	got, err := ReadTool(ctx, loc, "search_decisions", raw)
	if err != nil {
		t.Fatal(err)
	}
	ms := got["matches"].([]Match)
	if len(ms) != 1 || ms[0].ID != d.ID || ms[0].Status != "provisional" {
		t.Fatal(got)
	}
	// Fork searches inherit the upstream policy even when their own catalog is used.
	fork, err := New(loc, "github.com/fork/repo", dir)
	if err != nil {
		t.Fatal(err)
	}
	proof(t, fork, "proof", "maintainer", "Keep callbacks ordered")
	if _, err = fork.Update(ctx, "", func(c *Catalog) error {
		c.Assessments[d.Verification] = Assessment{Decision: d.ID, Supported: true, Explanation: "independent check", Execution: "native-fixture", At: d.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: "Keep callbacks ordered", Subject: AssessmentSubject(d)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put(t, fork, d)
	raw, _ = json.Marshal(value.Map{"directory": dir, "paths": []string{"src/a.go"}})
	got, err = ReadTool(ctx, loc, "search_decisions", raw)
	if err != nil || len(got["matches"].([]Match)) != 1 || got["matches"].([]Match)[0].Status != "provisional" {
		t.Fatal(got, err)
	}
	// Get handles use the same PR-selected catalog as search, including snapshots.
	c, _ := s.Read("")
	raw, _ = json.Marshal(value.Map{"directory": dir, "pr": pr, "id": d.ID, "snapshot": Snapshot(c)})
	if _, err := ReadTool(ctx, loc, "get_decision", raw); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(ctx, loc, dir)
	if err != nil || opened.Repository != "github.com/fork/repo" || opened.Upstream != "github.com/owner/repo" || opened.Policy.Authoritative(source) {
		t.Fatal(opened, err)
	}
}

func TestExpandedRevisionsUseInheritedAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, loc := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "remote", "add", "origin", "https://github.com/fork/repo.git")
	git(t, dir, "remote", "add", "upstream", "https://github.com/owner/repo.git")
	source := proof(t, s, "proof", "maintainer", "Replace routing rule")
	old := decision("old", scoped("src"))
	old.Constraint, old.Scope.Statement = "Keep paxos selection", "paxos selection"
	put(t, s, old)
	newer := decision("new", scoped("src"))
	newer.Constraint, newer.Scope.Statement = "Keep callback order", "callback order"
	newer.Supersedes = []string{old.ID}
	newer.SupersessionSource, newer.SupersessionQuote = source.ID, "Replace routing rule"
	newer.Status, newer.VerifiedAt, newer.Verification = "confirmed", now(), "assessment"
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Assessments[newer.Verification] = Assessment{Decision: newer.ID, Supported: true, Explanation: "independent check", Execution: "native-fixture", At: newer.VerifiedAt, AuthoritySource: source.ID, AuthorityQuote: "Replace routing rule", Subject: AssessmentSubject(newer)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put(t, s, newer)
	raw, _ := json.Marshal(value.Map{"directory": dir, "pr": "https://github.com/owner/repo/pull/3", "paths": []string{"src/a.go"}, "query": "paxos", "intersection": true})
	read := func(want string) {
		t.Helper()
		got, err := ReadToolWithMatcher(ctx, loc, "resolve_decision_context", raw, func(*Store) SemanticMatcher {
			return func(context.Context, string, []ScopeDocument) ([]string, error) { return []string{old.ID}, nil }
		})
		if err != nil || got["semantic_complete"] != true {
			t.Fatal(got, err)
		}
		for _, row := range value.List(normalize(t, got)["commitments"]) {
			d := value.Obj(value.Obj(row)["decision"])
			if d["id"] == newer.ID {
				if d["status"] != want {
					t.Fatal("expanded revision used stale authority", got)
				}
				return
			}
		}
		t.Fatal("missing expanded revision", got)
	}
	read("confirmed")
	loader := config.Loader{Locations: loc}
	if _, err := loader.ConfigureDecisionOptions(ctx, s.Repository, value.MustDigest(value.Map{}), value.Map{"authority": value.Map{"authors": []any{"user:other"}}}); err != nil {
		t.Fatal(err)
	}
	read("provisional")
}
