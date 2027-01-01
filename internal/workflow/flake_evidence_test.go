package workflow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const knownFlakeWorkflow = ".github/workflows/test.yml"
const knownFlakeTest = "fixture::TestIntermittent"
const knownFlakeOutput = "    app_test.go:7: connection timed out"

func makeFlakeArchive(t *testing.T, name, test, output, outcome string, additional ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name + "/3_Run go test.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{"##[group]Run go test -json ./...", "go test -json ./...", "shell: /usr/bin/bash -e {0}", "##[endgroup]"}
	events := []value.Map{{"Action": "start", "Package": "fixture"}}
	for _, name := range append([]string{test}, additional...) {
		events = append(events,
			value.Map{"Action": "run", "Package": "fixture", "Test": name},
			value.Map{"Action": "output", "Package": "fixture", "Test": name, "Output": output + "\n"},
			value.Map{"Action": outcome, "Package": "fixture", "Test": name})
	}
	events = append(events, value.Map{"Action": outcome, "Package": "fixture"})
	for _, event := range events {
		row, err := value.Canonical(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(row))
	}
	if _, err = w.Write([]byte(strings.Join(lines, "\n") + "\n")); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func flakeFixtureIssue(t *testing.T, declaration flakeDeclaration) value.Map {
	t.Helper()
	raw, err := value.Canonical(declaration)
	if err != nil {
		t.Fatal(err)
	}
	return value.Map{"number": 42, "state": "open", "html_url": "https://github.com/o/r/issues/42",
		"user": value.Map{"id": 77}, "author_association": "OWNER",
		"body":       "```dk-flaky\n" + string(raw) + "\n```",
		"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z"}
}

func flakeAttemptResponses(run, attempt, id int, head, workflow, name, outcome, ended string) (value.Map, value.Map) {
	a := value.Map{"id": run, "run_attempt": attempt, "status": "completed", "head_sha": head, "path": workflow,
		"workflow_id": 7, "repository": value.Map{"full_name": "o/r"}, "head_repository": value.Map{"full_name": "o/r"}}
	job := value.Map{"id": id, "head_sha": head, "run_id": run, "run_attempt": attempt, "name": name, "status": "completed",
		"conclusion": outcome, "completed_at": ended,
		"steps": []any{value.Map{"number": 3, "status": "completed", "conclusion": outcome}}}
	return a, value.Map{"total_count": 1, "jobs": []any{job}}
}

func newFlakeProofFixture(t *testing.T) (*Runtime, *decisions.Store, github.Pull, value.Map, value.Map, map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	const repository = "github.com/o/r"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	loc := storage.Locations{Home: t.TempDir()}
	r := &Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}}, Locations: loc, Directory: dir, Repository: repository}
	e := flakeDeclaration{Workflow: knownFlakeWorkflow, Job: "failed", Test: knownFlakeTest,
		Signature: value.MustDigest([]string{knownFlakeOutput}), Version: &decisions.FlakeVersion{Path: "VERSION", Values: []string{"1.2"}},
		Flaky: new(true), Failure: flakeRunRef{10, 1, 101}}
	issue := flakeFixtureIssue(t, e)
	responses := map[string]any{"repos/o/r/issues/42": issue,
		"repos/o/r/contents/VERSION?ref=" + head: flakeFixtureVersion("1.2")}
	for _, run := range []struct{ run, id int }{{10, 101}, {11, 100}} {
		ref := fmt.Sprintf("repos/o/r/actions/runs/%d/attempts/1", run.run)
		responses[ref], responses[ref+"/jobs?per_page=100"] = flakeAttemptResponses(run.run, 1, run.id, head, knownFlakeWorkflow, "failed", "failure", "2026-12-01T00:00:00Z")
	}
	archive := makeFlakeArchive(t, "failed", "TestIntermittent", knownFlakeOutput, "fail")
	archives := map[string][]byte{
		"repos/o/r/actions/runs/10/attempts/1/logs": archive,
		"repos/o/r/actions/runs/11/attempts/1/logs": archive,
	}
	r.API = repairEvidenceAPI{call: func(_ context.Context, method, endpoint string, _ value.Map) (any, error) {
		if raw, ok := responses[endpoint]; method == "GET" && ok {
			return raw, nil
		}
		return nil, fmt.Errorf("unavailable fixture API %s %s", method, endpoint)
	}, read: func(_ context.Context, endpoint string, limit int) ([]byte, bool, error) {
		if raw, ok := archives[endpoint]; ok {
			return raw, len(raw) > limit, nil
		}
		return nil, false, errors.New("unavailable fixture log")
	}}
	store, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	req := Request{ID: "discover", Invocation: config.Invocation{Skill: ciFlakesSkill}}
	out, err := r.discoverFlakeEvidence(ctx, req, store, value.Map{"issues": []any{42}})
	if err != nil || len(value.List(out.Report["flakes"])) != 1 {
		t.Fatal(out, err)
	}
	check := value.Map{"link": "job-link", "bucket": "fail", "app": "github-actions", "name": "failed", "status": "completed",
		"conclusion": "failure", "workflow": 7, "run_id": 11, "attempt": 1, "job_attempt": 1, "job_id": 100}
	snapshot := value.Map{"result": "failure", "raw_result": "failure", "round_version": 1, "head": head, "checks": []any{check},
		"workflows":       []any{value.Map{"run_id": 11, "attempt": 1, "workflow_id": 7, "status": "completed", "conclusion": "failure"}},
		"required_checks": []any{value.Map{"name": "failed", "app_id": 7}}}
	check["app_id"] = 7
	return r, store, github.Pull{Head: head, Repository: "o/r", HeadRepository: "o/r"}, snapshot, value.Map(responses), archives
}

