package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConcurrentEditsAreRetainedAndCancellationLeavesSourceUntouched(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "source.py")
	if err := os.WriteFile(path, []byte("alpha\nbeta\n"), 0755); err != nil {
		t.Fatal(err)
	}
	tool := editTool(root, []any{"source.py"})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, old := range []string{"alpha", "beta"} {
		wg.Add(1)
		go func(old string) {
			defer wg.Done()
			b, _ := json.Marshal(value.Map{"path": "source.py", "old": old, "new": strings.ToUpper(old)})
			_, err := tool.Execute(context.Background(), b)
			errs <- err
		}(old)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "ALPHA\nBETA\n" {
		t.Fatalf("lost edit: %q %v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("mode changed", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = tool.Execute(ctx, json.RawMessage(`{"path":"source.py","old":"ALPHA","new":"cancelled"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(data) {
		t.Fatal("cancelled edit changed source")
	}
}

type apiStub struct{ calls int }

func (a *apiStub) Call(context.Context, string, string, value.Map) (any, error) {
	a.calls++
	return nil, nil
}
func TestReadOnlyTransportDeniesBeforeSending(t *testing.T) {
	t.Parallel()
	stub := &apiStub{}
	api := &ReadOnlyAPI{API: stub}
	for _, c := range []struct {
		method, path string
		body         value.Map
	}{
		{"POST", "repos/a/b/issues", value.Map{}}, {"PATCH", "repos/a/b/pulls/1", value.Map{}}, {"PUT", "x", nil}, {"DELETE", "x", nil}, {"POST", "graphql", value.Map{"query": "mutation{addComment{}}"}}, {"POST", "graphql", value.Map{"query": "query($x:Int){mutation}"}},
	} {
		if _, e := api.Call(context.Background(), c.method, c.path, c.body); e == nil {
			t.Fatal("mutation admitted", c)
		}
	}
	if stub.calls != 0 {
		t.Fatal("mutation reached transport")
	}
	for _, c := range []struct {
		method, path string
		body         value.Map
	}{{"GET", "user", nil}, {"POST", "graphql", value.Map{"query": "query($x:Int){viewer{login}}"}}} {
		if _, e := api.Call(context.Background(), c.method, c.path, c.body); e != nil {
			t.Fatal(e)
		}
	}
	if stub.calls != 2 {
		t.Fatal(stub.calls)
	}
}

func TestSourceToolsRejectEscapeAndUnauthorizedEdits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "ok.py"), []byte("old\n"), 0600)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("private"), 0600)
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link"))
	os.Mkdir(filepath.Join(root, ".git"), 0700)
	os.WriteFile(filepath.Join(root, ".git", "config"), []byte("private"), 0600)
	for _, p := range []string{"../secret", "link", ".git/config"} {
		if _, e := sourcePath(root, p); e == nil {
			t.Fatal("escaped", p)
		}
	}
	edit := editTool(root, []any{"ok.py"})
	for _, raw := range []string{`{"path":"link","old":"private","new":"x"}`, `{"path":"ok.py","old":"missing","new":"x"}`} {
		if _, e := edit.Execute(context.Background(), json.RawMessage(raw)); e == nil {
			t.Fatal("bad edit admitted")
		}
	}
	if _, e := edit.Execute(context.Background(), json.RawMessage(`{"path":"ok.py","old":"old","new":"new"}`)); e != nil {
		t.Fatal(e)
	}
	data, _ := os.ReadFile(filepath.Join(root, "ok.py"))
	if string(data) != "new\n" {
		t.Fatal(string(data))
	}
}

func TestSourceToolsResolveAliasedCheckoutAndRetainConfinement(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "checkout")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		filepath.Join(root, "source.py"):      "old\n",
		filepath.Join(root, ".git", "config"): "private Git state",
		filepath.Join(parent, "secret"):       "outside",
	} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(parent, "aliased-checkout")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(parent, "secret"), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := searchTool(alias).Execute(context.Background(), json.RawMessage(`{"path":"source.py","query":"old"}`)); err != nil {
		t.Fatal("valid source under aliased root rejected:", err)
	}
	if _, err := editTool(alias, []any{"source.py"}).Execute(context.Background(), json.RawMessage(`{"path":"source.py","old":"old","new":"new"}`)); err != nil {
		t.Fatal("valid edit under aliased root rejected:", err)
	}
	content, err := os.ReadFile(filepath.Join(root, "source.py"))
	if err != nil || string(content) != "new\n" {
		t.Fatal("aliased edit was not retained", string(content), err)
	}
	for _, name := range []string{"../secret", "escape", ".git/config"} {
		if _, err := sourcePath(alias, name); err == nil {
			t.Fatalf("aliased root admitted forbidden source %q", name)
		}
	}
}

type fakeBackend struct {
	calls     []string
	fail      bool
	wantWrite bool
	wantModel string
	edit      json.RawMessage
}

