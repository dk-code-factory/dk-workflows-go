package workflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func testForkReference(t *testing.T, r *Runtime, bound value.Map) {
	ctx := t.Context()
	loc := r.Locations
	nativeID := tasks.ID()
	input := plugin.Input{Skill: incomingOwner, PR: r.PR, Directory: r.Directory, Request: "Review incoming changes", Options: value.Obj(bound["review_options"])}
	manager, err := plugin.New(ctx, loc, func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		w, err := tasks.OpenWorkflow(loc, id, r.Directory)
		if err != nil {
			return nil, err
		}
		if err = w.Admit(ctx, "incoming-review"); err != nil {
			return nil, err
		}
		key := id + "/reviewer"
		if _, err = w.Begin(ctx, key, "review", false, 1, value.Map{"native_receipt_required": true}); err != nil {
			return nil, err
		}
		report := value.Map{"complete": true, "findings": []any{}, "blockers": []any{}}
		raw, err := value.Canonical(report)
		if err != nil {
			return nil, err
		}
		native := value.Map{"taskId": nativeID, "text": string(raw), "cost": value.Map{"status": "completed"}}
		if err = tasks.SaveNativeReceipt(ctx, loc, key, native); err != nil {
			return nil, err
		}
		receipt, err := tasks.NativeReceiptReference(ctx, loc, key, nativeID, raw, native)
		if err != nil {
			return nil, err
		}
		out := value.Map{"id": key, "complete": true, "native_evidence": receipt, "report": report}
		data, err := value.Canonical(out)
		if err != nil {
			return nil, err
		}
		if err = w.Finish(ctx, key, data, true, false); err != nil {
			return nil, err
		}
		invocation, err := r.Engine.Config.Configured(config.Invocation{Skill: in.Skill, Required: true, Instructions: in.Request, Options: in.Options}, r.Repository, r.Engine.Upstream)
		if err != nil {
			return nil, err
		}
		evidence, err := r.beginIncomingReview(ctx, Request{ID: id, Invocation: invocation})
		if err != nil {
			return nil, err
		}
		gate := id + "/finalizers/0"
		if _, err = w.BeginObservation(ctx, gate, "approve", value.Map{"live_check": "fork-ci"}); err != nil {
			return nil, err
		}
		// Complete a real no-op finalizer. A gate appears on the next
		// enumeration, after the review has been saved.
		evidence.evidence = value.MustDigest(out)
		approval, err := r.approveForkCI(ctx, Request{ID: gate, forkReview: evidence, incomingParent: &invocation})
		if err != nil {
			return nil, err
		}
		approval.LiveCheck, approval.State = "fork-ci", "succeeded"
		data, err = value.Canonical(approval)
		if err != nil {
			return nil, err
		}
		if err = w.Finish(ctx, gate, data, true, false); err != nil {
			return nil, err
		}
		result := value.Map{"id": id, "complete": true, "report": value.Map{"tasks": []any{out, approval}}}
		data, err = value.Canonical(result)
		if err != nil {
			return nil, err
		}
		return result, w.FinishRun(ctx, "succeeded", data)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background())
	started, err := manager.Start(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(started["id"])
	done, err := manager.Wait(ctx, id, 10*time.Second)
	if err != nil || done["state"] != "succeeded" {
		t.Fatal(done, err)
	}
	if err = manager.Close(ctx); err != nil {
		t.Fatal(err)
	}
	root, err := loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	check := func(ref, want string) {
		t.Helper()
		got, err := r.ForkHandoff(ctx, "bridge", value.Merge(bound, value.Map{"evidence": ref}))
		if err != nil || got["action"] != want || want == "approve" && got["resume_workflow"] != id || want == "review" && (!value.Text(got["reason"]) || got["resume_workflow"] != nil) {
			t.Fatal(got, err)
		}
	}
	check(id, "approve")
	check(filepath.Join(root, "plugin-runs", id, "run.json"), "approve")
	check(filepath.Join(t.TempDir(), id, "run.json"), "review")
	dirty := filepath.Join(r.Directory, "unreviewed.txt")
	if err = os.WriteFile(dirty, []byte("new change"), 0600); err != nil {
		t.Fatal(err)
	}
	check(id, "review")
	if err = os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	check(id, "approve")
	bound["review_options"] = value.Map{}
	check(id, "review")
	bound["review_options"] = input.Options
	if err = os.Remove(filepath.Join(root, "native-results", nativeID+".json")); err != nil {
		t.Fatal(err)
	}
	check(id, "review")
}
