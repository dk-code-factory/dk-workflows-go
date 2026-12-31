package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type developmentAPI func(context.Context, string, string, value.Map) (any, error)

func (f developmentAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	return f(ctx, method, path, body)
}
func developmentInput(t *testing.T) Input {
	t.Helper()
	dir := pluginWorkspaceSource(t)
	pluginGit(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	return Input{Skill: config.DevelopSkill, Request: "Repair parser\n- [ ] Preserve bytes", Directory: dir, Development: &DevelopmentOptions{LinkPR: true}}
}
func developmentManager(t *testing.T, loc storage.Locations) *Manager {
	t.Helper()
	m, err := New(context.Background(), loc, func(context.Context, string, Input) (value.Map, error) {
		t.Error("develop delegated to unrelated runner")
		return nil, errors.New("unexpected runner")
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}
func developmentReleased(t *testing.T, m *Manager, id string) value.Map {
	t.Helper()
	r := waitTerminal(t, m, id)
	deadline := time.After(5 * time.Second)
	for {
		m.mu.Lock()
		active := m.active[id] != nil
		m.mu.Unlock()
		if !active {
			return r
		}
		select {
		case <-deadline:
			t.Fatal("owner did not release")
		case <-time.After(time.Millisecond):
		}
	}
}
func developmentPull(state string) value.Map {
	return value.Map{"number": 9, "html_url": "https://github.com/o/r/pull/9", "state": state, "draft": true, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
}
func developmentGitHub(t *testing.T, state *atomic.Bool) func(string, string) github.API {
	return func(repository, directory string) github.API {
		return developmentAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
			if method != "GET" || repository != "github.com/o/r" {
				t.Error("association exceeded admitted scope", method, repository)
				return nil, errors.New("scope")
			}
			switch path {
			case "repos/o/r/pulls/9":
				if state != nil && state.Load() {
					return developmentPull("closed"), nil
				}
				return developmentPull("open"), nil
			case "repos/o/r/git/ref/heads/main":
				return value.Map{"object": value.Map{"sha": "base"}}, nil
			case "repos/o/r/git/ref/heads/topic":
				return value.Map{"object": value.Map{"sha": "head"}}, nil
			}
			return nil, errors.New("unexpected fixture read: " + path)
		})
	}
}
func TestDevelopmentIntentKeysSerializeAdmissionAcrossHosts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	m1, m2 := developmentManager(t, loc), developmentManager(t, loc)
	in := developmentInput(t)
	in.Development.AdmissionKey = "first-intent"
	results := make(chan value.Map, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, m := range []*Manager{m1, m2} {
		wg.Add(1)
		go func(m *Manager) { defer wg.Done(); r, e := m.Start(ctx, in); results <- r; errs <- e }(m)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("cross-host admission exceeded local fixture deadline", ctx.Err())
	}
	close(results)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	id := ""
	for r := range results {
		if id != "" && r["id"] != id {
			t.Fatal("duplicate admission", r, id)
		}
		id = value.String(r["id"])
	}
	// Status/list reconcile without needing to submit another request.
	rows, err := m2.List(in.Directory)
	if err != nil || len(rows) != 1 || rows[0]["id"] != id {
		t.Fatal(rows, err)
	}
	changed := in
	changed.Request = "Different instructions"
	if _, err = m2.Start(ctx, changed); err == nil {
		t.Fatal("same intent key replaced original instructions")
	}
	next := in
	options := *in.Development
	options.AdmissionKey = "second-intent"
	next.Development = &options
	distinct, err := m2.Start(ctx, next)
	if err != nil || distinct["id"] == id {
		t.Fatal("distinct authorized intent collapsed", distinct, err)
	}
}
func TestDevelopmentLinkPreservesTaskHistoryAndStopsAtClosedPR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	var closed atomic.Bool
	m.GitHub = developmentGitHub(t, &closed)
	admitted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(admitted["id"])
	developmentReleased(t, m, id)
	dir := filepath.Join(m.root, id)
	control, err := tasks.OpenWorkflow(loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	state, err := storage.Read(filepath.Join(dir, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	identity := value.String(state["identity"])
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if _, err = control.Begin(ctx, "original-task", "original-assignment", false, 1); err != nil {
		t.Fatal(err)
	}
	if err = control.Finish(ctx, "original-task", []byte(`{"complete":false,"original":"failed-first-attempt"}`), false, false); err != nil {
		t.Fatal(err)
	}
	if _, err = control.Begin(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), "original-task", "original-assignment", false, 1); err != nil {
		t.Fatal(err)
	}
	if err = control.Finish(ctx, "original-task", []byte(`{"complete":true,"original":"accepted-result"}`), true, false); err != nil {
		t.Fatal(err)
	}
	if _, err = control.Begin(ctx, "partial-sibling", "partial-original-assignment", false, 1); err != nil {
		t.Fatal(err)
	}
	if err = control.Finish(ctx, "partial-sibling", []byte(`{"complete":false,"retained_effect":"uncertain"}`), false, true); err != nil {
		t.Fatal(err)
	}
	if err = control.Transition(ctx, "blocked"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "control.json"))
	original, _ := os.ReadFile(filepath.Join(dir, "run.json"))
	linked, err := m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9")
	if err != nil || linked["id"] != id || linked["pr"] != "" {
		t.Fatal(linked, err)
	}
	repeated, err := m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9")
	if err != nil || !value.Equal(linked, repeated) {
		t.Fatal("uncertain link response did not reconcile", repeated, err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "control.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("link changed task identities, budgets or results")
	}
	prior, _ := value.Object(original)
	current, err := storage.Read(filepath.Join(dir, "run.json"))
	if err != nil || !value.Equal(prior["input"], current["input"]) || !value.Equal(prior["result"], current["result"]) {
		t.Fatal("link rewrote original request or partial result", err)
	}
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/10"); err == nil {
		t.Fatal("linked a replacement")
	}
	// A new server continues the original run; closed PR stops before any task
	// is moved/replayed, including the retained unresolved sibling.
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := developmentManager(t, loc)
	m2.GitHub = developmentGitHub(t, &closed)
	closed.Store(true)
	if _, err = m2.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	status := developmentReleased(t, m2, id)
	if status["state"] != "failed" || !strings.Contains(value.String(status["error"]), "pr_closed") {
		t.Fatal(status)
	}
	state, err = storage.Read(filepath.Join(dir, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	oldState, _ := value.Object(before)
	if !value.Equal(state["tasks"], oldState["tasks"]) {
		t.Fatal("PR association/resume reset sibling history", state)
	}
}
func TestDevelopmentAdmissionAndLinkRejectScopeDamageAndMissingAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, scenario := range []string{"no permission", "foreign PR", "changed origin", "canceled", "damaged", "newer", "whole stop", "setup refresh"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			loc := storage.Locations{Home: t.TempDir()}
			m := developmentManager(t, loc)
			in := developmentInput(t)
			m.GitHub = developmentGitHub(t, nil)
			if scenario == "no permission" {
				in.Development.LinkPR = false
			}
			if scenario == "whole stop" {
				in.Request = "Stop this whole workflow"
				in.DecisionPolicies = policyInput(t).DecisionPolicies
				in.DecisionPolicies.Policies[0].Source.Quote = in.Request
				in.DecisionPolicies.Policies[0].Instruction = in.Request
				in.DecisionPolicies.Policies[0].Scope = policies.Scope{}
				in.DecisionPolicies.Policies[0].Interpretation = "structured"
				in.DecisionPolicies.Policies[0].StopWorkflow = true
				in.DecisionPolicies.Policies[0].Ambiguity = ""
			}
			if scenario == "setup refresh" {
				path, _ := (config.Loader{Locations: loc}).ScopePath("github.com/o/r")
				if err := storage.Write(path, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "private-rules", "error": "unavailable"}}}}); err != nil {
					t.Fatal(err)
				}
			}
			admitted, err := m.Start(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(admitted["id"])
			status := developmentReleased(t, m, id)
			if scenario == "whole stop" || scenario == "setup refresh" {
				want := "decision-policy"
				if scenario == "setup refresh" {
					want = "setup"
				}
				if value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != want {
					t.Fatal(status)
				}
				if scenario == "setup refresh" {
					return
				}
			}
			pr := "https://github.com/o/r/pull/9"
			switch scenario {
			case "foreign PR":
				pr = "https://github.com/other/r/pull/9"
			case "changed origin":
				pluginGit(t, in.Directory, "remote", "set-url", "origin", "https://github.com/other/r.git")
			case "canceled":
				control, _ := tasks.OpenWorkflow(loc, id, in.Directory)
				if err = control.Transition(ctx, "canceled"); err != nil {
					t.Fatal(err)
				}
			case "damaged", "newer":
				path := filepath.Join(m.root, id, "run.json")
				row, err := storage.Read(path)
				if err != nil {
					t.Fatal(err)
				}
				a := value.Obj(row["development"])
				if scenario == "damaged" {
					a["text"] = "changed original"
				} else {
					a["version"] = 2
				}
				if err = storage.Write(path, row); err != nil {
					t.Fatal(err)
				}
				before, _ := os.ReadFile(path)
				if _, err = m.Status(id); err == nil {
					t.Fatal("damaged source inspected as valid")
				}
				if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil {
					t.Fatal("damaged source resumed")
				}
				after, _ := os.ReadFile(path)
				if !bytes.Equal(before, after) {
					t.Fatal("damaged source reset")
				}
			}
			if _, err = m.LinkDevelopmentPR(ctx, id, pr); err == nil {
				t.Fatal("unsafe association accepted", scenario)
			}
		})
	}
}
func TestDevelopmentIssueAdmissionUsesExactSourceAndRejectsConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, scenario := range []string{"valid", "title only", "wrong number", "PR disguised as issue", "foreign issue", "ambiguous", "overflow number"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			m := developmentManager(t, storage.Locations{Home: t.TempDir()})
			in := developmentInput(t)
			in.Development.Issue = "https://github.com/o/r/issues/7"
			in.Request = "Implement " + in.Development.Issue
			if scenario == "foreign issue" {
				in.Development.Issue = "https://github.com/other/r/issues/7"
			}
			if scenario == "ambiguous" {
				in.Development.Issue = ""
				in.Request += " and https://github.com/o/r/issues/8"
			}
			if scenario == "overflow number" {
				in.Development.Issue = "https://github.com/o/r/issues/999999999999999999999999"
			}
			var calls atomic.Int32
			m.GitHub = func(string, string) github.API {
				return developmentAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
					calls.Add(1)
					if method != "GET" || path != "repos/o/r/issues/7" {
						t.Fatal(method, path)
					}
					row := value.Map{"number": json.Number("7"), "html_url": "https://github.com/o/r/issues/7", "updated_at": "2026-12-14T00:00:00Z", "title": "Original title", "body": "No checklist: preserve this exact body."}
					switch scenario {
					case "title only":
						row["body"] = nil
					case "wrong number":
						row["number"] = 8
					case "PR disguised as issue":
						row["pull_request"] = value.Map{"url": "another"}
					}
					return row, nil
				})
			}
			accepted, err := m.Start(ctx, in)
			if scenario != "valid" && scenario != "title only" {
				if err == nil {
					t.Fatal("conflicting source accepted", accepted)
				}
				if (scenario == "foreign issue" || scenario == "ambiguous" || scenario == "overflow number") && calls.Load() != 0 {
					t.Fatal("invalid source contacted GitHub")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			status := developmentReleased(t, m, value.String(accepted["id"]))
			a := value.Obj(status["development"])
			c := value.Obj(value.List(a["criteria"])[0])
			if a["source"] != in.Development.Issue || a["source_version"] != "2026-12-14T00:00:00Z" {
				t.Fatal(a)
			}
			if scenario == "title only" {
				if a["text"] != "" || c["text"] != "Original title" || !strings.HasSuffix(value.String(c["source"]), "#title") {
					t.Fatal(a)
				}
			} else if a["text"] != "No checklist: preserve this exact body." || c["text"] != a["text"] {
				t.Fatal(a)
			}
		})
	}
}

