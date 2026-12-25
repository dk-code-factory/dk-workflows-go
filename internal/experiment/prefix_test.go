package experiment

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestRequestFingerprintBindsAssignmentNativeControlsAndTools(t *testing.T) {
	t.Parallel()
	snapshot := value.Map{"head": "pinned", "fingerprint": "snapshot"}
	worker := &workflow.SDKWorker{Provider: agents.Codex, Model: "gpt-fixture", Directory: t.TempDir()}
	request := workflow.Request{ID: "experiment/0", Role: "reviewer", Invocation: config.Invocation{Instructions: "Review", Options: value.Map{}}, Inputs: value.Map{"head": "pinned"}}
	cfg, prompt, err := worker.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	before, err := requestFingerprint(request, cfg, prompt, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*workflow.Request, *agents.AgentConfig, *string){
		func(r *workflow.Request, _ *agents.AgentConfig, _ *string) {
			r.Invocation.Instructions = "Different review"
		},
		func(_ *workflow.Request, c *agents.AgentConfig, _ *string) {
			c.Instructions += "Different native prompt"
		},
		func(_ *workflow.Request, c *agents.AgentConfig, _ *string) { c.Model = "gpt-other" },
		func(_ *workflow.Request, c *agents.AgentConfig, _ *string) {
			c.Native = value.Map{"thread": value.Map{"approvalPolicy": "always"}}
		},
		func(_ *workflow.Request, c *agents.AgentConfig, _ *string) {
			c.Tools = []agents.Tool{{Name: "shell", InputSchema: value.Map{"type": "object"}}}
		},
		func(_ *workflow.Request, _ *agents.AgentConfig, text *string) { *text += "changed input" },
	} {
		copyRequest, copyConfig, copyPrompt := request, cfg, prompt
		mutate(&copyRequest, &copyConfig, &copyPrompt)
		after, err := requestFingerprint(copyRequest, copyConfig, copyPrompt, snapshot)
		if err != nil || before == after {
			t.Fatal("contract did not bind a changed input", err)
		}
	}
	cfg.Directory = t.TempDir()
	if after, err := requestFingerprint(request, cfg, prompt, snapshot); err != nil || after != before {
		t.Fatal("same pinned source cannot use a distinct checkout", err)
	}
}

func TestLegacyTypedSnapshotDigestSurvivesJSONPersistence(t *testing.T) {
	t.Parallel()
	snapshot := value.Map{"head": "commit", "route": "own_pr", "pr": github.Pull{Head: "commit", Number: 1, AuthorID: 2}}
	snapshot["fingerprint"] = value.MustDigest(snapshot)
	path := filepath.Join(t.TempDir(), "snapshot.json")
	if err := storage.Write(path, snapshot); err != nil {
		t.Fatal(err)
	}
	persisted, err := storage.Read(path)
	if err != nil || !snapshotIdentity(persisted) {
		t.Fatal("legacy typed snapshot did not verify", err)
	}
	persisted["head"] = "changed"
	if snapshotIdentity(persisted) {
		t.Fatal("accepted modified snapshot with the original digest")
	}
}

type prefixBackend struct {
	calls      []string
	wantModel  string
	wrongModel bool
}

func (b *prefixBackend) Run(ctx context.Context, request agents.Request, _ func(agents.Event)) (agents.Response, error) {
	payload, err := value.Object([]byte(request.Prompt))
	if err != nil {
		return agents.Response{}, err
	}
	id := value.String(payload["assignment"])
	b.calls = append(b.calls, id)
	if b.wantModel != "" && request.Agent.Model != b.wantModel {
		return agents.Response{}, fmt.Errorf("model not pinned: %q", request.Agent.Model)
	}
	if id == "experiment/0" {
		catalog := value.Obj(value.Obj(payload["inputs"])["evidence_pages"])
		for _, tool := range request.Agent.Tools {
			if tool.Name != "read_evidence" {
				continue
			}
			for _, kind := range []string{"metadata", "diff", "feedback"} {
				for n := 0; n < value.Int(catalog[kind]); n++ {
					args, _ := json.Marshal(value.Map{"kind": kind, "page": n})
					if _, err := tool.Execute(ctx, args); err != nil {
						return agents.Response{}, err
					}
				}
			}
			// A rejected request must remain in the log without counting as a delivery.
			if _, err := tool.Execute(ctx, json.RawMessage(`{"kind":"diff","page":99}`)); err == nil {
				return agents.Response{}, fmt.Errorf("out-of-range page accepted")
			}
		}
	}
	model := "gpt-fixture"
	if b.wrongModel {
		model = "gpt-wrong"
	}
	return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"checked","verifications":[]}`, Accounting: &agents.NativeAccounting{Provider: agents.Codex, Model: model, Usage: json.RawMessage(`{"input_tokens":10,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":2}`)}}, nil
}