func (b *fakeBackend) Run(ctx context.Context, r agents.Request, _ func(agents.Event)) (agents.Response, error) {
	var payload value.Map
	if e := json.Unmarshal([]byte(r.Prompt), &payload); e != nil {
		return agents.Response{}, e
	}
	id := value.String(payload["assignment"])
	b.calls = append(b.calls, id)
	if b.wantModel != "" && r.Agent.Model != b.wantModel {
		return agents.Response{}, fmt.Errorf("%s model %q, want %q", id, r.Agent.Model, b.wantModel)
	}
	wantRole := "coordinator"
	if id != "coordinator" {
		wantRole = map[string]string{"experiment/0": "reviewer", "experiment/1": "verifier", "experiment/2": "implementation", "experiment/3": "reviewer"}[id]
	}
	if payload["role"] != wantRole {
		return agents.Response{}, fmt.Errorf("stage %s has role %v, want %s", id, payload["role"], wantRole)
	}
	if id == "coordinator" {
		for _, raw := range value.List(value.Obj(payload["inputs"])["plan"]) {
			args, _ := json.Marshal(value.Map{"stage": raw})
			for _, tool := range r.Agent.Tools {
				if tool.Name == "run_stage" {
					v, e := tool.Execute(ctx, args)
					if e != nil {
						return agents.Response{}, e
					}
					if value.String(value.Obj(v)["next"]) == "stop" {
						return agents.Response{Text: `{"complete":false,"findings":[],"evidence":[],"summary":"stopped"}`}, nil
					}
				}
			}
		}
	} else {
		editable := false
		for _, tool := range r.Agent.Tools {
			if tool.Name == "edit_file" {
				editable = true
				if b.edit != nil {
					if _, err := tool.Execute(ctx, b.edit); err != nil {
						return agents.Response{}, err
					}
				}
			}
		}
		if editable != (b.wantWrite && id == "experiment/2") {
			return agents.Response{}, errors.New("wrong edit capability")
		}
		decision, e := r.Agent.OnApproval(ctx, agents.ApprovalRequest{})
		if e != nil || decision != agents.Deny {
			return agents.Response{}, errors.New("approval was not denied")
		}
		if b.fail {
			return agents.Response{Text: `{"complete":false,"findings":[],"evidence":[],"summary":"evidence unavailable"}`}, nil
		}
	}
	return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"checked"}`}, nil
}
func fixture(t *testing.T, own bool) string {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "seed")
	os.Mkdir(src, 0700)
	for _, args := range [][]string{{"init"}, {"config", "user.name", "Fixture"}, {"config", "user.email", "fixture@example.invalid"}} {
		if _, e := git(ctx, src, args...); e != nil {
			t.Fatal(e)
		}
	}
	os.WriteFile(filepath.Join(src, "source.py"), []byte("x=1\n"), 0600)
	for _, args := range [][]string{{"add", "source.py"}, {"commit", "-m", "fixture"}, {"clone", "--bare", src, filepath.Join(root, "source.git")}} {
		if _, e := git(ctx, src, args...); e != nil {
			t.Fatal(e)
		}
	}
	head, e := git(ctx, src, "rev-parse", "HEAD")
	if e != nil {
		t.Fatal(e)
	}
	route := "other_pr"
	if own {
		route = "own_pr"
	}
	if e = storage.Write(filepath.Join(root, "snapshots", "1.json"), value.Map{"head": strings.TrimSpace(head), "fingerprint": "fixture", "repository": "test/fixture", "route": route, "changed_paths": []any{"source.py"}}); e != nil {
		t.Fatal(e)
	}
	return root
}
func TestBothSchedulersUseSameStagesAndNoReviewWrites(t *testing.T) {
	t.Parallel()
	// This checks correctness, not latency. Native assignment and receipt
	// fixtures sync files, which can exceed one second on hosted race-test VMs.
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own=%t", own), func(t *testing.T) {
			t.Parallel()
			root := fixture(t, own)
			for _, mode := range []string{"go", "agent"} {
				backend := &fakeBackend{wantWrite: own, wantModel: "gpt-fixture"}
				r, e := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: mode, Number: 1, Backend: backend, Model: backend.wantModel, StageTimeout: 15 * time.Second})
				if e != nil {
					t.Fatal(mode, e)
				}
				expected := 2
				if own {
					expected = 4
				}
				if !r.Complete || len(r.Stages) != expected || len(r.Receipts) != expected+map[bool]int{false: 0, true: 1}[mode == "agent"] || r.Patch != "" || r.RemoteMutations != 0 {
					t.Fatalf("bad run %s: %+v", mode, r)
				}
				if _, e := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: mode, Number: 1, Backend: backend}); e == nil {
					t.Fatal("paid work replayed")
				}
			}
		})
	}
}
func TestFailureStopsDependenciesAndRetainsReceipt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"go", "agent"} {
		root := fixture(t, false)
		r, _ := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: mode, Number: 1, Backend: &fakeBackend{fail: true}, StageTimeout: 15 * time.Second})
		if r.Complete || len(r.Stages) != 1 || len(r.Receipts) < 1 {
			t.Fatalf("bad failure %s %+v", mode, r)
		}
	}
}

func TestEditsAuthorizeResolvedChangedPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "unchanged.py")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("unchanged.py", filepath.Join(root, "changed.py")); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"path":"changed.py","old":"old","new":"new"}`)
	if _, err := editTool(root, []any{"changed.py"}).Execute(context.Background(), raw); err == nil {
		t.Fatal("unchanged resolved target modified")
	}
	data, _ := os.ReadFile(target)
	if string(data) != "old" {
		t.Fatal(string(data))
	}
	if _, err := editTool(root, []any{"changed.py", "unchanged.py"}).Execute(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
}

func TestPatchCheckPreservesGitDiagnostics(t *testing.T) {
	t.Parallel()
	root := fixture(t, true)
	if _, err := git(context.Background(), root, "--git-dir="+filepath.Join(root, "source.git"), "config", "core.whitespace", "blank-at-eol"); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{wantWrite: true, edit: json.RawMessage(`{"path":"source.py","old":"x=1","new":"x=2 "}`)}
	run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend})
	if err == nil || run.Complete || !strings.Contains(run.PatchCheck, "source.py:1:") {
		t.Fatalf("patch check = %q, complete = %v, error = %v", run.PatchCheck, run.Complete, err)
	}
}