func TestDevelopmentAdmissionLookupKeepsUnrelatedScopesIsolated(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	// An identified unrelated legacy PR envelope with a newer schema is not
	// loaded as this new development request's authority or history.
	foreign := filepath.Join(m.root, tasks.ID(), "run.json")
	if err := storage.Write(foreign, value.Map{"schema": 99, "input": value.Map{"skill": "dk-workflows:dk-pr-review", "directory": t.TempDir()}, "foreign": "retain"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(foreign)
	admitted, err := m.Start(context.Background(), developmentInput(t))
	if err != nil {
		t.Fatal(err)
	}
	if result := developmentReleased(t, m, value.String(admitted["id"])); result["state"] != "blocked" {
		t.Fatal(result)
	}
	after, _ := os.ReadFile(foreign)
	if !bytes.Equal(before, after) {
		t.Fatal("unrelated history changed")
	}
}

func TestDevelopmentKeyedListingFindsOlderUncertainAdmission(t *testing.T) {
	t.Parallel()
	m := developmentManager(t, storage.Locations{Home: t.TempDir()})
	in := developmentInput(t)
	in.Development.AdmissionKey = "lost-response"
	accepted, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	developmentReleased(t, m, id)
	// Later unrelated runs fill the ordinary page. They share the directory,
	// proving the key is applied before the page limit rather than after it.
	for n := 0; n < 21; n++ {
		raw, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
		if err != nil {
			t.Fatal(err)
		}
		var later record
		if err = decodeRecord(raw, &later); err != nil {
			t.Fatal(err)
		}
		later.ID = tasks.ID()
		later.Input = Input{Skill: "dk-workflows:dk-code-simplify", Directory: in.Directory, Request: "later unrelated request"}
		later.Development = nil
		later.DevelopmentPR = nil
		later.ValidationVersion = 0
		later.ValidationProfile = nil
		later.Created = time.Now().UTC()
		if err = storage.Write(filepath.Join(m.root, later.ID, "run.json"), later); err != nil {
			t.Fatal(err)
		}
	}
	page, err := m.ListContext(context.Background(), in.Directory)
	if err != nil || len(page) != 20 {
		t.Fatal(page, err)
	}
	for _, row := range page {
		if row["id"] == id {
			t.Fatal("fixture did not fill later page")
		}
	}
	recovered, err := m.ListAdmissionContext(context.Background(), in.Directory, "lost-response")
	if err != nil || len(recovered) != 1 || recovered[0]["id"] != id {
		t.Fatal("older uncertain admission hidden", recovered, err)
	}
}

func TestDevelopmentOriginlessBindingPreservesOriginalScopeAndRejectsReplacement(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	pluginGit(t, in.Directory, "remote", "remove", "origin")
	m.GitHub = developmentGitHub(t, nil)
	accepted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	first := developmentReleased(t, m, id)
	originalAdmission := first["development"]
	if !strings.HasPrefix(value.String(value.Obj(originalAdmission)["repository"]), "path:") {
		t.Fatal(first)
	}
	originalRecord, err := storage.Read(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	beforeControl, _ := os.ReadFile(filepath.Join(m.root, id, "control.json"))
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9"); err == nil {
		t.Fatal("originless binding was implicit")
	}
	if _, err = m.LinkDevelopmentPRToRepository(ctx, id, "https://github.com/o/r/pull/9", "github.com/other/r"); err == nil {
		t.Fatal("PR disagreed with explicit scope")
	}
	linked, err := m.LinkDevelopmentPRToRepository(ctx, id, "https://github.com/o/r/pull/9", "github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(linked["development_pr"])["repository"] != "github.com/o/r" || !value.Equal(linked["development"], originalAdmission) {
		t.Fatal("binding rewrote original admission", linked)
	}
	afterRecord, err := storage.Read(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	afterControl, _ := os.ReadFile(filepath.Join(m.root, id, "control.json"))
	if !value.Equal(originalRecord["input"], afterRecord["input"]) || !value.Equal(originalRecord["validation_profile"], afterRecord["validation_profile"]) || !bytes.Equal(beforeControl, afterControl) {
		t.Fatal("binding changed original instructions, authority or control")
	}
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	m2 := developmentManager(t, loc)
	m2.GitHub = developmentGitHub(t, nil)
	for _, origin := range []string{"", "https://github.com/o/r.git"} {
		if origin != "" {
			pluginGit(t, in.Directory, "remote", "add", "origin", origin)
		}
		if _, err = m2.Resume(ctx, id, tasks.Continuation{}); err != nil {
			t.Fatal(err)
		}
		status := developmentReleased(t, m2, id)
		if status["state"] != "blocked" || !value.Equal(status["development"], originalAdmission) || value.Obj(value.Obj(status["result"])["report"])["pr"] != "https://github.com/o/r/pull/9" {
			t.Fatal(status)
		}
	}
	if _, err = m2.LinkDevelopmentPRToRepository(ctx, id, "https://github.com/o/r/pull/9", "github.com/other/r"); err == nil {
		t.Fatal("binding replacement accepted")
	}
	pluginGit(t, in.Directory, "remote", "set-url", "origin", "https://github.com/foreign/r.git")
	if _, err = m2.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9"); err == nil {
		t.Fatal("unrelated origin inherited binding")
	}
	if _, err = m2.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	status := developmentReleased(t, m2, id)
	if status["state"] != "failed" || !strings.Contains(value.String(status["error"]), "origin disagrees") {
		t.Fatal(status)
	}
}

func TestDevelopmentUnkeyedRecoveryPaginationIsBoundedAndScoped(t *testing.T) {
	t.Parallel()
	// Bound the entire disk-backed fixture, including setup and replay under
	// parallel race instrumentation. Individual lifecycle checks remain strict.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m := developmentManager(t, storage.Locations{Home: t.TempDir()})
	in := developmentInput(t)
	accepted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	developmentReleased(t, m, id)
	original, _ := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	for n := 0; n < 21; n++ {
		var later record
		if err = decodeRecord(original, &later); err != nil {
			t.Fatal(err)
		}
		later.ID = tasks.ID()
		later.Input.Request = string(rune('A'+n)) + " distinct plain request"
		later.Development.InputDigest = value.MustDigest(later.Input)
		later.Development.Text = later.Input.Request
		later.Development.SourceVersion = value.Hash([]byte(later.Input.Request))
		later.Development.Source = "original-request:" + later.Development.SourceVersion
		later.Development.Criteria = developmentCriteria(*later.Development)
		later.Development.Digest = admissionDigest(*later.Development)
		later.ValidationProfile.UserRequest = value.Hash([]byte(later.Input.Request))
		later.Created = time.Now().UTC()
		if err = storage.Write(filepath.Join(m.root, later.ID, "run.json"), later); err != nil {
			t.Fatal(err)
		}
	}
	first, next, err := m.ListPageContext(ctx, in.Directory, "", "")
	if err != nil || len(first) != 20 || next == "" {
		t.Fatal(first, next, err)
	}
	for _, row := range first {
		if row["id"] == id {
			t.Fatal("fixture did not hide old admission")
		}
	}
	older, end, err := m.ListPageContext(ctx, in.Directory, "", next)
	if err != nil || len(older) != 2 || end != "" || older[1]["id"] != id {
		t.Fatal("unkeyed old request undiscoverable", older, end, err)
	}
	// Another newly accepted run cannot shift the immutable before boundary.
	more := in
	more.Request = "Accepted after first page"
	if _, err = m.Start(ctx, more); err != nil {
		t.Fatal(err)
	}
	repeated, end, err := m.ListPageContext(ctx, in.Directory, "", next)
	if err != nil || end != "" || !value.Equal(older, repeated) {
		t.Fatal("new run shifted listing cursor", repeated, end, err)
	}
	if _, _, err = m.ListPageContext(ctx, t.TempDir(), "", next); err == nil {
		t.Fatal("cursor crossed directory scope")
	}
	if _, _, err = m.ListPageContext(ctx, in.Directory, "different-intent", next); err == nil {
		t.Fatal("cursor crossed intent scope")
	}
	if _, _, err = m.ListPageContext(ctx, in.Directory, "", "invalid"); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	after, _ := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if !bytes.Equal(original, after) {
		t.Fatal("read-only recovery changed original admission")
	}
}

func TestDevelopmentOriginlessManagedWorkspaceKeepsSourceIdentity(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	pluginGit(t, in.Directory, "remote", "remove", "origin")
	in.ManagedWorkspace = true
	m.GitHub = developmentGitHub(t, nil)
	admitted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(admitted["id"])
	original := developmentReleased(t, m, id)
	if original["state"] != "blocked" || original["managed_workspace"] != true {
		t.Fatal(original)
	}
	if _, err = m.LinkDevelopmentPRToRepository(ctx, id, "https://github.com/o/r/pull/9", "github.com/o/r"); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	next := developmentManager(t, loc)
	next.GitHub = developmentGitHub(t, nil)
	if _, err = next.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	resumed := developmentReleased(t, next, id)
	if resumed["state"] != "blocked" || !value.Equal(resumed["development"], original["development"]) || resumed["workspace_branch"] != original["workspace_branch"] {
		t.Fatal("managed originless identity changed", resumed)
	}
}

func TestDevelopmentOriginlessBindingKeepsOriginalQuestionAuthority(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	base := policyInput(t)
	in.Request, in.DecisionPolicies = base.Request, base.DecisionPolicies
	pluginGit(t, in.Directory, "remote", "remove", "origin")
	m.GitHub = developmentGitHub(t, nil)
	admitted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(admitted["id"])
	status := developmentReleased(t, m, id)
	originalAuthority := status["original_authorization"]
	originalScope := value.String(value.Obj(status["development"])["repository"])
	control, err := tasks.OpenWorkflow(loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	state, err := policies.Read(ctx, control)
	if err != nil {
		t.Fatal(err)
	}
	_, gate := policies.Evaluate(ctx, control, state.Profile, policies.Resolver{Locations: loc, Repository: originalScope, Directory: in.Directory}, policies.Context{Task: id, Paths: []string{}, Evidence: value.Hash([]byte("original semantic evidence"))})
	if gate == nil {
		t.Fatal("fixture question was not created")
	}
	state, err = policies.Read(ctx, control)
	if err != nil || len(state.Questions) != 1 {
		t.Fatal(state, err)
	}
	if _, err = m.LinkDevelopmentPRToRepository(ctx, id, "https://github.com/o/r/pull/9", "github.com/o/r"); err != nil {
		t.Fatal(err)
	}
	pluginGit(t, in.Directory, "remote", "add", "origin", "https://github.com/o/r.git")
	var q policies.Question
	for _, question := range state.Questions {
		q = question
	}
	statement := "Security behavior includes parsing"
	answer := policies.Answer{Question: q.ID, Governing: q.Governing, Statement: statement, Interpretation: "includes parsing", Source: value.Hash([]byte(statement))}
	answered, err := m.Answer(ctx, id, answer)
	if err != nil {
		t.Fatal(err)
	}
	if answered["state"] != "blocked" || !value.Equal(answered["original_authorization"], originalAuthority) || value.Obj(value.Obj(answered["decision_policies"])["profile"])["repository"] != originalScope {
		t.Fatal("binding changed original policy authority or resumed implicitly", answered)
	}
	pluginGit(t, in.Directory, "remote", "add", "upstream", "https://github.com/foreign/upstream.git")
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9"); err == nil || !strings.Contains(err.Error(), "upstream") {
		t.Fatal("binding silently accepted a new upstream", err)
	}
}

func TestDevelopmentFailedPreparationIsRoutableAndDoesNotPoisonOtherRequests(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	in.Directory = filepath.Join(in.Directory, "subdir")
	if err := os.Mkdir(in.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	in.ManagedWorkspace = true
	if accepted, err := m.Start(ctx, in); err == nil || accepted != nil || !strings.Contains(err.Error(), "physical checkout root") {
		t.Fatal(accepted, err)
	}
	entries, err := os.ReadDir(m.root)
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, e := range entries {
		if runID.MatchString(e.Name()) {
			if id != "" {
				t.Fatal("unexpected extra attempt")
			}
			id = e.Name()
		}
	}
	if id == "" {
		t.Fatal("partial preparation lost its routing identity")
	}
	controlPath := filepath.Join(m.root, id, "control.json")
	before, _ := os.ReadFile(controlPath)
	status, err := m.StatusContext(ctx, id)
	if err != nil || status["id"] != id || status["directory"] != in.Directory || status["admission_status"] != "envelope_missing" || status["resumable"] != false {
		t.Fatal(status, err)
	}
	if _, err = m.Start(ctx, in); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatal("uncertain exact intent was resubmitted", err)
	}
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("missing accepted instructions were synthesized")
	}
	other := developmentInput(t)
	accepted, err := m.Start(ctx, other)
	if err != nil {
		t.Fatal("failed preparation poisoned unrelated intake", err)
	}
	if final := developmentReleased(t, m, value.String(accepted["id"])); final["state"] != "blocked" {
		t.Fatal(final)
	}
	rows, _, err := m.ListPageContext(ctx, in.Directory, "", "")
	if err != nil || len(rows) != 1 || rows[0]["id"] != id {
		t.Fatal("partial is not discoverable", rows, err)
	}
	after, _ := os.ReadFile(controlPath)
	if !bytes.Equal(before, after) {
		t.Fatal("inspection or later admission changed partial control")
	}
	if _, err = os.Stat(filepath.Join(m.root, id, "run.json")); !os.IsNotExist(err) {
		t.Fatal("missing envelope was rewritten", err)
	}
	// Read-only probes must not create new missing-envelope directories.
	unknown := tasks.ID()
	if _, err = m.StatusContext(ctx, unknown); err == nil {
		t.Fatal("unknown id accepted")
	}
	if _, err = os.Stat(filepath.Join(m.root, unknown)); !os.IsNotExist(err) {
		t.Fatal("status created a new poison directory", err)
	}
}

func TestDevelopmentLegacyQueuedEnvelopeLossNeverProvesFailedAcceptance(t *testing.T) {
	t.Parallel()
	for _, workspace := range []bool{false, true} {
		t.Run(map[bool]string{false: "unknown-scope", true: "workspace-proven-scope"}[workspace], func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			entered := make(chan struct{})
			m, err := New(ctx, loc, func(ctx context.Context, _ string, in Input) (value.Map, error) {
				if in.Request != "hold queue" {
					t.Error("unaccepted semantic work executed")
				}
				close(entered)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := m.Close(shutdown); err != nil {
					t.Error(err)
				}
			})
			in := developmentInput(t)
			if _, err = m.Start(ctx, Input{Skill: "dk-workflows:dk-code-simplify", Request: "hold queue", Directory: in.Directory}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			in.ManagedWorkspace = workspace
			accepted, err := m.Start(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			controlPath := filepath.Join(m.root, id, "control.json")
			legacy, err := storage.Read(controlPath)
			if err != nil {
				t.Fatal(err)
			}
			if legacy["identity"] != nil || len(value.Obj(legacy["tasks"])) != 0 || legacy["state"] != "queued" {
				t.Fatal("fixture was already admitted", legacy)
			}
			delete(legacy, "go_plugin_admission")
			if err = storage.Write(controlPath, legacy); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(m.root, id, "run.json")); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(controlPath)
			observed, err := m.StatusContext(ctx, id)
			if err != nil || observed["state"] != "queued" || observed["resumable"] != false {
				t.Fatal(observed, err)
			}
			if _, err = m.Start(ctx, in); err == nil || !strings.Contains(err.Error(), id) {
				t.Fatal("queued accepted request replayed after envelope loss", err)
			}
			unrelated := developmentInput(t)
			next, err := m.Start(ctx, unrelated)
			if workspace {
				if err != nil || next == nil || observed["directory"] != in.Directory {
					t.Fatal("existing workspace proof did not isolate original source", observed, next, err)
				}
			} else if err == nil || next != nil || observed["admission_status"] != "scope_unknown" || !strings.Contains(err.Error(), id) {
				t.Fatal("unknown legacy scope was guessed", observed, next, err)
			}
			after, _ := os.ReadFile(controlPath)
			if !bytes.Equal(before, after) {
				t.Fatal("legacy history migrated or reset")
			}
		})
	}
}

func TestDevelopmentCanonicalEquivalentPRLinkRetriesPreserveIdentity(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m := developmentManager(t, storage.Locations{Home: t.TempDir()})
	in := developmentInput(t)
	m.GitHub = developmentGitHub(t, nil)
	accepted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	original := developmentReleased(t, m, id)
	controlPath := filepath.Join(m.root, id, "control.json")
	before, _ := os.ReadFile(controlPath)
	forms := []string{"https://GitHub.com/O/R/pull/9", "https://GitHub.com/O/R/pull/9", "https://github.com/o/r/pull/9/", "https://github.com/o/r/pull/09", "https://github.com/o/r/pull/9"}
	var first value.Map
	for _, pr := range forms {
		linked, err := m.LinkDevelopmentPR(ctx, id, pr)
		if err != nil {
			t.Fatal("accepted canonical-equivalent link did not reconcile", pr, err)
		}
		if linked["id"] != id || linked["pr"] != "" || !value.Equal(linked["development"], original["development"]) || value.Obj(linked["development_pr"])["url"] != "https://github.com/o/r/pull/9" {
			t.Fatal(linked)
		}
		if first == nil {
			first = linked
		} else if !value.Equal(first, linked) {
			t.Fatal("same association rewrote historical receipt", linked)
		}
	}
	status, err := m.StatusContext(ctx, id)
	if err != nil || !value.Equal(status["development_pr"], first["development_pr"]) {
		t.Fatal(status, err)
	}
	after, _ := os.ReadFile(controlPath)
	if !bytes.Equal(before, after) {
		t.Fatal("link retry changed original task history")
	}
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/10"); err == nil {
		t.Fatal("canonicalization authorized replacement")
	}
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/foreign/r/pull/9"); err == nil {
		t.Fatal("canonicalization authorized foreign scope")
	}
}

