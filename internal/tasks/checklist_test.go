package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func checklistReport(complete bool) value.Map {
	items := []any{}
	for _, raw := range value.List(CompletionChecklist()["items"]) {
		item := value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"assigned source"}}
		if !complete {
			item = value.Map{"id": value.Obj(raw)["id"], "status": "unfinished", "reason": "required evidence unavailable"}
		}
		items = append(items, item)
	}
	return value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}, "checklist": items}
}
func pendingCompletion(t testing.TB) (*Store, Capture) {
	t.Helper()
	s, _, c := testStore(t)
	c.Checklist = CompletionChecklist()
	started, err := s.Start(context.Background(), c, StartOptions{Run: "run", Cycle: "cycle"})
	if err != nil {
		t.Fatal(err)
	}
	report := value.Map{"complete": true, "findings": []any{}}
	raw, _ := value.Canonical(report)
	done, err := s.Finish(context.Background(), c, value.String(value.Obj(started["claim"])["id"]), raw, report, "complete")
	if err != nil || done["status"] != "acceptance_pending" {
		t.Fatal(done, err)
	}
	return s, c
}
func TestCompletionExhaustionPreservesPrimaryAndBudgets(t *testing.T) {
	t.Parallel()
	s, c := pendingCompletion(t)
	before, _ := s.Read()
	original := value.Clone(value.Obj(value.Obj(before["entries"])[c.Key])["result"])
	for n := 0; n < 3; n++ {
		state, err := s.BeginCompletion(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		report := checklistReport(false)
		raw, _ := value.Canonical(report)
		receipt := completionNativeFixture(t, s, c, value.String(state["round"]), raw)
		accepted, err := s.FinishCompletion(context.Background(), c, value.String(state["round"]), raw, report, receipt)
		if err != nil || accepted {
			t.Fatal(accepted, err)
		}
	}
	reopened := &Store{Root: s.Root, Subject: s.Subject}
	state, err := reopened.Completion(c.Key)
	if err != nil || state["outcome"] != "failed" || len(value.List(state["checks"])) != 3 {
		t.Fatal(state, err)
	}
	if _, err = reopened.BeginCompletion(context.Background(), c); err == nil {
		t.Fatal("renewed check allowance")
	}
	if err = reopened.ValidateOriginal(c.Key, value.Obj(original), value.MustDigest(c.Checklist)); err == nil {
		t.Fatal("exhausted mandatory checks established success")
	}
	after, _ := s.Read()
	entry := value.Obj(value.Obj(after["entries"])[c.Key])
	if !value.Equal(before["runs"], after["runs"]) || !value.Equal(original, entry["result"]) || !value.Equal(value.Obj(value.Obj(before["entries"])[c.Key])["attempts"], entry["attempts"]) {
		t.Fatal("reset native originals/history/budgets")
	}
}
func TestCompletionUnsupportedOrDamagedStateBlocksRecovery(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"schema", "result", "contract", "allowance", "disposition", "native attempt"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			s, c := pendingCompletion(t)
			m, _ := s.Read()
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			state := value.Obj(entry["go_completion"])
			switch mode {
			case "schema":
				state["schema"] = 99
			case "result":
				state["primary"] = "wrong"
			case "contract":
				delete(value.Obj(state["contract"]), "items")
			case "allowance":
				state["checks"] = nil
			case "disposition":
				state["outcome"] = "unsupported"
			case "native attempt":
				value.Obj(value.List(entry["attempts"])[0])["status"] = "unsupported"
			}
			if err := storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(s.Manifest())
			if _, err := s.Start(context.Background(), c, StartOptions{Run: "run", Cycle: "cycle", Retry: true}); err == nil {
				t.Fatal("damaged state admitted")
			}
			after, _ := os.ReadFile(s.Manifest())
			if string(before) != string(after) {
				t.Fatal("damaged state rewritten")
			}
		})
	}
}
func TestCompletionRejectsInvalidReceiptAndChangedInputs(t *testing.T) {
	t.Parallel()
	s, c := pendingCompletion(t)
	round, err := s.BeginCompletion(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	raw, _ := value.Canonical(report)
	for _, receipt := range []value.Map{nil, {"taskId": ID(), "text": string(raw), "cost": value.Map{"status": "failed"}}, {"taskId": ID(), "text": "different", "cost": value.Map{"status": "completed"}}} {
		if accepted, err := s.FinishCompletion(context.Background(), c, value.String(round["round"]), raw, report, receipt); err == nil || accepted {
			t.Fatal("invalid receipt accepted")
		}
	}
	changed := c
	changed.Fingerprint = "changed"
	receipt := value.Map{"taskId": ID(), "text": string(raw), "cost": value.Map{"status": "completed"}}
	if accepted, err := s.FinishCompletion(context.Background(), changed, value.String(round["round"]), raw, report, receipt); err == nil || accepted {
		t.Fatal("stale check accepted")
	}
	state, err := s.Completion(c.Key)
	if err != nil || state["outcome"] != "running" || len(value.List(state["checks"])) != 0 {
		t.Fatal("lost uncertain round", state, err)
	}
}
func TestCompletionContractRefreshDoesNotRepeatPrimary(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	c.Checklist = CompletionChecklist()
	started, _ := s.Start(context.Background(), c, StartOptions{})
	report := checklistReport(true)
	raw, _ := value.Canonical(report)
	_, err := s.Finish(context.Background(), c, value.String(value.Obj(started["claim"])["id"]), raw, report, "complete")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := s.Read()
	changed := c
	changed.Checklist = value.Clone(c.Checklist).(value.Map)
	changed.Checklist["items"] = append(value.List(changed.Checklist["items"]), value.Map{"id": "invariant", "text": "Verify a new required invariant"})
	result, err := s.Start(context.Background(), changed, StartOptions{})
	if err != nil || result["action"] != "recheck" {
		t.Fatal(result, err)
	}
	after, _ := s.Read()
	if !value.Equal(value.Obj(value.Obj(before["entries"])[c.Key])["result"], value.Obj(value.Obj(after["entries"])[c.Key])["result"]) {
		t.Fatal("replaced immutable primary")
	}
	// Artifact corruption must remain a blocker even when its outer schema is valid.
	entry := value.Obj(value.Obj(after["entries"])[c.Key])
	path := filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"]))
	if err := storage.Atomic(path, []byte(`{"contract":2}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(context.Background(), changed, StartOptions{}); err == nil {
		t.Fatal("corrupted original reused")
	}
}

func completionNativeFixture(t testing.TB, s *Store, c Capture, round string, original []byte) value.Map {
	t.Helper()
	id := ID()
	receipt := value.Map{"taskId": id, "provider": "codex", "agent": "reviewer", "text": string(original), "cost": value.Map{"taskId": id, "provider": "codex", "agent": "reviewer", "status": "completed"}}
	path := filepath.Join(filepath.Dir(s.Root), "native-results", id+".json")
	if err := storage.Write(path, value.Map{"assignment": CompletionAssignment(c.Key, round), "result": receipt}); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestCompletionContractChangesPreserveEveryUnresolvedSubmission(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"running", "interrupted", "uncertain"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			s, c := pendingCompletion(t)
			state, err := s.BeginCompletion(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if disposition != "running" {
				if err = s.StopCompletion(context.Background(), c, value.String(state["round"]), disposition == "uncertain", nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(s.Manifest())
			changed := c
			changed.Checklist = value.Clone(c.Checklist).(value.Map)
			value.Obj(value.List(changed.Checklist["items"])[0])["text"] = "Additional applicable scope requirement"
			s = &Store{Root: s.Root, Subject: s.Subject}
			if _, err = s.Start(context.Background(), changed, StartOptions{Run: "run", Cycle: "cycle", Retry: true}); err == nil {
				t.Fatal("contract refresh reopened unresolved native submission")
			}
			if _, err = s.BeginCompletion(context.Background(), changed); err == nil {
				t.Fatal("unresolved native check replayed")
			}
			after, _ := os.ReadFile(s.Manifest())
			if string(before) != string(after) {
				t.Fatal("lost original round or allowances")
			}
		})
	}
}
func TestCompletionGeneratedAdmissionPreservesExistingRecoveryGates(t *testing.T) {
	t.Parallel()
	for _, gate := range []string{"legacy pending", "legacy unsupported", "invalidated", "once missing", "once changed"} {
		t.Run(gate, func(t *testing.T) {
			t.Parallel()
			s, c := pendingCompletion(t)
			m, _ := s.Read()
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			opts := StartOptions{Run: "run", Cycle: "cycle"}
			switch gate {
			case "legacy pending":
				entry["checklist"] = value.Map{"outcome": "pending"}
			case "legacy unsupported":
				entry["checklist"] = "unknown schema"
			case "invalidated":
				entry["invalidated"] = value.Map{"reason": "explicit invalidation"}
			case "once missing":
				opts.OnceIdentity = "assignment"
			case "once changed":
				entry["go_reviewer_phase"] = value.Map{"run": "run", "identity": "original"}
				opts.OnceIdentity = "changed"
			}
			if err := storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(s.Manifest())
			if _, err := s.Start(context.Background(), c, opts); err == nil {
				t.Fatal("generated completion bypassed existing recovery gate")
			}
			if gate == "legacy pending" || gate == "legacy unsupported" || gate == "invalidated" {
				if _, err := s.BeginCompletion(context.Background(), c); err == nil {
					t.Fatal("direct completion bypassed recovery gate")
				}
			}
			after, _ := os.ReadFile(s.Manifest())
			if string(before) != string(after) {
				t.Fatal("recovery gate rewrote history")
			}
		})
	}
}
func acceptedCompletion(t testing.TB) (*Store, Capture) {
	t.Helper()
	s, c := pendingCompletion(t)
	state, err := s.BeginCompletion(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	raw, _ := value.Canonical(report)
	receipt := completionNativeFixture(t, s, c, value.String(state["round"]), raw)
	ok, err := s.FinishCompletion(context.Background(), c, value.String(state["round"]), raw, report, receipt)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return s, c
}
func TestCompletionRehashedUnsupportedArtifactsAndClaimsBlockRecovery(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"claim", "schema", "round format", "foreign round", "normalized report", "native ref", "native original missing", "native authority foreign", "native cost identity"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			s, c := acceptedCompletion(t)
			m, _ := s.Read()
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			state := value.Obj(entry["go_completion"])
			ref := value.Obj(value.List(state["checks"])[0])
			artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
			if err != nil {
				t.Fatal(err)
			}
			nativeRef := value.Obj(artifact["native_result"])
			nativePath := filepath.Join(filepath.Dir(s.Root), "native-results", value.String(nativeRef["file"]))
			switch damage {
			case "claim":
				state["claim"] = ID()
			case "schema":
				artifact["schema"] = 99
			case "round format":
				artifact["round"] = "invalid"
			case "foreign round":
				artifact["round"] = ID()
			case "normalized report":
				value.Obj(artifact["report"])["omitted_obligation"] = "invented normalized claim"
			case "native ref":
				nativeRef["assignment"] = "foreign task/round"
			case "native original missing":
				if err = os.Remove(nativePath); err != nil {
					t.Fatal(err)
				}
			case "native authority foreign":
				authority, _ := storage.Read(nativePath)
				authority["assignment"] = "foreign task/round"
				if err = storage.Write(nativePath, authority); err != nil {
					t.Fatal(err)
				}
			case "native cost identity":
				authority, _ := storage.Read(nativePath)
				value.Obj(value.Obj(authority["result"])["cost"])["taskId"] = ID()
				if err = storage.Write(nativePath, authority); err != nil {
					t.Fatal(err)
				}
				b, _ := os.ReadFile(nativePath)
				nativeRef["hash"] = value.Hash(b)
			}
			hash := value.MustDigest(artifact)
			if err = storage.Write(filepath.Join(s.Root, "results", hash+".json"), artifact); err != nil {
				t.Fatal(err)
			}
			ref["hash"], ref["file"] = hash, hash+".json"
			if err = storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(s.Manifest())
			s = &Store{Root: s.Root, Subject: s.Subject}
			if _, err = s.Start(context.Background(), c, StartOptions{}); err == nil {
				t.Fatal("unsupported/damaged evidence reused")
			}
			if _, err = s.BeginCompletion(context.Background(), c); err == nil {
				t.Fatal("damaged evidence admitted another check")
			}
			after, _ := os.ReadFile(s.Manifest())
			if string(before) != string(after) {
				t.Fatal("damaged evidence rewrote original history")
			}
		})
	}
}
func TestCompletionForeignOrMissingNativeAuthorityPreventsAcceptance(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing", "foreign assignment", "different round", "different result", "bad cost"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			s, c := pendingCompletion(t)
			state, _ := s.BeginCompletion(context.Background(), c)
			round := value.String(state["round"])
			report := checklistReport(true)
			raw, _ := value.Canonical(report)
			receipt := completionNativeFixture(t, s, c, round, raw)
			path := filepath.Join(filepath.Dir(s.Root), "native-results", value.String(receipt["taskId"])+".json")
			authority, _ := storage.Read(path)
			switch damage {
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "foreign assignment":
				authority["assignment"] = CompletionAssignment(ID(), round)
			case "different round":
				authority["assignment"] = CompletionAssignment(c.Key, ID())
			case "different result":
				value.Obj(authority["result"])["text"] = "foreign native result"
			case "bad cost":
				value.Obj(receipt["cost"])["taskId"] = ID()
				authority["result"] = receipt
			}
			if damage != "missing" {
				if err := storage.Write(path, authority); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := s.FinishCompletion(context.Background(), c, round, raw, report, receipt); err == nil || ok {
				t.Fatal("unbound native authority accepted")
			}
			current, err := s.Completion(c.Key)
			if err != nil || current["outcome"] != "running" || len(value.List(current["checks"])) != 0 {
				t.Fatal("lost unresolved submitted check", current, err)
			}
		})
	}
}

func TestCompletionReportRetainsFindingsFromEarlierRoundsAndContractRefresh(t *testing.T) {
	t.Parallel()
	s, c := pendingCompletion(t)
	for n := 0; n < 2; n++ {
		state, err := s.BeginCompletion(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		report := checklistReport(n == 1)
		report["findings"] = []any{value.Map{"summary": "Repeated finding remains unresolved"}}
		if n == 0 {
			report["findings"] = append(value.List(report["findings"]), value.Map{"summary": "Earlier-round-only finding remains unresolved"})
		}
		raw, _ := value.Canonical(report)
		receipt := completionNativeFixture(t, s, c, value.String(state["round"]), raw)
		ok, err := s.FinishCompletion(context.Background(), c, value.String(state["round"]), raw, report, receipt)
		if err != nil || ok != (n == 1) {
			t.Fatal(ok, err)
		}
	}
	changed := c
	changed.Checklist = value.Clone(c.Checklist).(value.Map)
	changed.Checklist["items"] = append(value.List(changed.Checklist["items"]), value.Map{"id": "extra", "text": "Verify an added deliverable"})
	if result, err := s.Start(context.Background(), changed, StartOptions{}); err != nil || result["action"] != "recheck" {
		t.Fatal(result, err)
	}
	state, err := s.BeginCompletion(context.Background(), changed)
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	report["checklist"] = append(value.List(report["checklist"]), value.Map{"id": "extra", "status": "completed", "evidence": []any{"original source"}})
	raw, _ := value.Canonical(report)
	receipt := completionNativeFixture(t, s, changed, value.String(state["round"]), raw)
	if ok, err := s.FinishCompletion(context.Background(), changed, value.String(state["round"]), raw, report, receipt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	projected, err := s.Report(c.Key, value.Obj(entry["result"]))
	if err != nil || len(value.List(projected["findings"])) != 2 || len(value.List(projected["completion_evidence"])) != 3 {
		t.Fatal("lost finding-bearing originals or duplicate normalization", projected, err)
	}
	for i, raw := range value.List(projected["completion_evidence"])[:2] {
		artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(value.Obj(raw)["file"])))
		if err != nil || len(value.List(value.Obj(artifact["report"])["findings"])) != 2-i {
			t.Fatal("original finding-bearing round changed", artifact, err)
		}
	}
	original, err := s.Saved(entry)
	if err != nil || len(value.List(value.Obj(original["normalized"])["findings"])) != 0 {
		t.Fatal("rewrote original primary", original, err)
	}
	reopened := &Store{Root: s.Root, Subject: s.Subject}
	reused, err := reopened.Report(c.Key, value.Obj(entry["result"]))
	if err != nil || !value.Equal(reused, projected) {
		t.Fatal("fresh reuse lost earlier-only findings or deduplication", reused, err)
	}
}

func TestCompletionActiveReplacementOwnsItsCaptureAndMissingClaimBlocksReuse(t *testing.T) {
	t.Parallel()
	s, c := acceptedCompletion(t)
	changed := c
	changed.Components = value.Clone(c.Components).(value.Map)
	value.Obj(changed.Components["task"])["instructions"] = "new explicitly assigned work"
	changed.Fingerprint = value.MustDigest(changed.Components)
	// Ordinary explicit new work uses a new cycle. Old accepted evidence remains
	// immutable history while the active claim owns the replacement capture.
	result, err := s.Start(context.Background(), changed, StartOptions{Run: "run", Cycle: "another-cycle"})
	if err != nil || result["action"] != "invoke" {
		t.Fatal(result, err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal("legitimate active replacement rejected", err)
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	delete(entry, "claim")
	if err = storage.Write(s.Manifest(), m); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.Manifest())
	if _, err = s.Start(context.Background(), changed, StartOptions{Run: "run", Cycle: "another-cycle"}); err == nil {
		t.Fatal("lost claim hid unfinished replacement attempt")
	}
	after, _ := os.ReadFile(s.Manifest())
	if string(before) != string(after) {
		t.Fatal("missing claim reset history")
	}
}

func TestFailedCompletionArtifactAndAuthorityRemainValidated(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing authority", "foreign authority", "corrupt authority", "unsupported artifact", "changed round", "changed original"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			s, c := pendingCompletion(t)
			state, err := s.BeginCompletion(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			round := value.String(state["round"])
			raw := []byte(`{"complete":true,"checklist":[]}`)
			receipt := completionNativeFixture(t, s, c, round, raw)
			authorityPath := filepath.Join(filepath.Dir(s.Root), "native-results", value.String(receipt["taskId"])+".json")
			if damage == "missing authority" {
				if err = os.Remove(authorityPath); err != nil {
					t.Fatal(err)
				}
			}
			if damage == "foreign authority" || damage == "corrupt authority" {
				a, _ := storage.Read(authorityPath)
				if damage == "foreign authority" {
					a["assignment"] = "foreign"
				} else {
					value.Obj(value.Obj(a["result"])["cost"])["taskId"] = "foreign"
					value.Obj(receipt["cost"])["taskId"] = "foreign"
				}
				if err = storage.Write(authorityPath, a); err != nil {
					t.Fatal(err)
				}
			}
			err = s.FailCompletion(context.Background(), c, round, raw, receipt)
			if damage == "missing authority" || damage == "foreign authority" || damage == "corrupt authority" {
				if err == nil {
					t.Fatal("unproven terminal response granted another check")
				}
				state, err = s.Completion(c.Key)
				if err != nil || state["outcome"] != "running" || len(value.List(state["checks"])) != 0 {
					t.Fatal(state, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			m, _ := s.Read()
			entry := value.Obj(value.Obj(m["entries"])[c.Key])
			checks := value.List(value.Obj(entry["go_completion"])["checks"])
			ref := value.Obj(checks[0])
			artifact, _ := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
			switch damage {
			case "unsupported artifact":
				artifact["schema"] = 99
			case "changed round":
				artifact["round"] = ID()
			case "changed original":
				artifact["original"] = "e30="
				artifact["original_sha256"] = value.Hash([]byte(`{}`))
			}
			hash := value.MustDigest(artifact)
			if err = storage.Write(filepath.Join(s.Root, "results", hash+".json"), artifact); err != nil {
				t.Fatal(err)
			}
			checks[0] = value.Map{"file": hash + ".json", "hash": hash}
			if err = storage.Write(s.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Read(); err == nil {
				t.Fatal("damaged failed artifact accepted on reuse")
			}
		})
	}
}

func TestRefreshClaimRecoveryPrecedesPendingCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, spec, _ := testStore(t)
	capture := func(version string) Capture {
		t.Helper()
		raw, err := value.Canonical(value.Map{"request": value.Map{"inputs": value.Map{"revision": version}}, "source_files": value.Map{}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(s.Root, "inputs", value.Hash(raw)+".json")
		if err := storage.Atomic(path, raw); err != nil {
			t.Fatal(err)
		}
		spec["inputs"] = value.Map{"assignment": path}
		spec["go_checklist"] = CompletionChecklist()
		c, err := CaptureSpec(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	first := capture("original")
	start, err := s.Start(ctx, first, StartOptions{Run: "run", Cycle: "cycle"})
	if err != nil {
		t.Fatal(err)
	}
	report := value.Map{"complete": true, "findings": []any{}}
	raw, _ := value.Canonical(report)
	if done, err := s.Finish(ctx, first, value.String(value.Obj(start["claim"])["id"]), raw, report, "complete"); err != nil || done["status"] != "acceptance_pending" {
		t.Fatal(done, err)
	}
	next := capture("changed")
	options := StartOptions{Run: "run", Cycle: "refresh", Refresh: true}
	start, err = s.Start(ctx, next, options)
	if err != nil || start["action"] != "invoke" {
		t.Fatal(start, err)
	}
	options.Refresh = false
	if pending, err := s.Start(ctx, next, options); err != nil || pending["action"] != "recover_required" {
		t.Fatal(pending, err)
	}
	options.Recover = value.String(value.Obj(start["claim"])["id"])
	if recovered, err := s.Start(ctx, next, options); err != nil || recovered["action"] != "invoke" {
		t.Fatal(recovered, err)
	}
}