func flakeFixtureVersion(v string) value.Map {
	return value.Map{"type": "file", "path": "VERSION", "encoding": "base64", "size": len(v),
		"content": base64.StdEncoding.EncodeToString([]byte(v))}
}

func reviseFlakeFixtureScope(t *testing.T, store *decisions.Store, clauses []decisions.Clause, merge string) decisions.Knowledge {
	t.Helper()
	records, err := store.CurrentFlakes("")
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	record := records[0]
	record.Revision++
	record.Scope.Clauses = clauses
	record.MergeCommit = merge
	if _, err := store.PutKnowledge(context.Background(), "", record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestFlakeCIExcludesUnsupportedKnowledgeScope(t *testing.T) {
	t.Parallel()
	scopes := []struct {
		name   string
		clause decisions.Clause
		merge  string
	}{
		{name: "branch", clause: decisions.Clause{RepositoryWide: true, Branches: []string{"release"}, Versions: []string{"1.2"}}},
		{name: "path", clause: decisions.Clause{Paths: []decisions.Selector{{Kind: "file", Path: "release/test.go"}}, Versions: []string{"1.2"}}},
		{name: "excluded-path", clause: decisions.Clause{RepositoryWide: true, Exclusions: []decisions.Selector{{Kind: "directory", Path: "tests"}}, Versions: []string{"1.2"}}},
		{name: "condition", clause: decisions.Clause{RepositoryWide: true, Conditions: []string{"on release runners"}, Versions: []string{"1.2"}}},
		{name: "excluded-condition", clause: decisions.Clause{RepositoryWide: true, ExcludedConditions: []string{"on development runners"}, Versions: []string{"1.2"}}},
		{name: "contradictory-version", clause: decisions.Clause{RepositoryWide: true, Versions: []string{"2.0"}}},
		{name: "merge-ancestry", clause: decisions.Clause{RepositoryWide: true, Versions: []string{"1.2"}}, merge: strings.Repeat("b", 40)},
	}
	for _, scope := range scopes {
		t.Run(scope.name, func(t *testing.T) {
			t.Parallel()
			r, store, pull, snapshot, _, _ := newFlakeProofFixture(t)
			pull.HeadRef = "work"
			reviseFlakeFixtureScope(t, store, []decisions.Clause{scope.clause}, scope.merge)
			got, err := r.verifyRoundFlakes(context.Background(), pull, snapshot)
			if err != nil || got["result"] == "known_flakes" || got["result"] == "success" || got["flake_rerun_proof"] != nil {
				t.Fatal(got, err)
			}
		})
	}
}

func TestFlakeDiscoveryRestoresSupportedScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, store, pull, snapshot, _, _ := newFlakeProofFixture(t)
	old := reviseFlakeFixtureScope(t, store, []decisions.Clause{{RepositoryWide: true, Branches: []string{"release"}, Versions: []string{"1.2"}}}, "")
	before, err := store.Read("")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{ID: "rediscover", Invocation: config.Invocation{Skill: ciFlakesSkill}}
	for range 2 {
		out, err := r.discoverFlakeEvidence(ctx, request, store, value.Map{"issues": []any{42}})
		rows := value.List(out.Report["flakes"])
		if err != nil || len(rows) != 1 || value.Obj(rows[0])["knowledge"] != old.ID || !value.Equal(value.Obj(rows[0])["revision"], old.Revision+1) {
			t.Fatal(out, err)
		}
	}
	after, err := store.Read("")
	if err != nil || len(after.Knowledge[old.ID]) != 3 || !bytes.Equal(after.Knowledge[old.ID][1], before.Knowledge[old.ID][1]) {
		t.Fatal("discovery failed to retain the prior scope revision", err)
	}
	got, err := r.verifyRoundFlakes(ctx, pull, snapshot)
	if err != nil || got["result"] != "known_flakes" || !value.Text(got["flake_rerun_proof"]) {
		t.Fatal(got, err)
	}
}

func newFlakeOverlayFixture(t *testing.T) (*Runtime, *decisions.Store, github.Pull, value.Map, value.Map, decisions.Knowledge) {
	t.Helper()
	ctx := context.Background()
	r, collected, pull, snapshot, data, _ := newFlakeProofFixture(t)
	old := reviseFlakeFixtureScope(t, collected, []decisions.Clause{{RepositoryWide: true, Branches: []string{"release"}, Versions: []string{"1.2"}}}, "")
	catalog, err := collected.Read("")
	if err != nil {
		t.Fatal(err)
	}
	// Seed a separate catalog with the same issue proof captured in a PR overlay.
	r.Locations = storage.Locations{Home: t.TempDir()}
	store, err := r.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := value.Canonical(data["repos/o/r/issues/42"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Capture(ctx, catalog.Sources[old.Sources[0]], raw); err != nil {
		t.Fatal(err)
	}
	old.Revision = 1
	return r, store, pull, snapshot, data, old
}

func TestFlakeCIRespectsPROverlays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, store, pull, snapshot, _, old := newFlakeOverlayFixture(t)
	overlay := "https://github.com/o/r/pull/1"
	old.OverlayPR = overlay
	if _, err := store.PutKnowledge(ctx, "", old); err != nil {
		t.Fatal(err)
	}
	r.PR = "https://GitHub.com/O/R/pull/1"
	request := Request{ID: "rediscover-overlay", Invocation: config.Invocation{Skill: ciFlakesSkill},
		Inputs: value.Map{"flakes": value.Map{"mode": "discover", "issues": []any{42}}}}
	out, err := r.flakeEvidence(ctx, request)
	rows := value.List(out.Report["flakes"])
	if err != nil || len(rows) != 1 || value.Obj(rows[0])["knowledge"] != old.ID || !value.Equal(value.Obj(rows[0])["revision"], 2) {
		t.Fatal(out, err)
	}
	for _, pr := range []string{"https://github.com/o/r/pull/2", overlay} {
		r.PR = pr
		got, err := r.verifyRoundFlakes(ctx, pull, snapshot)
		wantKnown := pr == overlay
		if err != nil || (got["result"] == "known_flakes") != wantKnown || value.Text(got["flake_rerun_proof"]) != wantKnown {
			t.Fatal(pr, got, err)
		}
	}
}

func TestFlakeDiscoveryRoutesForeignOverlays(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no-PR", "foreign-PR", "fallback-overlay", "fallback-unrelated-record"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, store, pull, snapshot, data, old := newFlakeOverlayFixture(t)
			old.OverlayPR = "https://github.com/o/r/pull/1"
			if _, err := store.PutKnowledge(ctx, "", old); err != nil {
				t.Fatal(err)
			}
			fallbackID := "flake-repository-" + strings.TrimPrefix(old.ID, "flake-")
			if name != "no-PR" {
				r.PR = "https://github.com/o/r/pull/2"
			}
			issues := []any{42}
			collision := strings.HasPrefix(name, "fallback-")
			if collision {
				occupied := old
				occupied.ID, occupied.OverlayPR = fallbackID, r.PR
				if name == "fallback-unrelated-record" {
					flake := *occupied.Flake
					flake.Test = "fixture::TestUnrelated"
					occupied.Flake, occupied.OverlayPR = &flake, ""
				}
				if _, err := store.PutKnowledge(ctx, "", occupied); err != nil {
					t.Fatal(err)
				}
				data["repos/o/r/issues/43"] = value.Merge(value.Obj(data["repos/o/r/issues/42"]), value.Map{"number": 43, "html_url": "https://github.com/o/r/issues/43"})
				issues = append(issues, 43)
			}
			before, err := store.Read("")
			if err != nil {
				t.Fatal(err)
			}
			request := Request{ID: "rediscover", Invocation: config.Invocation{Skill: ciFlakesSkill},
				Inputs: value.Map{"flakes": value.Map{"mode": "discover", "issues": issues}}}
			for range 2 {
				out, err := r.flakeEvidence(ctx, request)
				flakes, unresolved := value.List(out.Report["flakes"]), value.List(out.Report["unresolved"])
				if err != nil || len(flakes) != 1 || !value.Equal(value.Obj(flakes[0])["revision"], 1) {
					t.Fatal(out, err)
				}
				if collision {
					want := []any{value.Map{"issue": 42, "test": knownFlakeTest, "reason": errFlakeScopeCollision.Error()}}
					if !value.Equal(value.Obj(flakes[0])["issue"], 43) || !value.Equal(unresolved, want) {
						t.Fatal(out)
					}
				} else if value.Obj(flakes[0])["knowledge"] != fallbackID || len(unresolved) != 0 {
					t.Fatal(out)
				}
			}
			after, err := store.Read("")
			if err != nil || len(after.Knowledge) != len(before.Knowledge)+1 || !value.Equal(after.Knowledge[old.ID], before.Knowledge[old.ID]) {
				t.Fatal("discovery changed the foreign overlay or used an unbounded fallback", err)
			}
			if collision {
				if !value.Equal(after.Knowledge[fallbackID], before.Knowledge[fallbackID]) {
					t.Fatal("repository fallback modified an overlay")
				}
				return
			}
			latest, err := decisions.DecodeKnowledge(after.Knowledge[fallbackID][0])
			if err != nil || latest.OverlayPR != "" {
				t.Fatal(latest, err)
			}
			got, err := r.verifyRoundFlakes(ctx, pull, snapshot)
			if err != nil || got["result"] != "known_flakes" || !value.Text(got["flake_rerun_proof"]) {
				t.Fatal(got, err)
			}
		})
	}
}