func TestDevelopmentMissingEnvelopeRetainsAdmittedAndDamagedLegacyHistory(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"admitted-task", "unknown-artifact", "newer-control", "newer-routing"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			m := developmentManager(t, loc)
			id := tasks.ID()
			control, err := tasks.CreateWorkflow(ctx, loc, id, "")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(control.Root, "control.json")
			switch scenario {
			case "admitted-task":
				if err = control.Admit(ctx, "original accepted assignment"); err != nil {
					t.Fatal(err)
				}
				if _, err = control.Begin(ctx, "original-task", "immutable task", false, 1); err != nil {
					t.Fatal(err)
				}
				if err = control.Finish(ctx, "original-task", []byte(`{"complete":true,"original":"retained accepted result"}`), true, false); err != nil {
					t.Fatal(err)
				}
			case "unknown-artifact":
				if err = os.WriteFile(filepath.Join(control.Root, "foreign-history"), []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
			case "newer-control":
				row, _ := storage.Read(path)
				row["schema"] = 99
				if err = storage.Write(path, row); err != nil {
					t.Fatal(err)
				}
			case "newer-routing":
				row, _ := storage.Read(path)
				row["go_plugin_admission"] = value.Map{"version": 2}
				if err = storage.Write(path, row); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(path)
			if _, err = m.StatusContext(ctx, id); err == nil || !strings.Contains(err.Error(), id) {
				t.Fatal("unproven legacy state became resumable", err)
			}
			if _, err = m.Start(ctx, developmentInput(t)); err == nil || !strings.Contains(err.Error(), id) {
				t.Fatal("unproven history was skipped", err)
			}
			after, _ := os.ReadFile(path)
			if !bytes.Equal(before, after) {
				t.Fatal("legacy history changed")
			}
		})
	}
}