func prefixFixture(t *testing.T) (string, string, value.Map) {
	t.Helper()
	root := fixture(t, true)
	snapshotPath := filepath.Join(root, "snapshots", "1.json")
	snapshot, err := storage.Read(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	delete(snapshot, "fingerprint")
	snapshot["fingerprint"] = value.MustDigest(snapshot)
	if err := storage.Write(snapshotPath, snapshot); err != nil {
		t.Fatal(err)
	}
	backend := &prefixBackend{}
	run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Paged: true, Model: "gpt-fixture"})
	if err != nil || !run.Complete || len(backend.calls) != 4 {
		t.Fatal(run, err, backend.calls)
	}
	if len(run.Tools) == 0 || run.Tools[len(run.Tools)-1]["rejected"] != true {
		t.Fatal("rejected page was not retained", run.Tools)
	}
	return root, filepath.Join(root, "runs", "1-codex-go-paged", "result.json"), snapshot
}

func TestFrozenPrefixChargesOnlyFreshDownstreamMessages(t *testing.T) {
	t.Parallel()
	root, path, _ := prefixFixture(t)
	original, _ := os.ReadFile(path)
	for _, handoffs := range []bool{false, true} {
		backend := &prefixBackend{wantModel: "gpt-fixture"}
		options := Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Paged: true, Prefix: path, Handoffs: handoffs}
		run, err := Execute(context.Background(), options)
		if err != nil || !run.Complete || len(run.Stages) != 4 || len(run.Receipts) != 2 || !value.Equal(backend.calls, []string{"experiment/2", "experiment/3"}) {
			t.Fatal(run, err, backend.calls)
		}
		if !run.Stages[0].Reused || !run.Stages[1].Reused || run.Stages[2].Reused || run.ImportedPrefix["model"] != "gpt-fixture" || run.Patch != "" || run.RemoteMutations != 0 {
			t.Fatal("incorrect prefix attribution", run)
		}
		for _, receipt := range run.Receipts {
			if receipt["stage"] != "experiment/2" && receipt["stage"] != "experiment/3" {
				t.Fatal("recharged imported native work", receipt)
			}
		}
		if _, err := Execute(context.Background(), options); err == nil {
			t.Fatal("replayed paid downstream work")
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(original) {
		t.Fatal("modified original baseline")
	}
}

func TestPrefixMismatchFailsBeforeModelSubmission(t *testing.T) {
	t.Parallel()
	root, path, _ := prefixFixture(t)
	original, _ := os.ReadFile(path)
	mutations := []func(*Run){
		func(r *Run) { r.Snapshot = "wrong" },
		func(r *Run) { r.Stages[0].Complete = false },
		func(r *Run) { r.Stages[1].Error = "incomplete" },
		func(r *Run) { r.Stages[0].Reused = true },
		func(r *Run) { r.Stages[0].Report["summary"] = "modified" },
		func(r *Run) { r.Receipts = nil },
		func(r *Run) { r.Receipts = append(r.Receipts, r.Receipts[0]) },
		func(r *Run) { value.Obj(value.Obj(r.Receipts[0]["result"])["cost"])["status"] = "failed" },
		func(r *Run) { value.Obj(r.Receipts[0]["result"])["provider"] = "claude" },
		func(r *Run) {
			value.Obj(value.List(value.Obj(value.Obj(r.Receipts[1]["result"])["cost"])["models"])[0])["model"] = "gpt-other"
		},
		func(r *Run) { r.Tools = append(r.Tools, value.Map{"stage": "experiment/0", "name": "edit_file"}) },
		func(r *Run) { value.Obj(r.Coverage["experiment/0"])["diff"] = 99 },
		func(r *Run) { value.Obj(r.Tools[0]["input"])["page"] = 99 },
		func(r *Run) { r.Tools[0]["rejected"] = true },
		func(r *Run) { r.Tools = nil },
		func(r *Run) { r.Options.Paged = false },
		func(r *Run) { r.Options.Prefix = "recursive" },
		func(r *Run) { r.Options.Model = "" },
		func(r *Run) { r.RequestContracts = nil },
		func(r *Run) { r.RequestContracts["experiment/0"] = "different actual request" },
		func(r *Run) { r.Route = "other_pr" },
	}
	for n, mutation := range mutations {
		var source Run
		if err := json.Unmarshal(original, &source); err != nil {
			t.Fatal(err)
		}
		mutation(&source)
		badPath := filepath.Join(root, fmt.Sprintf("bad-prefix-%d.json", n))
		if err := storage.Write(badPath, source); err != nil {
			t.Fatal(err)
		}
		backend := &prefixBackend{}
		run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Paged: true, Prefix: badPath})
		if err == nil || len(backend.calls) != 0 || len(run.Receipts) != 0 {
			t.Fatalf("mutation %d submitted model work: %#v, %v", n, run, err)
		}
	}
}