type competeForFlakeScope struct {
	*decisions.Store
	beforePut func(decisions.Knowledge)
}

func (s competeForFlakeScope) PutKnowledge(ctx context.Context, expected string, k decisions.Knowledge) (decisions.Catalog, error) {
	s.beforePut(k)
	return s.Store.PutKnowledge(ctx, expected, k)
}

func TestFlakeDiscoveryRechecksScopeOnConcurrentCatalogChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, store, _, _, data, old := newFlakeOverlayFixture(t)
	collector, err := newFlakeCollector(r.API, r.Repository, 2)
	if err != nil {
		t.Fatal(err)
	}
	issue := value.Obj(data["repos/o/r/issues/42"])
	declarations, err := decodeFlakeDeclarations(value.String(issue["body"]))
	if err != nil || len(declarations) != 1 {
		t.Fatal(declarations, err)
	}
	d := declarations[0]
	proof, err := collector.prove(ctx, 42, d, issue)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{old.ID, "flake-repository-" + strings.TrimPrefix(old.ID, "flake-")}
	writes := 0
	competing := competeForFlakeScope{Store: store, beforePut: func(k decisions.Knowledge) {
		if writes >= len(ids) || k.ID != ids[writes] || k.OverlayPR != "" {
			t.Fatal("unexpected write route", k.ID, k.OverlayPR)
		}
		writes++
		foreign := old
		foreign.ID, foreign.OverlayPR = k.ID, "https://github.com/o/r/pull/1"
		if _, err := store.PutKnowledge(ctx, "", foreign); err != nil {
			t.Fatal(err)
		}
	}}
	record, err := collector.persist(ctx, competing, "", d, proof, issue, 24*time.Hour)
	if !errors.Is(err, errFlakeScopeCollision) || record.ID != "" || writes != 2 {
		t.Fatal(record, err, writes)
	}
	catalog, err := store.Read("")
	if err != nil || len(catalog.Knowledge) != 2 {
		t.Fatal(catalog.Knowledge, err)
	}
	for _, id := range ids {
		if len(catalog.Knowledge[id]) != 1 {
			t.Fatal("CAS retry altered a foreign history", id)
		}
	}
}

