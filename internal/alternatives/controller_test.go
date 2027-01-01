package alternatives

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestManagedAssessedStages(t *testing.T) {
	t.Parallel()
	managedStages(t, false, "", "aligned")
}
func TestPendingAssessedChoice(t *testing.T) {
	t.Parallel()
	managedStages(t, true, "", "aligned")
}
func TestManagedWholeProblem(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{reviewOwner, fixOwner} {
		t.Run(owner, func(t *testing.T) { t.Parallel(); managedStages(t, false, owner, "legacy") })
	}
}
func TestAssessedRejectionAdmission(t *testing.T) {
	t.Parallel()
	managedStages(t, false, "", "rejected")
}
func TestRetainedAlternativeCompletion(t *testing.T) {
	t.Parallel()
	managedStages(t, false, "", "historical")
}
func TestNextActionsDesignContext(t *testing.T) {
	t.Parallel()
	managedStages(t, false, "", "next-actions")
}
func TestReviewImpactAdmission(t *testing.T) {
	t.Parallel()
	managedStages(t, false, reviewOwner, "impact")
}

func managedStages(t *testing.T, manual bool, legacyOwner, scenario string) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	ctx := tasks.WithAssessedController(tasks.WithTaskPolicy(t.Context(), config.Loader{Locations: loc}, dir), Controller{})
	run := func(args ...string) string {
		t.Helper()
		out, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "base")
	pin := run("rev-parse", "HEAD")
	file := filepath.Join(dir, "rules")
	if err := os.WriteFile(file, []byte("review rules"), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *tasks.Store {
		t.Helper()
		s, err := tasks.New(loc, "github.com/owner/repo", "https://github.com/owner/repo/pull/7", dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	next := func(stage string) value.Map {
		t.Helper()
		plan, err := AssessedPlan(ctx, s, reviewOwner)
		if err != nil || plan["stage"] != stage {
			t.Fatal(plan, err)
		}
		item := value.Obj(plan["next_task"])
		definition := value.Obj(item["definition"])
		definition["resources"], definition["instructions"], definition["inputs"], definition["options"] = value.Map{"rules": file}, value.Map{}, value.Merge(value.Map{}, value.Obj(definition["inputs"])), value.Map{}
		definition["git"] = value.Map{"checkout": dir, "base": pin, "target": pin, "head": pin}
		definition["governing_inputs_complete"] = true
		definition["native_review"] = value.Map{"schema": 2, "skill_version": "1", "required": true, "passes": []any{}}
		return item
	}
	cycle := "first"
	var auth, selectionItem value.Map
	prepare := func(item value.Map) (value.Map, error) {
		request := value.Map{"tasks": []any{item}, "run": "review", "cycle": cycle}
		if auth != nil && item["key"] == nil {
			request["reassessment"] = auth
		}
		response, err := s.PrepareTasks(ctx, request)
		if err != nil {
			return nil, err
		}
		return value.Obj(value.List(response["tasks"])[0]), nil
	}
	finish := func(item, report value.Map) {
		t.Helper()
		row, err := prepare(item)
		if err != nil || row["action"] != "invoke" {
			t.Fatal(row, err)
		}
		if report["mode"] != nil {
			handoff := value.Obj(row["alternatives_scores"])
			scores := value.List(handoff["scores"])
			if len(scores) != 2 || value.Obj(scores[0])["total"] != 90.0 || len(value.Obj(scores[0])) != 4 || handoff["weights"] == nil {
				t.Fatal("missing scores", handoff)
			}
			if legacyOwner != "" && handoff["profile"] != "quality" || legacyOwner == "" && handoff["can_prompt"] != true {
				t.Fatal(handoff)
			}
		} else if row["alternatives_scores"] != nil {
			t.Fatal("scores outside selection")
		}
		if value.Obj(row["assignment"])["alternatives_scores"] != nil {
			t.Fatal("persisted score projection")
		}
		c, err := tasks.CaptureSpec(ctx, value.Obj(row["assignment"]))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Start(ctx, c, tasks.StartOptions{}); err == nil {
			t.Fatal("unmanaged start bypassed controller")
		}
		replay, err := prepare(value.Map{"key": c.Key})
		if err != nil || replay["action"] != "recover_required" || replay["alternatives_scores"] != nil {
			t.Fatal(replay, err)
		}
		if legacyOwner == "" && item["stage"] == "alignment" {
			inputs := value.Obj(c.Components["inputs"])
			for _, name := range []string{"assessed_selection_api", "assessed_selection_api_comparison", "assessed_inventory", "assessed_assessment", "assessed_interactions"} {
				if inputs[name] == nil {
					t.Fatal("missing " + name)
				}
			}
		}
		claim := value.Obj(row["claim"])
		id := value.String(claim["id"])
		proof, err := tasks.NativeBinding(c.Components, claim)
		if err != nil {
			t.Fatal(err)
		}
		original := []byte("stage " + value.String(item["stage"]))
		proof["availability"], proof["inventory_complete"], proof["passes"] = "available", true, []any{}
		proof["invocation"] = value.Map{"handle": id, "state": "completed", "output_sha256": value.Hash(original), "receipt": "terminal"}
		raw, err := value.Canonical(proof)
		if err != nil {
			t.Fatal(err)
		}
		bad := value.Map{"complete": true, "evidence": []any{"missing"}}
		if _, err = s.FinishNative(ctx, c, id, original, bad, "complete", raw); err == nil {
			t.Fatal("invalid stage accepted")
		}
		if report["mode"] == "manual" {
			wrong := value.Merge(report, value.Map{"choice": "pr"})
			wrong["rejection_reasons"] = value.Map{"smallest": "other"}
			if _, err = s.FinishNative(ctx, c, id, original, wrong, "complete", raw); err == nil {
				t.Fatal("worker overrode explicit choice")
			}
		}
		checks := []any{}
		for _, raw := range value.List(c.TaskContract["items"]) {
			checks = append(checks, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"tree"}})
		}
		if scenario == "historical" {
			done, err := s.FinishNative(ctx, c, id, original, report, "complete", raw)
			if err != nil || done["action"] != "recheck" {
				t.Fatal(done, err)
			}
			before, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			s = open()
			if _, err := s.SavedTaskSpec(ctx, c.Key); err == nil {
				t.Fatal("live task lost required resource")
			}
			keyOnly := value.Map{"key": c.Key}
			recheck, err := prepare(keyOnly)
			if err != nil || recheck["action"] != "recheck" || recheck["current_coverage"] != false || value.Obj(recheck["assignment"])["historical_completion_only"] != true {
				t.Fatal(recheck, err)
			}
			if _, err := s.PrepareTasks(ctx, value.Map{"tasks": []any{keyOnly}, "retry": true}); err == nil {
				t.Fatal("historical retry accepted")
			}
			answer := value.Map{"complete": true, "checklist": checks}
			if _, _, err := s.FinishHistorical(ctx, c.Key, "other", value.String(recheck["round"]), []byte("follow-up"), answer); err == nil {
				t.Fatal("claim changed")
			}
			result, handled, err := s.FinishHistorical(ctx, c.Key, id, value.String(recheck["round"]), []byte("follow-up"), answer)
			if err != nil || !handled || result["action"] != "complete" || result["current_coverage"] != false {
				t.Fatal(result, err)
			}
			reused, err := prepare(keyOnly)
			if err != nil || reused["action"] != "reuse" || reused["current_alignment_required"] != true {
				t.Fatal(reused, err)
			}
			after, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"result", "attempts", "components", "managed"} {
				if !value.Equal(value.Obj(value.Obj(before["entries"])[c.Key])[name], value.Obj(value.Obj(after["entries"])[c.Key])[name]) {
					t.Fatal("changed", name)
				}
			}
			return
		}
		report["checklist"] = checks
		done, err := s.FinishNative(ctx, c, id, original, report, "complete", raw)
		if err != nil || done["checklist_complete"] != true {
			t.Fatal(done, err)
		}
		s = open()
	}
	nextOrdinary := value.Map{"kind": "skill", "selection": "tasks", "index": 0, "definition": value.Map{"skill_identity": "dk-workflows:dk-pr-feedback-read", "resources": value.Map{"rules": file}, "assigned_instructions": "read feedback", "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "git": value.Map{"checkout": dir, "base": pin, "target": pin, "head": pin}, "governing_inputs_complete": true}}
	ordinary := func(owner string) value.Map {
		item := value.Clone(nextOrdinary).(value.Map)
		item["skill"] = owner
		return item
	}
	if _, err := prepare(ordinary(reviewOwner)); err == nil {
		t.Fatal("ordinary work bypassed purpose")
	}
	admitRevision := func(last string) {
		t.Helper()
		pr := value.String(s.Subject["pr"])
		live := pin
		state := "CHANGES_REQUESTED"
		j := publication.Journal{Root: t.TempDir(), ReviewAPI: rejectionReader(func(path string) (any, error) {
			switch path {
			case "repos/owner/repo/pulls/7":
				return value.Map{"number": 7, "html_url": pr, "user": value.Map{"id": 9}, "head": value.Map{"sha": live}, "base": value.Map{"sha": pin, "ref": "main", "repo": value.Map{"full_name": "owner/repo"}}}, nil
			case "repos/owner/repo/git/ref/heads/main":
				return value.Map{"object": value.Map{"sha": pin}}, nil
			case "repos/owner/repo/pulls/7/reviews?per_page=100&page=1":
				return []any{value.Map{"id": 42, "commit_id": pin, "body": "revise API", "state": state, "html_url": pr + "#pullrequestreview-42", "user": value.Map{"id": 7, "login": "bot"}}}, nil
			case "repos/owner/repo/pulls/7/reviews/42/comments?per_page=100&page=1":
				return []any{}, nil
			}
			return nil, fmt.Errorf("unexpected %s", path)
		})}
		ctx = tasks.WithAssessedController(ctx, Controller{ReviewJournal: func(*tasks.Store) (publication.Journal, error) { return j, nil }})
		prepared, err := j.Prepare(ctx, "post-review", pr, value.Map{}, value.Map{"kind": "post-review", "event": "REQUEST_CHANGES", "pr": pr, "head": pin, "actor": "bot", "actor_id": 7, "body": "revise API"})
		if err != nil {
			t.Fatal(err)
		}
		path := value.String(prepared["operation"])
		op, err := j.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		op["status"] = "verified"
		op["intent"] = value.Map{"operation_id": op["operation_id"], "request_hash": op["request_hash"]}
		op["receipt"] = value.Map{"id": 42, "url": pr + "#pullrequestreview-42", "head": pin, "comments": []any{}}
		if err := storage.Write(path, op); err != nil {
			t.Fatal(err)
		}
		if legacyOwner == reviewOwner {
			legacy, err := LegacyPlan(ctx, s, reviewOwner)
			if err != nil {
				t.Fatal(err)
			}
			refs := value.Merge(value.Obj(legacy["references"]), value.Map{"review_operation": path})
			settings, err := (config.Loader{Locations: loc}).Effective(reviewOwner, "github.com/owner/repo", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			value.Obj(settings.Options["permissions"])["post_review"] = true
			gate, err := IncomingGate(ctx, s, settings.Options, refs, false, j, j.ReviewAPI)
			if err != nil || gate["outcome"] != "alternatives_rejected" || gate["ordinary_review_complete"] != false {
				t.Fatal(gate, err)
			}
		}
		item := ordinary(reviewOwner)
		d := value.Obj(item["definition"])
		if legacyOwner == reviewOwner {
			value.Obj(d["options"])["alternatives_evidence"] = value.Map{"review_operation": path}
		} else {
			value.Obj(d["options"])["alternatives_review_operation"] = path
		}
		value.Obj(d["git"])["head"] = live
		if _, err := prepare(item); err == nil || !strings.Contains(err.Error(), "alternatives_rejected") {
			t.Fatal("same head", err)
		}
		run("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "revision")
		live = run("rev-parse", "HEAD")
		if _, err := prepare(item); err == nil || !strings.Contains(err.Error(), "current PR head") {
			t.Fatal("stale pin", err)
		}
		value.Obj(d["git"])["head"] = live
		row, err := prepare(item)
		if err != nil {
			t.Fatal(err)
		}
		inputs := value.Obj(value.Obj(row["assignment"])["inputs"])
		if inputs["alternatives_review_operation"] != path || !value.Text(inputs["alternatives_governing_"+last]) {
			t.Fatal(inputs)
		}
		if replay, err := prepare(value.Map{"key": row["key"]}); err != nil || replay["action"] != "recover_required" {
			t.Fatal("review recovery", err, replay)
		}
		state = "DISMISSED"
		if _, err := prepare(value.Map{"key": row["key"]}); err == nil {
			t.Fatal("dismissed rejection admitted")
		}
	}
	if legacyOwner != "" {
		template := value.Obj(next("assessment")["definition"])
		template["skill_identity"] = "dk-workflows:dk-alternatives-review"
		initial := filepath.Join(dir, "original-pr")
		if err := storage.Write(initial, value.Map{"headRefOid": pin, "body": "original"}); err != nil {
			t.Fatal(err)
		}
		value.Obj(template["inputs"])["alternatives_current_pr"] = initial
		start := value.Map{"skill": legacyOwner, "kind": "alternatives", "stage": "assessment", "definition": template}
		if scenario == "impact" {
			finish(start, value.Map{"complete": true, "required": false, "reason": "no change", "evidence": []any{"tree"}})
			plan, err := LegacyPlan(ctx, s, reviewOwner)
			if err != nil {
				t.Fatal(err)
			}
			refs := value.Obj(plan["references"])
			template["skill_identity"] = reviewOwner
			finish(value.Map{"skill": reviewOwner, "kind": "alternatives", "stage": "impact", "dependencies": refs, "definition": template}, value.Map{"complete": true, "impact": "nonmaterial", "reason": "no design change", "evidence": []any{"tree"}})
			snapshot, err := s.LegacyAlternativeStages(reviewOwner)
			if err != nil {
				t.Fatal(err)
			}
			refs["impact"] = value.Obj(value.Obj(snapshot["stages"])["impact"])["key"]
			body := "original"
			api := rejectionReader(func(path string) (any, error) {
				switch path {
				case "repos/owner/repo/pulls/7":
					return value.Map{"number": 7, "html_url": s.Subject["pr"], "body": body, "user": value.Map{"id": 9}, "head": value.Map{"sha": pin}, "base": value.Map{"sha": pin, "ref": "main", "repo": value.Map{"full_name": "owner/repo"}}}, nil
				case "repos/owner/repo/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": pin}}, nil
				}
				return nil, fmt.Errorf("unexpected %s", path)
			})
			ctx = tasks.WithAssessedController(ctx, Controller{ReviewJournal: func(*tasks.Store) (publication.Journal, error) { return publication.Journal{ReviewAPI: api}, nil }})
			item := ordinary(reviewOwner)
			d := value.Obj(item["definition"])
			value.Obj(d["options"])["alternatives_evidence"] = refs
			for _, name := range []string{"base", "target", "head"} {
				value.Obj(d["git"])[name] = "HEAD"
				if _, err := prepare(item); err == nil || !strings.Contains(err.Error(), "differs from impact") {
					t.Fatal(name, err)
				}
				value.Obj(d["git"])[name] = pin
			}
			row, err := prepare(item)
			if err != nil {
				t.Fatal(err)
			}
			inputs := value.Obj(value.Obj(row["assignment"])["inputs"])
			if !value.Text(inputs["alternatives_impact"]) || !value.Text(inputs["alternatives_applicability"]) {
				t.Fatal(inputs)
			}
			body = "updated"
			if _, err := prepare(value.Map{"key": row["key"]}); err == nil {
				t.Fatal("impact reused after PR body changed")
			}
			return
		}
		finish(start, value.Map{"complete": true, "required": true, "reason": "compare API", "evidence": []any{"tree"}})
		run("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "later")
		value.Obj(template["git"])["head"] = "HEAD"
		value.Obj(template["inputs"])["alternatives_current_pr"] = filepath.Join(dir, "missing-replacement")
		perform := func(stage string, report value.Map) {
			t.Helper()
			plan, err := LegacyPlan(ctx, s, legacyOwner)
			if err != nil || plan["stage"] != stage || plan["outcome"] != "review_required" {
				t.Fatal(plan, err)
			}
			item := value.Obj(plan["next_task"])
			item["definition"] = template
			if stage != "comparison" {
				template["skill_identity"] = legacyOwner
			}
			report["complete"], report["evidence"], report["reason"] = true, []any{"tree"}, "design constraints"
			if stage == "selection" {
				selectionItem = value.Clone(item).(value.Map)
			}
			finish(item, report)
		}
		perform("comparison", legacyComparison())
		perform("selection", value.Map{"mode": "auto", "confident": true, "sensitivity": "stable", "choice": "pr", "rejection_reasons": value.Map{"smallest": "quality"}})
		metadata := filepath.Join(dir, "metadata")
		metadataHead := run("rev-parse", "HEAD")
		if err := storage.Write(metadata, value.Map{"body": "body", "headRefOid": metadataHead}); err != nil {
			t.Fatal(err)
		}
		value.Obj(template["inputs"])["alternatives_current_pr"] = metadata
		perform("alignment", value.Map{"alignment": "mismatch", "required_changes": "revise API"})
		expected := "planned"
		if legacyOwner == reviewOwner {
			perform("verification", value.Map{"disposition": "confirmed", "required_changes": "revise API"})
			expected = "mismatch_verified"
		}
		plan, err := LegacyPlan(ctx, s, legacyOwner)
		if err != nil || plan["outcome"] != expected || plan["required_changes"] != "revise API" {
			t.Fatal(plan, err)
		}
		if legacyOwner == reviewOwner {
			refs := value.Obj(plan["references"])
			draft, err := DraftDecision(ctx, s, config.Loader{Locations: loc}, "", value.Map{"comparison": refs["comparison"], "selection": refs["selection"], "body": "Summary"}, nil)
			if err != nil || !strings.Contains(value.String(draft["body"]), "## Decisions\n\n### Alternatives decisions") {
				t.Fatal(draft, err)
			}
			admitRevision("3")
		}
		if legacyOwner == fixOwner {
			settings, err := (config.Loader{Locations: loc}).Effective(fixOwner, "github.com/owner/repo", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			policy := value.Obj(settings.Options["alternatives"])
			ok, err := CheckedLegacyPlan(ctx, s, fixOwner, policy)
			if err != nil || ok["selected_approach"] != "pr" || ok["initial_alignment"] != "mismatch" || ok["release_reviewers"] != true {
				t.Fatal(ok, err)
			}
			for stage, patch := range map[string]value.Map{
				"assessment": {"review_skill": "other:review"},
				"comparison": {"scoring": value.Map{"profile": "custom", "custom_prompt": "new scoring"}},
				"selection":  {"auto_pick": value.Map{"prompt": "new choice"}},
			} {
				blocked, err := CheckedLegacyPlan(ctx, s, fixOwner, value.Merge(policy, patch))
				if err != nil || blocked["outcome"] != "reassessment_required" || blocked["release_reviewers"] != false || blocked["stage"] != stage {
					t.Fatal(stage, blocked, err)
				}
			}
			cycle = "second"
			selectionItem["options"] = value.Map{"alternatives": value.Map{"auto_pick": value.Map{"prompt": "reconsider confidence"}}}
			if _, err := prepare(selectionItem); err == nil {
				t.Fatal("unauthorized replacement")
			}
			source := filepath.Join(dir, "request.json")
			artifact := value.Map{"origin": "user", "skill": "dk-workflows:dk-pr-review-alternatives", "id": "change", "source": "chat:1", "instruction": "Reassess selection"}
			if err := storage.Write(source, artifact); err != nil {
				t.Fatal(err)
			}
			auth = value.Map{"request_id": "change", "source": source, "authorization": "different"}
			if _, err := prepare(selectionItem); err == nil {
				t.Fatal("wrong user authorization")
			}
			auth["authorization"] = artifact["instruction"]
			finish(selectionItem, value.Map{"complete": true, "reason": "checked again", "evidence": []any{"tree"}, "mode": "auto", "confident": true, "sensitivity": "stable", "choice": "pr", "rejection_reasons": value.Map{"smallest": "quality"}})
			replay, err := prepare(selectionItem)
			if err != nil || replay["action"] != "reuse" || replay["alternatives_scores"] != nil {
				t.Fatal("reassessment replay", err, replay["action"])
			}
			key := value.String(replay["key"])
			if _, err := s.SavedTaskSpec(ctx, key); err != nil {
				t.Fatal(err)
			}
			if history, err := s.AlternativeHistory(key, fixOwner); err != nil || history["problem"] != nil {
				t.Fatal(err, history["problem"])
			}
			if err := storage.Write(source, value.Merge(artifact, value.Map{"source": "changed"})); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SavedTaskSpec(ctx, key); err == nil {
				t.Fatal("changed authorization source accepted")
			}
			if _, err := s.AlternativeHistory(key, fixOwner); err == nil {
				t.Fatal("changed authorization reused as historical proof")
			}

		}
		return
	}
	assessment := next("assessment")
	wrong := value.Clone(assessment).(value.Map)
	wrong["stage"] = "inventory"
	if _, err := prepare(wrong); err == nil {
		t.Fatal("skipped purpose")
	}
	finish(assessment, featureAssessment())
	if scenario == "historical" {
		return
	}
	inventory := next("inventory")
	decision := value.Map{"id": "api", "origin": "introduced", "scope": "API", "decision": "retain interface", "questionable": true, "reason": "check compatibility", "evidence": []any{"diff"}, "rubric": "api"}
	finish(inventory, value.Map{"complete": true, "coverage": "all", "decisions": []any{decision}, "evidence": []any{"tree"}})
	comparison := legacyComparison()
	comparison["rubric"], comparison["target_revision"], comparison["complete"], comparison["evidence"] = "api", pin, true, []any{"tree"}
	delete(comparison, "anchors")
	for i, raw := range value.List(comparison["solutions"]) {
		solution := value.Obj(raw)
		solution["ratings"], solution["rating_evidence"] = value.Map{"quality": 90 - 30*i}, value.Map{"quality": "diff"}
	}
	if scenario == "next-actions" {
		input := value.Map{"run": "review", "cycle": "first", "skill": reviewOwner, "options": value.Map{"tasks": []any{}, "finalizers": []any{}}}
		before, err := os.ReadFile(s.Manifest())
		if err != nil {
			t.Fatal(err)
		}
		view, err := s.NextActions(ctx, input, nil, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		gate := value.Obj(view["alternatives"])
		task := value.Obj(gate["next_task"])
		if gate["outcome"] != "review_required" || gate["stage"] != "comparison" || task["decision"] != "api" || task["definition"] != nil || gate["release_reviewers"] != false || view["selected_complete"] != false || view["readiness_established"] != false || view["next_after"] != 1 || view["total"] != 2 {
			t.Fatal(view)
		}
		for i, label := range []string{"assessment", "inventory"} {
			page, err := s.NextActions(ctx, input, nil, i, 1)
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.List(page["items"])[0])
			if row["label"] != label || !value.Text(row["key"]) || row["action"] != "consume_result" || row["design_context"] != true {
				t.Fatal(row)
			}
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || string(before) != string(after) {
			t.Fatal("inspection changed manifest", err)
		}
		return
	}
	finish(next("comparison"), comparison)
	if manual {
		item := next("selection")
		item["alternatives_options"] = value.Map{"selection": value.Map{"mode": "manual"}}
		finish(item, value.Map{"mode": "auto", "complete": true, "choice": nil, "evidence": []any{"diff"}})
		plan, err := AssessedPlan(ctx, s, reviewOwner)
		if err != nil || plan["outcome"] != "choice_pending" || plan["can_prompt"] != true || len(value.List(plan["scores"])) != 2 || value.Obj(value.List(plan["scores"])[0])["total"] != 90.0 {
			t.Fatal(plan, err)
		}
		pending := value.Obj(plan["next_task"])

		source := filepath.Join(dir, "choice")
		if err := os.WriteFile(source, []byte("Choose smallest for API"), 0600); err != nil {
			t.Fatal(err)
		}
		answer := value.Map{"choice": "smallest", "path": source, "comparison_sha256": "old"}
		request := value.Map{"key": pending["key"], "user_choice": answer}
		if _, err := prepare(request); err == nil {
			t.Fatal("stale choice accepted")
		}
		answer["comparison_sha256"] = pending["comparison_sha256"]
		answer["choice"] = "unknown"
		if _, err := prepare(request); err == nil {
			t.Fatal("unknown option accepted")
		}
		answer["choice"] = "smallest"
		if _, err := prepare(request); err == nil {
			t.Fatal("answer bypassed cycle accounting")
		}
		cycle = "answer"
		finish(request, value.Map{"mode": "manual", "complete": true, "choice": "smallest", "user_source": source, "evidence": []any{source}, "reason": "requested", "rejection_reasons": value.Map{"pr": "user selected smaller implementation"}})
		if _, err := prepare(request); err == nil {
			t.Fatal("replaced settled choice")
		}
	} else {
		finish(next("selection"), value.Map{"mode": "auto", "complete": true, "evidence": []any{"diff"}, "confident": true, "sensitivity": "stable", "choice": "pr", "reason": "quality", "rejection_reasons": value.Map{"smallest": "worse"}})
	}
	finish(next("interactions"), value.Map{"complete": true, "reason": "no conflict", "compatible": true, "evidence": []any{"tree"}})
	alignment := next("alignment")
	if _, err := prepare(alignment); err == nil {
		t.Fatal("missing PR metadata")
	}
	metadata := filepath.Join(dir, "pr.json")
	if err := storage.Write(metadata, value.Map{"body": "body", "headRefOid": pin}); err != nil {
		t.Fatal(err)
	}
	value.Obj(value.Obj(alignment["definition"])["inputs"])["alternatives_current_pr"] = metadata
	if scenario == "rejected" {
		finish(alignment, value.Map{"complete": true, "alignment": "mismatch", "reason": "API", "required_changes": "revise API", "evidence": []any{"tree"}})
		finish(next("verification"), value.Map{"complete": true, "disposition": "confirmed", "reason": "API", "required_changes": "revise API", "evidence": []any{"tree"}})
		admitRevision("6")
		return
	}
	finish(alignment, value.Map{"complete": true, "reason": "same design", "alignment": "aligned", "evidence": []any{"tree"}})
	plan, err := AssessedPlan(ctx, s, reviewOwner)
	if err != nil || plan["outcome"] != "planned" || plan["current_alignment_required"] != true {
		t.Fatal(plan, err)
	}

	var governed tasks.Capture
	var claimID string
	for _, owner := range []string{reviewOwner, fixOwner} {
		row, err := prepare(ordinary(owner))
		if err != nil {
			t.Fatal(err)
		}
		spec := value.Obj(row["assignment"])
		inputs := value.Obj(spec["inputs"])
		prefix := "alternatives_governing_"
		if owner == fixOwner {
			prefix = "alternatives_fix_governing_"
		}
		if !value.Text(inputs[prefix+"5"]) || value.Obj(spec["git"])["head"] != pin {
			t.Fatal(inputs)
		}
		governed, err = tasks.CaptureSpec(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		claimID = value.String(value.Obj(row["claim"])["id"])
	}
	direct := filepath.Join(dir, "request.json")
	artifact := value.Map{"skill": "dk-workflows:dk-pr-review-alternatives", "origin": "worker", "id": "request-one", "source": "message-1", "instruction": "Review the design again"}
	write := func(path string) {
		t.Helper()
		if err := storage.Write(path, artifact); err != nil {
			t.Fatal(err)
		}
	}
	write(direct)
	if _, err := RequestedPlan(ctx, s, reviewOwner, direct); err == nil {
		t.Fatal("worker started a new comparison")
	}
	artifact["origin"] = "user"
	write(direct)
	requested := func(path, stage string) value.Map {
		t.Helper()
		r, err := RequestedPlan(ctx, s, reviewOwner, path)
		if err != nil || r["stage"] != stage || r["outcome"] != "review_required" {
			t.Fatal(r, err)
		}
		return value.Obj(r["next_task"])
	}
	if manual {
		artifact["scope"] = "inventory"
		artifact["instruction"] = "Add a storage decision"
		write(direct)
		cycle = "scope"
		additional := value.Merge(decision, value.Map{"id": "storage", "decision": "retain storage"})
		finish(requested(direct, "inventory"), value.Map{"complete": true, "coverage": "expanded", "decisions": []any{decision, additional}, "evidence": []any{"tree"}})
		stage := next("comparison")
		if stage["decision"] != "storage" {
			t.Fatal(stage)
		}
		finish(stage, comparison)
		finish(next("selection"), value.Map{"mode": "auto", "complete": true, "evidence": []any{"diff"}, "confident": true, "sensitivity": "stable", "choice": "pr", "reason": "quality", "rejection_reasons": value.Map{"smallest": "worse"}})
		finish(requested(direct, "interactions"), value.Map{"complete": true, "reason": "no conflict", "compatible": true, "evidence": []any{"tree"}})
		finish(requested(direct, "alignment"), value.Map{"complete": true, "reason": "same design", "alignment": "aligned", "evidence": []any{"tree"}})
		refreshed, err := AssessedPlan(ctx, s, reviewOwner)
		if err != nil || refreshed["outcome"] != "planned" || len(value.List(refreshed["governing_evidence"])) != 8 {
			t.Fatal(refreshed, err)
		}
		for _, mode := range []string{"current", "head", "body", "disabled"} {
			api := rejectionReader(func(path string) (any, error) {
				if mode == "disabled" {
					t.Fatal("disabled plan read PR")
				}
				if strings.Contains(path, "/git/ref/") {
					return value.Map{"object": value.Map{"sha": pin}}, nil
				}
				head, body := pin, "body"
				if mode == "head" {
					head = strings.Repeat("b", 40)
				}
				if mode == "body" {
					body = "new body"
				}
				return value.Map{"number": 7, "html_url": s.Subject["pr"], "body": body, "user": value.Map{"id": 9}, "head": value.Map{"sha": head}, "base": value.Map{"sha": pin, "ref": "main", "repo": value.Map{"full_name": "owner/repo"}}}, nil
			})
			options := value.Map{"alternatives": value.Map{"enabled": mode != "disabled"}}
			got, err := CheckedAssessedPlan(ctx, s, reviewOwner, direct, options, false, api)
			want := map[string]string{"current": "planned", "head": "alignment_blocked", "body": "alignment_blocked", "disabled": "disabled"}[mode]
			if err != nil || got["outcome"] != want || got["release_reviewers"] != (mode == "disabled" || mode == "current") {
				t.Fatal(mode, got, err)
			}
		}
		m, err := s.Read()
		if err != nil {
			t.Fatal(err)
		}
		for label, want := range map[string]int{"comparison:api": 1, "selection:api": 2} {
			key := value.String(value.Obj(plan["references"])[label])
			if len(value.List(value.Obj(value.Obj(m["entries"])[key])["attempts"])) != want {
				t.Fatal("repeated unchanged sibling", label)
			}
		}
		changed := filepath.Join(dir, "changed.json")
		artifact["id"] = "changed"
		write(changed)
		cycle = "scope-change"
		update := value.Merge(decision, value.Map{"reason": "new requirements"})
		finish(requested(changed, "inventory"), value.Map{"complete": true, "coverage": "revised", "decisions": []any{update, additional}, "evidence": []any{"tree"}})
		if requested(changed, "comparison")["decision"] != "api" {
			t.Fatal("reused changed scope")
		}
		return
	}
	cycle = "reconsider"
	revised := requested(direct, "inventory")
	finish(revised, value.Map{"complete": true, "coverage": "all", "decisions": []any{decision}, "evidence": []any{"tree"}})
	if _, err := s.Finish(ctx, governed, claimID, []byte("obsolete"), value.Map{"complete": true}, "complete"); err == nil {
		t.Fatal("accepted stale governing plan")
	}
	again, err := AssessedPlan(ctx, s, reviewOwner)
	if err != nil || again["stage"] != "comparison" {
		t.Fatal(again, err)
	}
	follow := requested(direct, "comparison")
	finish(follow, comparison)
	requested(direct, "selection")
	artifact["instruction"] = "changed"
	write(direct)
	if _, err := RequestedPlan(ctx, s, reviewOwner, direct); err == nil {
		t.Fatal("mutated request accepted")
	}
	artifact["instruction"] = "Review the design again"
	write(direct)
	second := filepath.Join(dir, "second.json")
	write(second)
	if _, err := RequestedPlan(ctx, s, reviewOwner, second); err == nil {
		t.Fatal("duplicate request ID accepted")
	}
	artifact["id"] = "request-two"
	write(second)
	cycle = "new-request"
	finish(requested(second, "inventory"), value.Map{"complete": true, "coverage": "all", "decisions": []any{}, "evidence": []any{"tree"}})
	if _, err := RequestedPlan(ctx, s, reviewOwner, direct); err == nil {
		t.Fatal("superseded request replayed")
	}
	requested(second, "interactions")
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	key := value.String(value.Obj(plan["references"])["assessment"])
	if len(value.List(value.Obj(value.Obj(m["entries"])[key])["attempts"])) != 1 {
		t.Fatal("purpose assessment repeated")
	}
}
