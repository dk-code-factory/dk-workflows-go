package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func retainedFixture(t *testing.T) (*ManagedWorker, *int) {
	t.Helper()
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	resource := filepath.Join(t.TempDir(), "guidance")
	if err = storage.Atomic(resource, []byte("fixture semantic guidance")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": "review", "instructions": "Assess supplied code"}, "skill": value.Map{"identity": "dk-workflows-go:review", "resources": value.Map{"guidance": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}
	calls := new(int)
	w := &ManagedWorker{Store: store, Spec: func(_ context.Context, r Request) (value.Map, error) {
		captured := value.Clone(spec).(value.Map)
		value.Obj(captured["task"])["id"] = r.ID
		return captured, nil
	}}
	w.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		*calls++
		report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"source"}})
		original, _ := value.Canonical(report)
		return recordManagedFixture(t, store, r, Outcome{ID: r.ID, Complete: true, Accepted: true, Evidence: "fixture-task", Original: original, NativeReceipt: value.Map{"taskId": "fixture-task", "text": string(original), "cost": value.Map{"status": "completed"}}, Report: report}), nil
	})
	return w, calls
}

func TestManagedFreshAndValidation(t *testing.T) {
	t.Parallel()
	w, calls := retainedFixture(t)
	ctx := context.Background()
	request := Request{ID: "review", Role: "reviewer"}
	if _, err := w.Execute(ctx, request); err != nil {
		t.Fatal(err)
	}
	reject := errors.New("current validator rejects result")
	request.Validate = func(value.Map) error { return reject }
	if _, err := w.Execute(ctx, request); !errors.Is(err, reject) || *calls != 1 {
		t.Fatalf("reuse skipped current validation or invoked work: %v, calls=%d", err, *calls)
	}
	request.Validate = nil
	w.Start.Fresh = true
	fresh, err := w.Execute(ctx, request)
	if err != nil || fresh.Reused || !fresh.Complete || *calls != 2 {
		t.Fatalf("fresh did not invoke: %+v %v calls=%d", fresh, err, *calls)
	}
}

func TestManagedFailedAndUncertainWorkIsNotReused(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"failed", "incomplete", "missing_terminal_receipt"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w, _ := retainedFixture(t)
			calls := 0
			w.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				calls++
				out := Outcome{ID: r.ID, Accepted: true, Original: []byte(`{"complete":false,"findings":[]}`), Report: value.Map{"complete": false, "findings": []any{}}}
				if kind != "missing_terminal_receipt" {
					out.Evidence = "fixture-failed-task"
					out.NativeReceipt = value.Map{"taskId": out.Evidence, "cost": value.Map{"status": "failed"}}
				}
				if kind == "failed" {
					return out, errors.New("fixture backend failed")
				}
				return out, nil
			})
			_, _ = w.Execute(context.Background(), Request{ID: "review", Role: "reviewer"})
			second, err := w.Execute(context.Background(), Request{ID: "review", Role: "reviewer"})
			if second.Reused {
				t.Fatal("reused non-complete work")
			}
			if kind == "missing_terminal_receipt" && (err == nil || calls != 1) {
				t.Fatalf("uncertain work replayed without recovery: %v calls=%d", err, calls)
			}
		})
	}
}

// TestRetainedReceiptReplay is an opt-in, offline cache experiment. It imports
// actual historical receipt bytes as explicitly labeled fixture observations,
// never claims a new native invocation and never contacts providers or GitHub.
func TestRetainedReceiptReplay(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_REUSE_RECEIPTS")
	if root == "" {
		t.Skip("set DK_REUSE_RECEIPTS to a retained PR experiment root")
	}
	rows := []any{}
	for _, number := range []int{865, 1324, 1316, 1309} {
		for _, provider := range []string{"codex", "claude"} {
			name := fmt.Sprintf("%d-%s-go", number, provider)
			if number == 1316 || number == 1309 {
				name += "-paged"
			}
			path := filepath.Join(root, "runs", name, "result.json")
			retained, err := storage.Read(path)
			if err != nil || retained["complete"] != true || !value.Text(retained["snapshot_fingerprint"]) {
				t.Fatalf("unusable retained experiment %s: %v", name, err)
			}
			for _, raw := range value.List(retained["receipts"]) {
				row := value.Obj(raw)
				id := value.String(row["stage"])
				if !strings.HasSuffix(id, "/0") && !strings.HasSuffix(id, "/1") {
					continue // Editing and post-edit results are not reuse candidates.
				}
				receipt := value.Obj(row["result"])
				original := []byte(value.String(receipt["text"]))
				report, err := parseReport(string(original))
				if err != nil || report["complete"] != true || value.Obj(receipt["cost"])["status"] != "completed" || !value.Text(receipt["taskId"]) {
					t.Fatalf("unusable original receipt %s/%s: %v", name, id, err)
				}
				w, _ := retainedFixture(t)
				calls := 0
				w.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
					calls++
					if err := storage.Write(filepath.Join(filepath.Dir(w.Store.Root), "native-results", value.String(receipt["taskId"])+".json"), value.Map{"assignment": r.ID, "result": receipt}); err != nil {
						t.Fatal(err)
					}
					return Outcome{ID: r.ID, Complete: true, Evidence: value.String(receipt["taskId"]), Original: original, NativeReceipt: receipt, Report: report}, nil
				})
				priorSpec := w.Spec
				w.Spec = func(ctx context.Context, r Request) (value.Map, error) {
					spec, err := priorSpec(ctx, r)
					spec["inputs"] = value.Map{"historical_experiment": path}
					spec["options"] = value.Map{"fixture_replay": true, "source_fingerprint": retained["snapshot_fingerprint"], "stage": id}
					return spec, err
				}
				request := Request{ID: id, Role: "reviewer"}
				cold, err := w.Execute(context.Background(), request)
				if err != nil || cold.Reused || calls != 1 {
					t.Fatalf("cold replay %s/%s: %v", name, id, err)
				}
				warm, err := w.Execute(context.Background(), request)
				if err != nil || !warm.Reused || calls != 1 || !value.Equal(warm.Report, report) || string(warm.Original) != string(original) || !value.Equal(warm.NativeReceipt, receipt) {
					t.Fatalf("warm replay %s/%s: %v", name, id, err)
				}
				rows = append(rows, value.Map{"case": name, "stage": id, "source_task_id": receipt["taskId"], "original_usage": value.Obj(receipt["cost"])["models"], "original_cost_is_not_new_work": true, "cold_fixture_reads": 1, "warm_fixture_reads": 0, "warm_native_submissions": 0, "warm_incremental_tokens": 0, "original_report_identical": true})
			}
		}
	}
	if len(rows) != 16 {
		t.Fatalf("expected 16 read-only review/verification receipts, got %d", len(rows))
	}
	measurement := value.Map{"method": "offline replay of actual historical terminal receipts through fixture-only managed stores", "fresh_live_comparison": false, "provider_calls": 0, "remote_mutations": 0, "rows": rows}
	if output := os.Getenv("DK_REUSE_OUTPUT"); output != "" {
		if err := storage.Write(output, measurement); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("replayed %d actual terminal receipts; all warm reports and original bytes identical; warm worker/native calls=0", len(rows))
}