func TestScopedFlakeEvidenceReverifiesSupportingIssueAndAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, name := range []string{"exact", "expired", "edited-issue", "contradictory-declaration", "withdrawal-after-expiry", "excluded-withdrawal", "closed-issue", "unavailable-issue", "old-log-changed", "old-log-unavailable", "test-changed",
		"signature-changed", "version-changed", "workflow-changed", "job-changed", "wrong-attempt", "cancelled", "skipped-required", "missing-required", "another-failure"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, store, pull, snapshot, data, logs := newFlakeProofFixture(t)
			check := value.Obj(value.List(snapshot["checks"])[0])
			issue := value.Obj(data["repos/o/r/issues/42"])
			if name == "expired" || name == "withdrawal-after-expiry" {
				records, err := store.CurrentFlakes("")
				if err != nil || len(records) != 1 {
					t.Fatal(records, err)
				}
				record := records[0]
				record.Revision++
				record.Freshness.ObservedAt = "2025-01-01T00:00:00Z"
				record.Freshness.ValidUntil = "2025-01-02T00:00:00Z"
				if _, err = store.PutKnowledge(ctx, "", record); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "edited-issue":
				issue["body"] = value.String(issue["body"]) + "\nIssue changed"
			case "contradictory-declaration", "withdrawal-after-expiry", "excluded-withdrawal":
				if name == "excluded-withdrawal" {
					pull.HeadRef = "work"
					reviseFlakeFixtureScope(t, store, []decisions.Clause{{RepositoryWide: true, Branches: []string{"release"}, Versions: []string{"1.2"}}}, "")
				}
				data["repos/o/r/issues/43"] = value.Merge(issue, value.Map{"number": 43, "html_url": "https://github.com/o/r/issues/43"})
				req := Request{ID: "another-active-issue", Invocation: config.Invocation{Skill: ciFlakesSkill}}
				out, err := r.discoverFlakeEvidence(ctx, req, store, value.Map{"issues": []any{43}})
				if err != nil || len(value.List(out.Report["flakes"])) != 1 {
					t.Fatal(out, err)
				}
				issue["body"] = strings.Replace(value.String(issue["body"]), `"flaky":true`, `"flaky":false`, 1)
			case "closed-issue":
				issue["state"] = "closed"
			case "unavailable-issue":
				delete(data, "repos/o/r/issues/42")
			case "old-log-changed":
				logs["repos/o/r/actions/runs/10/attempts/1/logs"] = makeFlakeArchive(t, "failed", "TestIntermittent", "different old signature", "fail")
			case "old-log-unavailable":
				delete(logs, "repos/o/r/actions/runs/10/attempts/1/logs")
			case "test-changed":
				logs["repos/o/r/actions/runs/11/attempts/1/logs"] = makeFlakeArchive(t, "failed", "TestOther", knownFlakeOutput, "fail")
			case "signature-changed":
				logs["repos/o/r/actions/runs/11/attempts/1/logs"] = makeFlakeArchive(t, "failed", "TestIntermittent", "different failure output", "fail")
			case "version-changed":
				data["repos/o/r/contents/VERSION?ref="+pull.Head] = flakeFixtureVersion("2.0")
			case "workflow-changed":
				value.Obj(data["repos/o/r/actions/runs/11/attempts/1"])["path"] = ".github/workflows/other.yml"
			case "job-changed":
				check["name"] = "other"
			case "wrong-attempt":
				check["attempt"] = 2
			case "cancelled":
				check["bucket"] = "cancel"
			case "skipped-required":
				check["bucket"] = "skipping"
			case "missing-required":
				snapshot["required_checks"] = []any{value.Map{"name": "missing"}}
			case "another-failure":
				snapshot["checks"] = append(value.List(snapshot["checks"]), value.Merge(check, value.Map{"name": "different", "link": "other-link"}))
			}
			decision, err := r.verifyRoundFlakes(ctx, pull, snapshot)
			if name == "exact" || name == "excluded-withdrawal" {
				proof := value.Obj(decision["flake_checks"])
				if err != nil || decision["result"] != "known_flakes" || len(value.List(proof["reverified"])) != 1 ||
					!value.Text(decision["flake_rerun_proof"]) {
					t.Fatal(decision, err)
				}
				obs := value.Obj(value.List(proof["reverified"])[0])
				expectedIssue := "https://github.com/o/r/issues/42"
				if name == "excluded-withdrawal" {
					expectedIssue = "https://github.com/o/r/issues/43"
				}
				if value.Obj(obs["scope"])["version"] != "1.2" || obs["issue_url"] != expectedIssue {
					t.Fatal(obs)
				}
			} else if decision["result"] == "known_flakes" || decision["result"] == "success" || decision["flake_rerun_proof"] != nil {
				t.Fatal("bad evidence established successful/rerunnable CI", decision, err)
			}
			if name == "contradictory-declaration" || name == "withdrawal-after-expiry" {
				proof := value.Obj(decision["flake_checks"])
				unresolved := value.List(proof["unresolved"])
				if len(unresolved) != 1 || !strings.Contains(value.String(value.Obj(unresolved[0])["reason"]), "explicitly withdraws") {
					t.Fatal(decision, err)
				}
			}
		})
	}
}