func TestUnexpectedFreshModelReceiptIsRetainedAndStops(t *testing.T) {
	t.Parallel()
	root, path, _ := prefixFixture(t)
	backend := &prefixBackend{wantModel: "gpt-fixture", wrongModel: true}
	run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Paged: true, Prefix: path})
	if err == nil || run.Complete || len(run.Receipts) != 1 || !value.Equal(backend.calls, []string{"experiment/2"}) {
		t.Fatal(run, err, backend.calls)
	}
}

func TestExplicitModelConflictFailsBeforePrefixOrFreshWork(t *testing.T) {
	t.Parallel()
	root, path, _ := prefixFixture(t)
	backend := &prefixBackend{}
	run, err := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: backend, StageTimeout: 15 * time.Second, Paged: true, Prefix: path, Model: "gpt-other"})
	if err == nil || len(backend.calls) != 0 || len(run.Receipts) != 0 || len(run.Stages) != 0 {
		t.Fatal("silently ignored the requested model", run, err, backend.calls)
	}
}

func TestValidateCapturedPrefix(t *testing.T) {
	t.Parallel()
	path := os.Getenv("HANDOFF_PREFIX_SOURCE")
	if path == "" {
		t.Skip("set HANDOFF_PREFIX_SOURCE to validate a captured baseline prefix without model calls")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var source Run
	if err := json.Unmarshal(data, &source); err != nil {
		t.Fatal(err)
	}
	snapshot, err := storage.Read(filepath.Join(source.Options.Root, "snapshots", fmt.Sprintf("%d.json", source.Options.Number)))
	if err != nil {
		t.Fatal(err)
	}
	options := source.Options
	options.Prefix = path
	prefix, err := loadPrefix(options, snapshot)
	if err != nil || len(prefix.stages) != 2 {
		t.Fatal(prefix, err)
	}
	t.Log(prefix.reference)
}

func TestPrefixUsesLiveStrictReportDecoding(t *testing.T) {
	t.Parallel()
	for _, introduction := range []string{"", "Here are the results.\n"} {
		t.Run(fmt.Sprintf("prose=%t", introduction != ""), func(t *testing.T) {
			t.Parallel()
			_, path, snapshot := prefixFixture(t)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var source Run
			if err := json.Unmarshal(data, &source); err != nil {
				t.Fatal(err)
			}
			for n := 0; n < 2; n++ {
				result := value.Obj(source.Receipts[n]["result"])
				text := introduction + "```json\n" + value.String(result["text"]) + "\n```"
				result["text"] = text
				source.Stages[n].Original = []byte(text)
			}
			if err := storage.Write(path, source); err != nil {
				t.Fatal(err)
			}
			options := source.Options
			options.Prefix = path
			prefix, err := loadPrefix(options, snapshot)
			if introduction != "" {
				if err == nil {
					t.Fatal("prose-prefixed report imported", prefix)
				}
			} else if err != nil || len(prefix.stages) != 2 {
				t.Fatal("supported exact JSON fence rejected", prefix, err)
			}
		})
	}
}