func TestDevelopmentMCPUnknownIDsNeverCreateAdmissionHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := developmentManager(t, storage.Locations{Home: t.TempDir()})
	c := clientFixture(t, m)
	c.initialize(t)
	for _, name := range []string{"link_development_pr", "resume_workflow", "workflow_status", "wait_workflow", "cancel_workflow"} {
		id := tasks.ID()
		args := value.Map{"id": id}
		if name == "link_development_pr" {
			args["pr"] = "https://github.com/o/r/pull/9"
		}
		c.send(t, name, "tools/call", toolParams(name, args))
		if reply := c.reply(t); value.Obj(reply["result"])["isError"] != true {
			t.Fatal("unknown ID accepted", name, reply)
		}
		if _, err := os.Stat(filepath.Join(m.root, id)); !os.IsNotExist(err) {
			t.Fatal("unknown MCP operation manufactured history", name, err)
		}
	}
	in := developmentInput(t)
	c.send(t, "start-after-unknown", "tools/call", toolParams("start_workflow", in))
	accepted := structured(t, c.reply(t))
	id := value.String(accepted["id"])
	if result := developmentReleased(t, m, id); result["state"] != "blocked" {
		t.Fatal("unknown IDs poisoned subsequent admission", result)
	}
	c.send(t, "list-after-unknown", "tools/call", toolParams("list_workflows", value.Map{"directory": in.Directory}))
	rows := value.List(structured(t, c.reply(t))["runs"])
	if len(rows) != 1 || value.Obj(rows[0])["id"] != id {
		t.Fatal("unknown IDs poisoned MCP list", rows)
	}
	c.send(t, "status-after-unknown", "tools/call", toolParams("workflow_status", value.Map{"id": id}))
	if status := structured(t, c.reply(t)); status["id"] != id || status["state"] != "blocked" || status["original_request"] != in.Request {
		t.Fatal("retained admission unavailable", status)
	}
	// Missing real ownership evidence must stay missing, with the original
	// envelope and control retained. It is not an invitation to reset history.
	lockPath := filepath.Join(m.root, id, ".lock")
	envelope, _ := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	control, _ := os.ReadFile(filepath.Join(m.root, id, "control.json"))
	unlock, err := storage.TryLockExisting(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link_development_pr", "resume_workflow"} {
		args := value.Map{"id": id}
		if name == "link_development_pr" {
			args["pr"] = "https://github.com/o/r/pull/9"
		}
		c.send(t, "owned-"+name, "tools/call", toolParams(name, args))
		if reply := c.reply(t); value.Obj(reply["result"])["isError"] != true {
			t.Fatal("foreign owner bypassed", name, reply)
		}
	}
	unlock()
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9"); err == nil {
		t.Fatal("missing retained ownership accepted for link")
	}
	if _, err := m.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("missing retained ownership accepted for resume")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("missing real ownership evidence recreated", err)
	}
	afterEnvelope, _ := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	afterControl, _ := os.ReadFile(filepath.Join(m.root, id, "control.json"))
	if !bytes.Equal(envelope, afterEnvelope) || !bytes.Equal(control, afterControl) {
		t.Fatal("ownership failure rewrote retained originals/history")
	}
	// A real preexisting unknown directory is different from an unknown probe:
	// preserve its evidence and keep the ID-bearing reconciliation blocker.
	foreignID := tasks.ID()
	foreignLock := filepath.Join(m.root, foreignID, ".lock")
	if err := storage.Atomic(foreignLock, []byte("foreign ownership evidence")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link_development_pr", "resume_workflow"} {
		args := value.Map{"id": foreignID}
		if name == "link_development_pr" {
			args["pr"] = "https://github.com/o/r/pull/9"
		}
		c.send(t, "foreign-"+name, "tools/call", toolParams(name, args))
		if reply := c.reply(t); value.Obj(reply["result"])["isError"] != true {
			t.Fatal("foreign history accepted", name, reply)
		}
	}
	in.Request = "Distinct request after foreign evidence"
	if _, err := m.Start(ctx, in); err == nil || !strings.Contains(err.Error(), foreignID) {
		t.Fatal("real unknown history silently skipped", err)
	}
	if _, err := m.ListContext(ctx, ""); err == nil || !strings.Contains(err.Error(), foreignID) {
		t.Fatal("listing hid unknown retained history", err)
	}
	foreignAfter, _ := os.ReadFile(foreignLock)
	entries, _ := os.ReadDir(filepath.Dir(foreignLock))
	if string(foreignAfter) != "foreign ownership evidence" || len(entries) != 1 {
		t.Fatal("foreign history was reset or manufactured", string(foreignAfter), entries)
	}
}