func TestFlakeIssueRequiresMaintainerOrExactNamedPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, scenario := range []string{"author-only", "independent-pass", "aggregate-only"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			r, store, pull, _, data, logs := newFlakeProofFixture(t)
			d := flakeDeclaration{Workflow: knownFlakeWorkflow, Job: "failed", Test: knownFlakeTest,
				Signature: value.MustDigest([]string{knownFlakeOutput}), Revisions: []string{pull.Head}, Flaky: new(true), Failure: flakeRunRef{10, 1, 101}}
			if scenario != "author-only" {
				d.Pass = &flakeRunRef{10, 2, 201}
				a, jobs := flakeAttemptResponses(10, 2, 201, pull.Head, knownFlakeWorkflow, "failed", "success", "2026-12-02T00:00:00Z")
				data["repos/o/r/actions/runs/10/attempts/2"], data["repos/o/r/actions/runs/10/attempts/2/jobs?per_page=100"] = a, jobs
				test := "TestIntermittent"
				if scenario == "aggregate-only" {
					test = "TestDifferent"
				}
				logs["repos/o/r/actions/runs/10/attempts/2/logs"] = makeFlakeArchive(t, "failed", test, "test completed", "pass")
			}
			other := flakeFixtureIssue(t, d)
			data["repos/o/r/issues/43"] = value.Merge(other, value.Map{"number": 43, "html_url": "https://github.com/o/r/issues/43", "author_association": "NONE"})
			req := Request{ID: "contributor-issue", Invocation: config.Invocation{Skill: ciFlakesSkill}}
			out, err := r.discoverFlakeEvidence(ctx, req, store, value.Map{"issues": []any{43}})
			if err != nil || (len(value.List(out.Report["flakes"])) == 1) != (scenario == "independent-pass") {
				t.Fatal(out, err)
			}
		})
	}
}

