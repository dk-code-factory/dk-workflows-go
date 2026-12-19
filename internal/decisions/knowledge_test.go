package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func knowledge(id, kind, path string, src Source) Knowledge {
	k := Knowledge{ID: id, Revision: 1, Kind: kind, Summary: "Observed repository evidence", Scope: scoped(path), Sources: []string{src.ID}, Freshness: KnowledgeFreshness{ObservedAt: "2026-12-11T12:00:00Z", ValidUntil: "2099-01-01T00:00:00Z", Basis: "Pinned source and explicit fixture expiry"}}
	switch kind {
	case "validation-profile":
		k.Validation = &ValidationKnowledge{Profile: "linux", ProfileDigest: value.Hash([]byte("profile")), BroadLocation: "ci", Checks: []string{"linux-race"}}
	case "flaky-test":
		k.Flake = &FlakeKnowledge{Test: "TestOrder", Environment: "linux", Observation: "Intermittent timeout in captured runs"}
	case "external-documentation":
		k.Documentation = &DocumentationKnowledge{URL: "https://docs.example.test/reference", Version: "v1", ContentDigest: src.SHA256}
	case "integration-capability":
		k.Integration = &IntegrationKnowledge{Capability: "issue-read", Provider: "fixture", Availability: "available"}
	}
	return k
}
func putKnowledge(t *testing.T, s *Store, k Knowledge) {
	t.Helper()
	if _, err := s.PutKnowledge(context.Background(), "", k); err != nil {
		t.Fatal(err)
	}
}
func consume(t *testing.T, s *Store, q Query) value.Map {
	t.Helper()
	r, _, err := s.ConsumeKnowledge(q)
	if err != nil {
		t.Fatal(err)
	}
	return normalize(t, r)
}
func TestKnowledgeFourTypesRetainProvenanceWithoutAuthority(t *testing.T) {
	t.Parallel()
	s, loc := fixture(t)
	src := proof(t, s, "proof", "comment", "observed original evidence")
	for _, kind := range []string{"validation-profile", "flaky-test", "external-documentation", "integration-capability"} {
		putKnowledge(t, s, knowledge(kind, kind, "src", src))
	}
	fresh, err := New(loc, s.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	got := consume(t, fresh, Query{Paths: []string{"src/a.go"}})
	if len(value.List(got["entries"])) != 4 || !strings.Contains(value.String(got["authority"]), "evidence only") {
		t.Fatal(got)
	}
	c, err := fresh.Read("")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Decisions) != 0 || len(c.Knowledge) != 4 || len(c.Sources) != 1 {
		t.Fatal(c)
	}
	if _, _, err = s.PolicyEvidence("validation-profile"); err == nil {
		t.Fatal("evidence was accepted as a governing decision")
	}
	for _, raw := range value.List(got["entries"]) {
		k := value.Obj(value.Obj(raw)["record"])
		if k["revision"] != json.Number("1") && value.Int(k["revision"]) != 1 {
			t.Fatal(k)
		}
		if value.String(value.Obj(k["freshness"])["basis"]) == "" || len(value.List(k["sources"])) != 1 {
			t.Fatal(k)
		}
	}
	// A configured authoritative author does not move any evidence into decisions.
	s.Policy = Policy{Kinds: []string{"comment"}, Authors: []string{src.Author}}
	ds, err := s.Resolve(Query{Paths: []string{"src/a.go"}})
	if err != nil || ds["count"] != 0 {
		t.Fatal(ds, err)
	}
}
func TestKnowledgeSelectiveFreshnessHistoryAndIsolation(t *testing.T) {
	t.Parallel()
	s, loc := fixture(t)
	src := proof(t, s, "proof", "comment", "original proof")
	k := knowledge("target", "flaky-test", "src", src)
	putKnowledge(t, s, k)
	q := Query{Paths: []string{"src/a.go"}}
	first := consume(t, s, q)
	oldCatalog, _ := s.Read("")
	snapshot := Snapshot(oldCatalog)
	putKnowledge(t, s, knowledge("unrelated", "integration-capability", "other", src))
	if got := consume(t, s, q); first["selection_fingerprint"] != got["selection_fingerprint"] {
		t.Fatal("unrelated record invalidated reuse", got)
	}
	overlay := knowledge("overlay", "validation-profile", "src", src)
	overlay.OverlayPR = "https://" + s.Repository + "/pull/8"
	putKnowledge(t, s, overlay)
	if got := consume(t, s, q); first["selection_fingerprint"] != got["selection_fingerprint"] {
		t.Fatal("foreign PR overlay entered selection", got)
	}
	q.PR = overlay.OverlayPR
	if got := consume(t, s, q); len(value.List(got["entries"])) != 2 {
		t.Fatal(got)
	}
	q.PR = ""
	if _, err := s.GetKnowledge(overlay.ID, "", "", ""); err == nil {
		t.Fatal("foreign overlay proof was readable")
	}
	k.Revision++
	k.Flake.Observation = "Changed observation"
	putKnowledge(t, s, k)
	if got := consume(t, s, q); first["selection_fingerprint"] == got["selection_fingerprint"] {
		t.Fatal("relevant revision did not invalidate")
	}
	original, err := s.GetKnowledge(k.ID, snapshot, "", "")
	if err != nil || value.Int(original["revision"]) != 1 {
		t.Fatal(original, err)
	}
	if _, err = s.PutKnowledge(context.Background(), snapshot, k); err == nil {
		t.Fatal("stale CAS accepted")
	}
	if _, err = s.PutKnowledge(context.Background(), "", k); err == nil {
		t.Fatal("overwrote revision")
	}
	fork, err := New(loc, "github.com/fork/repo", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := consume(t, fork, q); len(value.List(got["entries"])) != 0 {
		t.Fatal("fork inherited evidence", got)
	}
	if _, err = s.Capture(context.Background(), Source{ID: src.ID, Kind: src.Kind, Author: src.Author, CheckedAt: src.CheckedAt}, []byte("edited proof")); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ConsumeKnowledge(q); err == nil || !strings.Contains(err.Error(), "stale proof") {
		t.Fatal("changed consumed source accepted", err)
	}
	// Old snapshots remain available even after proof replacement.
	if _, err = s.GetKnowledge(k.ID, snapshot, "", ""); err != nil {
		t.Fatal(err)
	}
}
func TestKnowledgeUnknownCorruptTypesBlockOnlyAffectedConsumption(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unknown", "payload", "missing-proof", "unknown-field", "corrupt-revision"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			s, _ := fixture(t)
			src := proof(t, s, "proof", "comment", "original evidence")
			put(t, s, decision("existing", scoped("src")))
			k := knowledge("bad", "flaky-test", "other", src)
			putKnowledge(t, s, k)
			before, _ := s.Read("")
			original := append([]byte{}, before.Knowledge[k.ID][0]...)
			_, err := s.Update(context.Background(), "", func(c *Catalog) error {
				m, _ := value.Object(c.Knowledge[k.ID][0])
				switch change {
				case "unknown":
					m["kind"] = "future-v2"
				case "payload":
					m["flake"] = "corrupt"
				case "missing-proof":
					m["sources"] = []any{"missing"}
				case "unknown-field":
					m["permission"] = "publish"
				case "corrupt-revision":
					m["revision"] = 99
				}
				raw, _ := value.Canonical(m)
				c.Knowledge[k.ID] = append(c.Knowledge[k.ID], raw)
				// Preserve a consistent revision for corruption cases other than the identity check.
				if change != "corrupt-revision" {
					m["revision"] = 2
					raw, _ = value.Canonical(m)
					c.Knowledge[k.ID][1] = raw
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = s.ConsumeKnowledge(Query{Paths: []string{"src/a.go"}}); err != nil {
				t.Fatal("unrelated corrupt knowledge blocked scope", err)
			}
			if _, _, err = s.ConsumeKnowledge(Query{Paths: []string{"other/a.go"}}); err == nil {
				t.Fatal("damaged selected knowledge accepted")
			}
			c, err := s.Read("")
			if err != nil || len(c.Decisions) != 1 || len(c.Knowledge[k.ID]) != 2 || string(c.Knowledge[k.ID][0]) != string(original) {
				t.Fatal("catalog/history was reset", c, err)
			}
		})
	}
}
func TestKnowledgePagesFreshSessionAndPinnedContinuations(t *testing.T) {
	t.Parallel()
	s, loc := fixture(t)
	src := proof(t, s, "proof", "comment", strings.Repeat("original proof bytes\n", 1000))
	for n := 0; n < 50; n++ {
		putKnowledge(t, s, knowledge(fmt.Sprintf("k-%02d", n), "flaky-test", "src", src))
	}
	q := Query{Paths: []string{"src/a.go"}}
	first, err := s.SearchKnowledge(q)
	if err != nil {
		t.Fatal(err)
	}
	if first["continuation"] == nil {
		t.Fatal("did not page index", first)
	}
	fresh, _ := New(loc, s.Repository, "")
	putKnowledge(t, fresh, knowledge("new", "flaky-test", "src", src))
	seen := map[string]bool{}
	page := first
	for {
		for _, raw := range value.List(page["matches"]) {
			id := value.String(value.Obj(raw)["id"])
			if seen[id] || id == "new" {
				t.Fatal("un-pinned page", id)
			}
			seen[id] = true
		}
		q.Continuation = value.String(page["continuation"])
		if q.Continuation == "" {
			break
		}
		page, err = fresh.SearchKnowledge(q)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(page)
		if len(b) > PageBytes {
			t.Fatal(len(b))
		}
	}
	if len(seen) != 50 {
		t.Fatal(len(seen))
	}
	q.Paths = []string{"changed"}
	q.Continuation = value.String(first["continuation"])
	if _, err = fresh.SearchKnowledge(q); err == nil {
		t.Fatal("changed query accepted")
	}
	// Exercise multi-page record and original proof reads through the actual service.
	large := knowledge("large", "flaky-test", "large", src)
	large.Flake.Observation = strings.Repeat("observation ", 400)
	putKnowledge(t, s, large)
	data := []byte{}
	proofData := []byte{}
	cursor := ""
	pages := 0
	for {
		p, err := fresh.GetKnowledge(large.ID, "", cursor, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := base64.StdEncoding.DecodeString(value.String(p["data"]))
		if p["kind"] == "knowledge_revision" {
			data = append(data, raw...)
		} else {
			proofData = append(proofData, raw...)
		}
		pages++
		b, _ := json.Marshal(p)
		if len(b) > PageBytes {
			t.Fatal(len(b))
		}
		cursor = value.String(p["continuation"])
		if cursor == "" {
			break
		}
	}
	if pages < 5 || value.Hash(proofData) != src.SHA256 {
		t.Fatal("record/proof were not paged", pages)
	}
	k, err := DecodeKnowledge(data)
	if err != nil || k.Flake.Observation != large.Flake.Observation {
		t.Fatal(k, err)
	}
	got := consume(t, fresh, Query{Paths: []string{"large/a.go"}})
	if len(value.List(got["entries"])) != 1 {
		t.Fatal(got)
	}
}
func TestKnowledgeExpiryProofDamageAndAreaFreshness(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "comment", "original evidence")
	a := Area{ID: "routing", Revision: 1, Name: "Routing", Description: "Request routing", Includes: []string{"requests"}, ConfusedWith: []string{}}
	if _, err := s.PutArea(context.Background(), "", a); err != nil {
		t.Fatal(err)
	}
	k := knowledge("area", "flaky-test", "src", src)
	k.Scope.Clauses[0].Areas = []AreaRef{{ID: a.ID, Revision: 1}}
	putKnowledge(t, s, k)
	q := Query{Paths: []string{"src/a.go"}, AreaAssertions: []string{a.ID}}
	first := consume(t, s, q)
	a.Revision = 2
	a.Description = "Changed routing boundary"
	if _, err := s.PutArea(context.Background(), "", a); err != nil {
		t.Fatal(err)
	}
	got := consume(t, s, q)
	if first["selection_fingerprint"] == got["selection_fingerprint"] {
		t.Fatal("area change did not invalidate")
	}
	k.Revision++
	k.Freshness.ValidUntil = "2026-12-12T00:00:00Z"
	putKnowledge(t, s, k)
	if _, _, err := s.ConsumeKnowledge(q); err == nil || !strings.Contains(err.Error(), "freshness") {
		t.Fatal("expired evidence consumed", err)
	}
	k.Revision++
	k.Freshness.ValidUntil = "2099-01-01T00:00:00Z"
	putKnowledge(t, s, k)
	if err := os.WriteFile(filepath.Join(s.Root, "proofs", src.SHA256), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConsumeKnowledge(q); err == nil {
		t.Fatal("corrupt proof consumed")
	}
}

func TestKnowledgeLegacyCatalogAndDamagedExtensionAreNeverReset(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "user", "existing design intent")
	put(t, s, decision("existing", scoped("src")))
	old, err := s.Read("")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot(old)
	raw, _ := value.Canonical(old)
	if strings.Contains(string(raw), `"knowledge"`) {
		t.Fatal("legacy empty catalog encoding changed")
	}
	putKnowledge(t, s, knowledge("typed", "flaky-test", "src", src))
	c, err := s.Read("")
	if err != nil || !value.Equal(c.Decisions, old.Decisions) || !value.Equal(c.Coverage, old.Coverage) {
		t.Fatal("new knowledge changed decision coverage", c, err)
	}
	historical, err := s.Read(snapshot)
	if err != nil || Snapshot(historical) != snapshot || historical.Knowledge != nil {
		t.Fatal("legacy immutable snapshot changed", err)
	}
	// A corrupt extension cannot be interpreted as an empty, permissive catalog.
	raw, _ = value.Canonical(c)
	m, _ := value.Object(raw)
	m["knowledge"] = nil
	damaged, _ := value.Canonical(m)
	hash := value.Hash(damaged)
	if err = storage.Atomic(filepath.Join(s.Root, "snapshots", hash+".json"), damaged); err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(filepath.Join(s.Root, "head.json"), value.Map{"contract": Contract, "snapshot": hash}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Read(""); err == nil {
		t.Fatal("null knowledge extension became empty catalog")
	}
	if _, err = s.PutKnowledge(context.Background(), "", knowledge("more", "flaky-test", "src", src)); err == nil {
		t.Fatal("writer reset corrupt catalog")
	}
	if _, err = s.Read(snapshot); err != nil {
		t.Fatal("lost legacy recovery snapshot", err)
	}
}

func TestKnowledgeDamagedRoutingCannotProveIsolation(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "comment", "evidence")
	putKnowledge(t, s, knowledge("typed", "flaky-test", "other", src))
	if _, err := s.Update(context.Background(), "", func(c *Catalog) error {
		m, _ := value.Object(c.Knowledge["typed"][0])
		scope := value.Obj(m["scope"])
		scope["future_scope"] = true
		raw, _ := value.Canonical(m)
		c.Knowledge["typed"][0] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ConsumeKnowledge(Query{Paths: []string{"src/a.go"}}); err == nil {
		t.Fatal("unknown routing semantics falsely proved isolation")
	}
}

func TestKnowledgeIntegrationAncestryIsSelective(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "comment", "integration provenance")
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	git(t, dir, "commit", "--allow-empty", "-m", "before integration")
	before := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "commit", "--allow-empty", "-m", "integration")
	integrated := git(t, dir, "rev-parse", "HEAD")
	k := knowledge("integrated", "integration-capability", "src", src)
	k.MergeCommit = integrated
	k.Scope.Clauses[0].Branches = []string{"main"}
	putKnowledge(t, s, k)
	q := Query{Paths: []string{"src/a.go"}, Branch: "topic", Revision: before}
	check := func(want bool) {
		t.Helper()
		inherited, exists := q.CommitContext[integrated]
		if !exists || inherited != want {
			t.Fatalf("expected freshly verified ancestry exists=true inherited=%v; got %v", want, q.CommitContext)
		}
		got := consume(t, s, q)
		entries := value.List(got["entries"])
		if !want {
			if len(entries) != 0 {
				t.Fatal("evidence escaped verified exclusion", got)
			}
			return
		}
		if len(entries) != 1 || value.Obj(entries[0])["applicability"] != "applicable" || len(value.List(value.Obj(entries[0])["uncertain"])) != 0 {
			t.Fatal("integration was not verified applicable", got)
		}
	}
	var err error
	for _, revision := range []string{before, before, integrated, integrated, before, integrated} {
		q.Revision = revision
		q, err = s.PopulateCommitContext(context.Background(), dir, q)
		if err != nil {
			t.Fatal(err)
		}
		check(revision == integrated)
	}
	// A disjoint/foreign record must not require history inspection for another task.
	q = Query{Paths: []string{"other/a.go"}}
	if _, err = s.PopulateCommitContext(context.Background(), t.TempDir(), q); err != nil {
		t.Fatal("unrelated integration evidence forced a Git/history dependency", err)
	}
	overlay := knowledge("foreign", "integration-capability", "other", src)
	overlay.MergeCommit = integrated
	overlay.OverlayPR = "https://" + s.Repository + "/pull/9"
	putKnowledge(t, s, overlay)
	if _, err = s.PopulateCommitContext(context.Background(), t.TempDir(), q); err != nil {
		t.Fatal("foreign PR evidence forced history inspection", err)
	}
}

func TestKnowledgeDirectoryConsumptionPreservesDefinitiveExclusions(t *testing.T) {
	t.Parallel()
	for _, dimension := range []string{"condition", "branch", "version", "disjoint-clause"} {
		t.Run(dimension, func(t *testing.T) {
			t.Parallel()
			s, loc := fixture(t)
			src := proof(t, s, "proof", "comment", "applicable observation")
			excludedSource := proof(t, s, "excluded-proof", "comment", "excluded observation")
			putKnowledge(t, s, knowledge("applicable", "flaky-test", "src", src))
			q := Query{Directories: []string{"src/net"}, Branch: "main", Version: "v1", Conditions: map[string]bool{"enabled": false}}
			before := consume(t, s, q)
			excluded := knowledge("excluded", "flaky-test", "src", excludedSource)
			switch dimension {
			case "condition":
				excluded.Scope.Clauses[0].Conditions = []string{"enabled"}
			case "branch":
				excluded.Scope.Clauses[0].Branches = []string{"release"}
			case "version":
				excluded.Scope.Clauses[0].Versions = []string{"v2"}
			case "disjoint-clause":
				excluded.Scope.Clauses[0].Conditions = []string{"enabled"}
				excluded.Scope.Clauses = append(excluded.Scope.Clauses, Clause{Paths: []Selector{{Kind: "directory", Path: "other"}}})
			}
			// An expired excluded record must never block a fresh directory consumer.
			excluded.Freshness.ValidUntil = "2026-12-12T00:00:00Z"
			putKnowledge(t, s, excluded)
			got := consume(t, s, q)
			if got["selection_fingerprint"] != before["selection_fingerprint"] || len(value.List(got["entries"])) != 1 {
				t.Fatal("definitive directory exclusion entered consumed evidence", got)
			}
			index, err := s.SearchKnowledge(q)
			if err != nil || len(value.List(index["matches"])) != 1 {
				t.Fatal("directory search revived excluded record", index, err)
			}
			excluded.Revision++
			excluded.Flake.Observation = "Changed excluded observation"
			putKnowledge(t, s, excluded)
			if err = os.WriteFile(filepath.Join(s.Root, "proofs", excludedSource.SHA256), []byte("damaged excluded proof"), 0600); err != nil {
				t.Fatal(err)
			}
			if got = consume(t, s, q); got["selection_fingerprint"] != before["selection_fingerprint"] {
				t.Fatal("excluded record revision invalidated directory work", got)
			}
			// Fresh-session public resolution uses the same directory semantics.
			directory := t.TempDir()
			git(t, directory, "init")
			q.Directory = directory
			raw, _ := json.Marshal(q)
			resolved, err := ReadToolInContext(context.Background(), loc, "resolve_knowledge_context", raw, ReadContext{Repository: s.Repository}, nil)
			if err != nil || resolved["selection_fingerprint"] != before["selection_fingerprint"] {
				t.Fatal("public directory resolver consumed excluded evidence", resolved, err)
			}
		})
	}
}

func TestKnowledgeDirectoryQueriesKeepOnlyConservativeOverlaps(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "comment", "scope overlap")
	for id, scope := range map[string]Scope{
		"ancestor":          scoped("src"),
		"descendant":        scoped("src/net/deep"),
		"glob":              {Statement: "Source glob", Clauses: []Clause{{Paths: []Selector{{Kind: "glob", Path: "src/**/*.go"}}}}},
		"unknown-condition": {Statement: "Conditional source", Clauses: []Clause{{Paths: []Selector{{Kind: "directory", Path: "src"}}, Conditions: []string{"unknown"}}}},
		"unrelated":         scoped("other"),
	} {
		k := knowledge(id, "flaky-test", "src", src)
		k.Scope = scope
		putKnowledge(t, s, k)
	}
	q := Query{Directories: []string{"src/net"}}
	got := consume(t, s, q)
	if len(value.List(got["entries"])) != 4 {
		t.Fatal("lost conservative directory overlaps or selected disjoint paths", got)
	}
	for _, entry := range value.List(got["entries"]) {
		if value.Obj(entry)["applicability"] != "uncertain" {
			t.Fatal("directory became actual task-path evidence", entry)
		}
	}
	// Even an unknown unrelated type cannot enlarge this directory selection.
	if _, err := s.Update(context.Background(), "", func(c *Catalog) error {
		m, _ := value.Object(c.Knowledge["unrelated"][0])
		m["kind"] = "future-kind"
		raw, _ := value.Canonical(m)
		c.Knowledge["unrelated"][0] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after := consume(t, s, q); after["selection_fingerprint"] != got["selection_fingerprint"] {
		t.Fatal("disjoint unknown type changed selection", after)
	}
}

func TestKnowledgeUncertaintyGuidanceUsesKnowledgeGetter(t *testing.T) {
	t.Parallel()
	s, loc := fixture(t)
	src := proof(t, s, "proof", "comment", "observed evidence")
	k := knowledge("knowledge-only", "flaky-test", "src", src)
	k.Scope.Clauses[0].Conditions = []string{"one", "two", "three", "four", "five", "six"}
	putKnowledge(t, s, k)
	page, err := s.SearchKnowledge(Query{Paths: []string{"src/a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	page = normalize(t, page)
	match := value.Obj(value.List(page["matches"])[0])
	uncertain := value.List(match["uncertain"])
	if len(uncertain) != 5 || value.String(uncertain[4]) != "additional detail in get_knowledge" {
		t.Fatal("knowledge uncertainty directed caller to a different catalog", match)
	}
	directory := t.TempDir()
	git(t, directory, "init")
	input, _ := json.Marshal(value.Map{"directory": directory, "id": match["proof"], "snapshot": page["snapshot"]})
	detail, err := ReadToolInContext(context.Background(), loc, "get_knowledge", input, ReadContext{Repository: s.Repository}, nil)
	if err != nil {
		t.Fatal("advertised knowledge detail cannot be read", err)
	}
	data, err := base64.StdEncoding.DecodeString(value.String(detail["data"]))
	if err != nil {
		t.Fatal(err)
	}
	original, err := DecodeKnowledge(data)
	if err != nil || len(original.Scope.Clauses[0].Conditions) != 6 {
		t.Fatal("detail lost full uncertainty context", original, err)
	}
	// The longstanding decision helper must still direct its callers to decisions.
	d := decision("decision-only", k.Scope)
	put(t, s, d)
	decisions, err := s.Search(Query{Paths: []string{"src/a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	matches := decisions["matches"].([]Match)
	if len(matches) != 1 || matches[0].Uncertain[4] != "additional detail in get_decision" {
		t.Fatal("decision diagnostic changed", decisions)
	}
}

func TestKnowledgeDocumentationURLRequiresValidHTTPSIdentity(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	src := proof(t, s, "proof", "comment", "captured documentation")
	k := knowledge("documentation", "external-documentation", "src", src)
	before, err := s.Read("")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot(before)
	for n, raw := range []string{"https://", "https:///missing-host", "https://:443/reference", "https://docs.example.test/reference\nchapter", "https://docs.example.test/reference\tchapter", "https://bad host/reference", "https://docs.example.test/%zz", "http://docs.example.test/reference", "/relative/reference"} {
		k.ID = fmt.Sprintf("invalid-doc-%d", n)
		k.Documentation.URL = raw
		if _, err := s.PutKnowledge(context.Background(), "", k); err == nil {
			t.Errorf("admitted malformed required HTTPS URL %q", raw)
		}
	}
	unchanged, err := s.Read("")
	if err != nil || Snapshot(unchanged) != snapshot {
		t.Fatal("rejected URL admission changed catalog/history", err)
	}
	for n, raw := range []string{"https://docs.example.test/v1#overview", "https://docs.example.test:443/reference?version=1"} {
		k.ID = fmt.Sprintf("valid-doc-%d", n)
		k.Documentation.URL = raw
		putKnowledge(t, s, k)
	}
	// Retained corrupt payloads block affected consumption without resetting history.
	k.ID = "retained"
	k.Documentation.URL = "https://docs.example.test/v1"
	putKnowledge(t, s, k)
	if _, err = s.Update(context.Background(), "", func(c *Catalog) error {
		m, _ := value.Object(c.Knowledge[k.ID][0])
		value.Obj(m["documentation"])["url"] = "https://"
		raw, _ := value.Canonical(m)
		c.Knowledge[k.ID][0] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ConsumeKnowledge(Query{Paths: []string{"src/a.go"}}); err == nil {
		t.Fatal("consumed malformed retained documentation URL")
	}
	c, err := s.Read("")
	if err != nil || len(c.Knowledge[k.ID]) != 1 || len(c.Knowledge) != 3 {
		t.Fatal("damaged URL reset existing records", c, err)
	}
}