func TestListingSkipsUnrelatedHistoryAndLiveReadiness(t *testing.T) {
	t.Parallel()
	m := developmentManager(t, storage.Locations{Home: t.TempDir()})
	ctx := context.Background()
	in := developmentInput(t)
	in.ManagedWorkspace = true
	in.Development.ManageReadiness = true
	a, err := m.admitDevelopment(ctx, in, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	if _, err = tasks.CreateWorkflow(ctx, m.locations, id, in.Directory); err != nil {
		t.Fatal(err)
	}
	r := record{ID: id, Schema: 1, Created: time.Now(), Input: in, Development: a, DevelopmentPR: &DevelopmentPR{URL: "https://github.com/o/r/pull/9", Head: "head", Base: "base", Observed: time.Now()}, State: "succeeded", Result: value.Map{"complete": true, "report": value.Map{"ready": true}}}
	if err := storage.Write(filepath.Join(m.root, id, "run.json"), r); err != nil {
		t.Fatal(err)
	}
	m.GitHub = func(string, string) github.API { t.Fatal("listing requested live PR status"); return nil }
	if rows, err := m.List(t.TempDir()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	for _, input := range []value.Map{
		{"directory": t.TempDir(), "skill": "dk-workflows:dk-pr-review"},
		{"directory": t.TempDir()},
		{"directory": t.TempDir(), "skill": value.Map{"name": "review"}},
	} {
		foreign := filepath.Join(m.root, tasks.ID(), "run.json")
		if err := storage.Write(foreign, value.Map{"schema": 99, "input": input}); err != nil {
			t.Fatal(err)
		}
	}
	if rows, err := m.List(in.Directory); err != nil || len(rows) != 1 || rows[0]["id"] != id || rows[0]["result"] != nil {
		t.Fatal(rows, err)
	}
	if _, err := m.List(""); err == nil {
		t.Fatal("unfiltered listing hid unknown schema")
	}
}

func TestLinkedDevelopmentResumeChecksOriginalsBeforeQueueing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	m.GitHub = developmentGitHub(t, nil)
	in := developmentInput(t)
	admitted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(admitted["id"])
	developmentReleased(t, m, id)
	if _, err = m.LinkDevelopmentPR(ctx, id, "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	control, err := tasks.OpenWorkflow(loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = control.Transition(ctx, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err = control.Begin(ctx, "review", "review-assignment", false, -1, value.Map{"managed_key": "missing", "freshness_required": true}); err != nil {
		t.Fatal(err)
	}
	if err = control.Finish(ctx, "review", []byte(`{"complete":true}`), true, false); err != nil {
		t.Fatal(err)
	}
	if err = control.FinishRun(ctx, "succeeded", []byte(`{"complete":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil || !strings.Contains(err.Error(), "original managed result") {
		t.Fatal("queued without the retained PR result", err)
	}
}

func TestMergedPRStopSurvivesBranchDeletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := developmentInput(t)
	in.SelectedDevelopment = &DevelopmentAdmission{Repository: "github.com/o/r"}
	in.Development.InitialPublication = &InitialPublication{Version: 1, Base: "main", Title: "Fix parser"}
	in.LinkedPR = "https://github.com/o/r/pull/9"
	in.LinkedRepository = "github.com/o/r"
	// The local remote has no branch for the new workflow ID.
	in.WorkspaceSource, in.Directory = in.Directory, pluginWorkspaceSource(t)
	pluginGit(t, in.Directory, "config", "url.file://"+in.Directory+".insteadOf", "https://github.com/o/r.git")
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	m.GitHub = func(string, string) github.API {
		return developmentAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
			if method != "GET" || path != "repos/o/r/pulls/9" {
				return nil, errors.New("unexpected lookup")
			}
			pull := developmentPull("closed")
			pull["merged"] = true
			return pull, nil
		})
	}
	id := tasks.ID()
	control, err := tasks.CreateWorkflow(ctx, loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.runDevelopment(ctx, id, in); initialPublicationTerminalCause(err) != "pr_merged" {
		t.Fatal("terminal observation changed", err)
	}
	if err = CheckInitialPublicationStop(ctx, control, id, in.Development.InitialPublication); err == nil || !strings.Contains(err.Error(), "pr_merged") {
		t.Fatal(err)
	}
}

func TestManualLinkCannotReviveStoppedInitialPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	m := developmentManager(t, loc)
	in := developmentInput(t)
	in.ManagedWorkspace = true
	in.Development.InitialPublication = &InitialPublication{Version: 1, Base: "main", Title: "Fix parser"}
	m.GitHub = developmentGitHub(t, nil)
	row, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(row["id"])
	developmentReleased(t, m, id)
	control, err := tasks.OpenWorkflow(loc, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	cause := &github.LifecycleError{Code: "pr_closed"}
	if err = InitialPublicationStop(ctx, control, id, in.Development.InitialPublication, cause); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	const pr = "https://github.com/o/r/pull/9"
	if _, err = m.LinkDevelopmentPR(ctx, id, pr); err == nil || !strings.Contains(err.Error(), "pr_closed") {
		t.Fatal("manual association bypassed the original stop", err)
	}
	store, err := tasks.New(loc, "github.com/o/r", pr, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := store.Read()
	if err != nil || manifest["go_development_origin"] != nil || manifest["go_development_budget"] != nil {
		t.Fatal("stopped publication claimed an unrelated PR", manifest, err)
	}
}

func TestPublicReadinessUnavailable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reads := 0
	m := &Manager{GitHub: func(string, string) github.API {
		return developmentAPI(func(context.Context, string, string, value.Map) (any, error) {
			reads++
			return nil, errors.New("offline")
		})
	}}
	r := record{
		State:         "succeeded",
		Input:         Input{Development: &DevelopmentOptions{ManageReadiness: true}},
		DevelopmentPR: &DevelopmentPR{Repository: "github.com/o/r", URL: "https://github.com/o/r/pull/9"},
		Result:        value.Map{"complete": true, "report": value.Map{"ready": true}},
	}
	if v := m.public(ctx, r, false); v["result"] != nil || reads != 0 {
		t.Fatal("summary exposed or observed retained result", v, reads)
	}
	result := value.Obj(m.public(ctx, r, true)["result"])
	report := value.Obj(result["report"])
	if reads == 0 || report["readiness_observation"] != "unavailable" || report["ready"] != nil ||
		report["ready_at_completion"] != true || value.Obj(r.Result["report"])["ready"] != true {
		t.Fatal("unavailable observation must preserve historical readiness", result, reads)
	}
}

func TestCanceledDevelopmentDuplicateAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	in := developmentInput(t)
	in.Development.AdmissionKey = "cancel-and-retry"
	m := developmentManager(t, loc)
	accepted, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	developmentReleased(t, m, id)
	stopped, err := m.CancelContext(ctx, id)
	if err != nil || stopped["state"] != "canceled" {
		t.Fatal(stopped, err)
	}
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	restarted := developmentManager(t, loc)
	duplicate, err := restarted.Start(ctx, in)
	if err != nil || !value.Equal(stopped, duplicate) {
		t.Fatal("duplicate start revived or changed canceled request", duplicate, err)
	}
	rows, err := restarted.ListAdmissionContext(ctx, in.Directory, in.Development.AdmissionKey)
	if err != nil || len(rows) != 1 || rows[0]["id"] != id || rows[0]["state"] != "canceled" {
		t.Fatal("canceled admission lost after restart", rows, err)
	}
}