func TestKnownFlakeRerunWaitsForSuccessfulCurrentAttempt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"lost-response", "changed-before-send"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			knownFlakeRerun(t, mode)
		})
	}
}

func knownFlakeRerun(t *testing.T, mode string) {
	t.Helper()
	x := newCIRepairFixture(t, "unknown")
	attempt, sends, issueReads := 1, 0, 0
	const historical = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	archive := makeFlakeArchive(t, "failed", "TestIntermittent", knownFlakeOutput, "fail")
	issue := flakeFixtureIssue(t, flakeDeclaration{Workflow: knownFlakeWorkflow, Job: "failed", Test: knownFlakeTest,
		Signature: value.MustDigest([]string{knownFlakeOutput}), Version: &decisions.FlakeVersion{Path: "VERSION", Values: []string{"1.2"}},
		Flaky: new(true), Failure: flakeRunRef{10, 1, 101}})
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, attempt, false)
		for i := range checks {
			value.Obj(checks[i])["html_url"] = fmt.Sprintf("https://github.com/o/r/actions/runs/11/job/%d", attempt*100+i)
		}
		if attempt == 2 {
			value.Obj(checks[0])["conclusion"] = "success"
			value.Obj(jobs[0])["conclusion"] = "success"
			value.Obj(runs[0])["conclusion"] = "success"
		}
		return checks, runs, jobs
	}
	previous := x.f.runtimeSetup
	var seeded bool
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		a := r.API.(repairEvidenceAPI)
		base, read := a.call, a.read
		a.read = func(ctx context.Context, endpoint string, limit int) ([]byte, bool, error) {
			if strings.Contains(endpoint, "/attempts/1/logs") {
				return archive, false, nil
			}
			return read(ctx, endpoint, limit)
		}
		a.call = func(ctx context.Context, method, endpoint string, body value.Map) (any, error) {
			head, _ := tasks.Git(ctx, x.remote, "rev-parse", "refs/heads/dk-workflows/"+x.f.id)
			h := strings.TrimSpace(string(head))
			switch {
			case endpoint == "repos/o/r/issues/42":
				issueReads++
				if mode == "changed-before-send" && issueReads >= 4 {
					return value.Merge(issue, value.Map{"state": "closed"}), nil
				}
				return issue, nil
			case strings.HasPrefix(endpoint, "repos/o/r/contents/VERSION?ref="):
				return flakeFixtureVersion("1.2"), nil
			case strings.HasPrefix(endpoint, "repos/o/r/actions/runs/10/attempts/1"):
				meta, jobs := flakeAttemptResponses(10, 1, 101, historical, knownFlakeWorkflow, "failed", "failure", "2026-12-01T00:00:00Z")
				if strings.Contains(endpoint, "/jobs?") {
					return jobs, nil
				}
				return meta, nil
			case strings.HasPrefix(endpoint, "repos/o/r/actions/runs/11/attempts/1"):
				meta, jobs := flakeAttemptResponses(11, 1, 100, h, knownFlakeWorkflow, "failed", "failure", "2026-12-01T00:00:00Z")
				if strings.Contains(endpoint, "/jobs?") {
					return jobs, nil
				}
				return meta, nil
			case endpoint == "repos/o/r/actions/runs/11/rerun-failed-jobs" && method == "POST":
				attempt++
				sends++
				return nil, errors.New("fixture rerun response lost")
			case endpoint == "repos/o/r/actions/runs/11" && method == "GET":
				return value.Map{"id": 11, "head_sha": h, "run_attempt": attempt, "status": "completed"}, nil
			}
			return base(ctx, method, endpoint, body)
		}
		r.API = a
		if !seeded {
			store, err := r.decisionStore()
			if err != nil {
				return err
			}
			out, err := r.discoverFlakeEvidence(context.Background(), Request{ID: "fixture", Invocation: config.Invocation{Skill: ciFlakesSkill}},
				store, value.Map{"issues": []any{42}})
			if err != nil || len(value.List(out.Report["flakes"])) != 1 {
				return fmt.Errorf("seed flake fixture: %v, %v", err, out)
			}
			seeded = true
		}
		return nil
	}
	first, err := x.f.run(nil)
	if mode == "changed-before-send" {
		if err != nil || sends != 0 || attempt != 1 || iterationReport(first)["iteration_complete"] != false {
			t.Fatal(first, err, attempt, sends, issueReads)
		}
		for _, op := range repairOperations(t, x) {
			if value.Obj(op["request"])["kind"] == "ci-rerun" {
				if op["status"] != "not_applied" {
					t.Fatal("unsent stale flake intent must terminate without a remote effect", op)
				}
				return
			}
		}
		t.Fatal("no rerun intent was recorded before the issue changed", issueReads)
	}
	if err != nil || attempt != 2 || sends != 1 || iterationReport(first)["iteration_complete"] != false {
		t.Fatal(first, err, attempt, sends)
	}
	status, err := x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || sends != 1 {
		t.Fatal(status, err, attempt, sends)
	}
	found := false
	for _, op := range repairOperations(t, x) {
		if request := value.Obj(op["request"]); request["kind"] == "ci-rerun" {
			found = op["status"] == "verified" && value.Text(value.Obj(request["approved"])["flake_rerun_proof"]) &&
				value.Equal(value.Obj(op["receipt"])["attempt"], 2)
		}
	}
	if !found {
		t.Fatal("known-flake rerun did not retain its proof and verified exact attempt")
	}
}

func TestFlakeDiscoveryBoundsFailedIssuesAndProofs(t *testing.T) {
	t.Parallel()
	for _, declarations := range []bool{false, true} {
		r, store, _, _, _, _ := newFlakeProofFixture(t)
		reads := 0
		r.API = repairEvidenceAPI{call: func(_ context.Context, _, path string, _ value.Map) (any, error) {
			if strings.Contains(path, "/issues/") {
				reads++
				if declarations && reads == 32 {
					issue := flakeFixtureIssue(t, flakeDeclaration{Test: "test"})
					issue["number"], issue["html_url"] = 32, "https://github.com/o/r/issues/32"
					issue["body"] = value.String(issue["body"]) + "\n" + value.String(flakeFixtureIssue(t, flakeDeclaration{Test: "other"})["body"])
					return issue, nil
				}
			}
			return nil, errors.New("unavailable")
		}}
		var issues []any
		for n := 1; n <= 40; n++ {
			issues = append(issues, n)
		}
		req := Request{ID: "discover", Invocation: config.Invocation{Skill: ciFlakesSkill}}
		out, err := r.discoverFlakeEvidence(context.Background(), req, store, value.Map{"issues": issues})
		rows := value.List(out.Report["unresolved"])
		if err != nil || len(rows) != 32 || out.Report["limited"] != true || reads != 32 || declarations && value.Obj(rows[31])["test"] != "test" {
			t.Fatal(reads, out.Report, err)
		}
	}
}

type failedFlakeWrite struct {
	*decisions.Store
	writes int
}

func (s *failedFlakeWrite) PutKnowledge(context.Context, string, decisions.Knowledge) (decisions.Catalog, error) {
	s.writes++
	return decisions.Catalog{}, context.Canceled
}
func TestFlakeDiscoveryPreservesWriteError(t *testing.T) {
	t.Parallel()
	r, store, _, _, data, old := newFlakeOverlayFixture(t)
	c, err := newFlakeCollector(r.API, r.Repository, 2)
	if err != nil {
		t.Fatal(err)
	}
	issue := value.Obj(data["repos/o/r/issues/42"])
	failing := &failedFlakeWrite{Store: store}
	_, err = c.persist(context.Background(), failing, "", flakeDeclaration{Test: old.Flake.Test}, *old.Flake.Evidence, issue, time.Hour)
	if !errors.Is(err, context.Canceled) || failing.writes != 1 {
		t.Fatal("retried or masked cancellation", err, failing.writes)
	}
}
