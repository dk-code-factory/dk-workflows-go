"""Offline tests for the operator driver."""

import base64
import hashlib
import io
import json
from pathlib import Path
import signal
import subprocess
import tempfile
import shutil
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, call, patch
import zipfile

from run import (BASE_VALIDATION, CI_COMPARISON_ADMISSIONS, CI_PREVIOUS_LITERAL_ADMISSIONS, CI_STRUCTURED_DIAGNOSIS_ADMISSIONS,
                 CI_WATCH_SOURCES, CI_WATCH_TESTS,
                 Exercise, FIXTURE_FILES, FIXTURE_JOB, FIXTURE_WORKFLOW, FixtureError, FixtureRPCError, OPERATION,
                 SOURCE_FIXTURE_FILES, STRUCTURED_ASSESSMENT, admit, digest, private_object, proof_hash, read, save, verify_development, verify_document_retry,
                 verify_fixture_checkout, verify_fixture_tree, verify_missing_source, verify_restricted, verify_source_change)


def source_completion(slot, serial, *, reused=False, document=None):
    task_id = f"{serial:032x}"
    digest = f"{serial:064x}"
    receipt = {"assignment": slot, "provider": "codex", "status": "completed", "sha256": digest}
    task = {"id": slot, "complete": True, "evidence": task_id, "reused": reused,
            "native_evidence": {"assignment": slot, "task_id": task_id, "file": f"{task_id}.json", "hash": digest}}
    if document:
        task["integration_evidence"] = [{"role": "reviewer", "proof": {
            "requirement": {"provider": "documentation"}, "documentation_proof": document}}]
    return task, {task_id: receipt}


class FixtureTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        path = Path(tmp.name)
        self.config = {"version": 1, "fixture_revision": "a" * 40, "github_actor": 123, "base": "main",
                       "repository": "github.com/example/fixture", "models": {"codex": "gpt-fixture"}}
        self.args = SimpleNamespace(config=path / "config.json", root=path / "isolated", runtime=path,
            binary=path / "binary", provider="codex", scenario="restricted", timeout=60,
            authorize="codex:restricted:github.com/example/fixture", continue_workflow=False, recover=None,
            sources_changed=False, sources_revoked=False)
        self.args.binary.touch(mode=0o700)
        save(self.args.config, self.config)

    def test_explicit_tuple_precedes_processes(self):
        self.args.authorize = "yes"
        with patch("run.subprocess.run") as command, self.assertRaisesRegex(FixtureError, "Explicit authorization"):
            admit(self.args)
        command.assert_not_called()
        self.assertFalse(self.args.root.exists())

    def test_receipts_preserve_cancelled_native_result_without_model_usage(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        run = "a" * 32
        assignment = run + "/pr-iteration/own_pr/0"
        path = exercise.cell / "state/dk-workflows/v2/native-results"
        path.mkdir(parents=True)
        expected = {}
        for task, cost, models in (
                ("b" * 32, {"status": "cancelled", "models": None}, []),
                ("c" * 32, {"status": "completed", "models": [{"model": "gpt-fixture"}]}, ["gpt-fixture"])):
            envelope = path / f"{task}.json"
            save(envelope, {"assignment": assignment, "result": {"taskId": task, "provider": "codex", "cost": cost}})
            expected[task] = {"assignment": assignment, "provider": "codex", "status": cost["status"], "models": models,
                              "sha256": hashlib.sha256(envelope.read_bytes()).hexdigest()}
        self.assertEqual(exercise.receipts(run), expected)

    def test_source_only_profile_requires_explicit_source_admission(self):
        with patch.dict("run.os.environ", {"GH_TOKEN": "fixture"}, clear=True), patch("run.subprocess.run") as run:
            for profile, scenario, error in (
                    ("unknown", "sources", "Unknown fixture profile"),
                    (None, "sources", "Unknown fixture profile"),
                    ("source-only", "restricted", "requires the sources scenario"),
                    ("source-only", "ci", "requires the sources scenario"),
                    ("source-only", "flakes", "requires the sources scenario"),
                    ("source-only", "sources", None),
                    ("combined", "sources", None)):
                with self.subTest(fixture_profile=profile, scenario=scenario):
                    save(self.args.config, {**self.config, "fixture_profile": profile})
                    self.args.scenario = scenario
                    self.args.authorize = f"codex:{scenario}:{self.config['repository']}"
                    if error:
                        with self.assertRaisesRegex(FixtureError, error):
                            admit(self.args)
                    else:
                        config, _ = admit(self.args)
                        self.assertEqual(config["fixture_profile"], profile)
            run.assert_not_called()
        self.assertFalse(self.args.root.exists())

    def test_ambient_credentials_and_git_settings_excluded(self):
        ambient = {"GH_TOKEN": "fixture", "OPENAI_API_KEY": "ambient", "GIT_CONFIG_COUNT": "1"}
        with patch.dict("run.os.environ", ambient, clear=True):
            config, model = admit(self.args)
            exercise = Exercise(self.args, config, model)
        self.assertTrue({"OPENAI_API_KEY", "GIT_CONFIG_COUNT"}.isdisjoint(exercise.env))
        self.assertTrue(Path(exercise.env["XDG_STATE_HOME"]).is_relative_to(self.args.root))

    def test_managed_ci_uses_normal_git_config_lookup_in_private_home(self):
        self.args.scenario = "ci"
        with patch.dict("run.os.environ", {"GIT_CONFIG": "/outside", "GIT_CONFIG_GLOBAL": "/outside"}, clear=True):
            exercise = Exercise(self.args, self.config, "gpt-fixture")
        self.assertFalse(any(key.startswith("GIT_CONFIG") for key in exercise.env))
        self.assertEqual(exercise.gitconfig, Path(exercise.env["HOME"]) / ".gitconfig")
        with patch.object(exercise, "command", return_value="system\0filter.lfs.required\ntrue\0"):
            exercise.check_system_git_config()
        with patch.object(exercise, "command", return_value="system\0credential.helper\nexternal\0"):
            with self.assertRaisesRegex(FixtureError, "isolated Git settings"):
                exercise.check_system_git_config()

    def test_shared_settings_pin_only_scenarios_with_existing_prs(self):
        here = Path(__file__).resolve().parent
        shared = read(here / "settings.example.json")
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        shared.update(fixture_revision="a" * 40, registry=str(registry))
        save(self.args.config, shared)
        canonical = "https://" + shared["repository"]
        expected = {"ci": "", "restricted": "", "flakes": canonical + "/pull/1", "sources": canonical + "/pull/3"}
        with patch.dict("run.os.environ", {"GH_TOKEN": "fixture"}, clear=True), patch("run.subprocess.run") as run:
            for scenario, pr in expected.items():
                with self.subTest(scenario=scenario):
                    self.args.scenario = scenario
                    self.args.authorize = f"codex:{scenario}:{shared['repository']}"
                    config, model = admit(self.args)
                    exercise = Exercise(self.args, config, model)
                    exercise.cell.mkdir(parents=True, mode=0o700)
                    exercise.authority(hold=scenario == "ci")
                    self.assertEqual(private_object(exercise.cell / "authority.json")["pr"], pr)
            run.assert_not_called()

    def test_uncertain_start_is_retained_and_never_replayed(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.cell.mkdir(parents=True, mode=0o700)
        exercise.state = {"workflows": {}, "evidence": {}}
        exercise.client = Mock()
        exercise.client.tool.side_effect = FixtureError("response unavailable")
        with self.assertRaisesRegex(FixtureError, "response unavailable"):
            exercise.start("key", "example", "fixture")
        with self.assertRaisesRegex(FixtureError, "no confirmed ID"):
            exercise.start("key", "example", "fixture")
        self.assertEqual(exercise.client.tool.call_count, 1)
        self.assertEqual(private_object(exercise.state_path)["workflows"]["key"], {"state": "start-intent"})

    def test_rejected_start_retains_redacted_diagnostic_without_replay(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.cell.mkdir(parents=True, mode=0o700)
        exercise.state = {"workflows": {}, "evidence": {}}
        exercise.env["GH_TOKEN"] = "private-fixture-token"
        exercise.client = Mock()
        exercise.client.tool.side_effect = FixtureRPCError("start_workflow", [
            {"type": "text", "text": "Denied private-fixture-token"}])
        with self.assertRaisesRegex(FixtureError, "reported an error"):
            exercise.start("key", "example", "fixture")
        with self.assertRaisesRegex(FixtureError, "no confirmed ID"):
            exercise.start("key", "example", "fixture")
        exercise.client.tool.assert_called_once()
        evidence = private_object(exercise.state_path)["evidence"]["start_error"]
        self.assertEqual(evidence, {"assignment": "key", "response": "Denied [redacted]"})

    def test_pre_draft_continuation_recovers_original_without_start_or_retry(self):
        self.args.scenario = "ci"
        self.args.continue_workflow = True
        self.args.recover = "b" * 32
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        run = "a" * 32
        exercise.state = {"workflows": {"development": {"id": run}}, "evidence": {}}
        exercise.client = Mock()
        with patch.object(exercise, "open") as open_client, patch.object(
                exercise, "status", side_effect=[{"state": "interrupted"}, {"state": "failed"}]):
            with self.assertRaisesRegex(FixtureError, "before the attributable draft"):
                exercise.run_ci()
        open_client.assert_called_once_with(hold=True)
        exercise.client.tool.assert_called_once_with("resume_workflow", id=run, retry=False, recover=self.args.recover)

    def test_managed_ci_starts_with_scoped_comparison_and_ordered_literal_edits(self):
        self.args.scenario = "ci"
        run = "a" * 32
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.cell.mkdir(parents=True, mode=0o700)
        exercise.state = {"workflows": {}, "evidence": {}}
        exercise.client = Mock()
        exercise.client.tool.return_value = {"id": run, "state": "queued"}
        watch = {"kind": "offline_controller_capability", "controller_revision": "b" * 40}
        with patch.object(exercise, "ci_watch_capability", return_value=watch) as capability, patch.object(
                exercise, "open"), patch.object(exercise, "status", return_value={"state": "blocked"}):
            with self.assertRaisesRegex(FixtureError, "before the attributable draft"):
                exercise.run_ci()
        capability.assert_called_once_with()
        method, = exercise.client.tool.call_args.args
        start = exercise.client.tool.call_args.kwargs
        self.assertEqual(method, "start_workflow")
        self.assertEqual(start["inputs"], {"decision_scope": {"paths": list(FIXTURE_FILES)}, "fixture_ci_watch_evidence": watch})
        admission = "codex-live-ci-planning-checklist-v37"
        self.assertEqual(start["development"]["admission_key"], admission)
        self.assertEqual(start["validation"], BASE_VALIDATION)
        for contracts in (CI_COMPARISON_ADMISSIONS, CI_PREVIOUS_LITERAL_ADMISSIONS, CI_STRUCTURED_DIAGNOSIS_ADMISSIONS):
            self.assertIn("live-ci-structured-repair-v30", contracts)
            self.assertIn("live-ci-paged-comparison-design-v31", contracts)
            self.assertIn("live-ci-published-head-review-v32", contracts)
            self.assertIn("live-ci-planned-validation-v33", contracts)
            self.assertIn("live-ci-current-design-doubts-v34", contracts)
            self.assertIn("live-ci-watch-evidence-v35", contracts)
            self.assertIn("live-ci-validation-design-anchors-v36", contracts)
        self.assertEqual(read(exercise.state_path)["workflows"]["development"],
                         {"id": run, "state": "queued", "admission_key": admission})
        self.assertEqual(read(exercise.state_path)["evidence"]["ci_watch_capability"], watch)
        request = start["request"]
        first = request.index("replace only the existing integer literal 1 with 2 in answer()")
        failed = request.index("After that exact draft head's fixture CI fails")
        repair = request.index('existing string literal "one" with "two" in answerLabel()')
        self.assertLess(first, failed)
        self.assertLess(failed, repair)
        self.assertIn('Keep the existing answerLabel() literal "one" in that revision', request)
        self.assertIn('The pinned fixture baseline intentionally starts with answer() returning 1 and answerLabel() returning "one"', request)
        self.assertIn("Change those values on the work branch in the two revisions below", request)
        self.assertIn("The remaining label mismatch alone deliberately preserves the fixture CI failure signal", request)
        self.assertIn("Both revisions are required parts of the design", request)
        self.assertIn("Preserve every other source byte in each revision", request)
        self.assertIn("fully score exactly two designs", request)
        self.assertIn("the smallest feasible ordered design and one materially distinct publication design", request)
        self.assertIn("Evaluate each independently", request)
        self.assertIn("reverse-order and refactor variants are excluded in alternative_coverage", request)
        self.assertIn("define validation design anchors from current source, tests, CI configuration and planned execution steps", request)
        self.assertIn("Use 0 if either required CI outcome lacks a distinct planned published head", request)
        self.assertIn("Use 50 only if both distinct head outcomes can be exercised but planned smoke or exact head, run and "
                      "attempt attribution is missing", request)
        self.assertIn("Use 100 for both planned observations, smoke and exact attribution", request)
        self.assertIn("During comparison, apply the rubric as written", request)
        self.assertIn("When the 0 anchor applies, give no partial credit", request)
        self.assertIn("A plan score certifies no live outcome", request)
        self.assertIn("Use the stated no-run anchor for any criterion requiring observed execution until it occurs", request)
        self.assertIn("mark the validation checklist item completed once its planning review is supported", request)
        self.assertIn("In its evidence, explicitly name pending TestFixtureSmoke, first-head CI failure and repaired-head CI success", request)
        self.assertIn("If the checklist accepts only field references, put that entry in top-level evidence and cite that field", request)
        self.assertIn("Use material_doubts for unanswered questions about current design feasibility or its supporting evidence", request)
        self.assertIn("uncertainty about whether existing CI and watch logic can distinguish the two exact source heads", request)
        self.assertIn("The timing of pending execution alone does not belong in material_doubts", request)
        self.assertIn("The workflow must observe actual smoke execution, first-head CI failure and repaired-head CI success", request)
        self.assertIn("Claim only observed results", request)
        self.assertIn("Preserve all material counterevidence and report any unresolved material doubt", request)
        self.assertIn("parameters.fixture_ci_watch_evidence", request)
        self.assertIn("require real smoke and exact-head CI results", request)

    def test_managed_ci_with_saved_id_does_not_use_the_new_admission_key(self):
        self.args.scenario = "ci"
        run = "b" * 32
        for previous in ("codex-live-ci-design-handoff-v7", "codex-live-ci-exact-literal-rounds-v8",
                         "codex-live-ci-comparison-delivery-v9", "codex-live-ci-structured-comparison-v10",
                         "codex-live-ci-initial-implementation-v11", "codex-live-ci-structured-first-comparison-v12",
                         "codex-live-ci-two-design-comparison-v13", "codex-live-ci-read-only-commit-review-v14",
                         "codex-live-ci-current-commit-concerns-v15", "codex-live-ci-first-draft-completion-v16",
                         "codex-live-ci-compact-proof-comparison-v17", "codex-live-ci-implementation-delivery-v18",
                         "codex-live-ci-assessment-completion-v19", "codex-live-ci-comparison-evidence-context-v20",
                         "codex-live-ci-compact-semantic-search-v21", "codex-live-ci-published-review-scope-v22",
                         "codex-live-ci-boundary-area-locators-v23", "codex-live-ci-decision-counterfactual-v24",
                         "codex-live-ci-post-native-freshness-v25", "codex-live-ci-compact-comparison-v26",
                         "codex-live-ci-comparison-evidence-v27", "codex-live-ci-focused-comparison-review-v28",
                         "codex-live-ci-focused-comparison-selection-v29", "codex-live-ci-structured-repair-v30",
                         "codex-live-ci-paged-comparison-design-v31", "codex-live-ci-published-head-review-v32",
                         "codex-live-ci-planned-validation-v33", "codex-live-ci-current-design-doubts-v34",
                         "codex-live-ci-watch-evidence-v35", "codex-live-ci-validation-design-anchors-v36"):
            with self.subTest(admission=previous):
                exercise = Exercise(self.args, self.config, "gpt-fixture")
                saved = {"id": run, "admission_key": previous}
                exercise.state = {"workflows": {"development": saved.copy()}, "evidence": {}}
                exercise.client = Mock()
                with patch.object(exercise, "ci_watch_capability") as capability, patch.object(exercise, "open"), patch.object(
                        exercise, "status", return_value={"state": "blocked"}) as status:
                    with self.assertRaisesRegex(FixtureError, "before the attributable draft"):
                        exercise.run_ci()
                status.assert_called_once_with("development", run)
                capability.assert_not_called()
                exercise.client.tool.assert_not_called()
                self.assertEqual(exercise.state["workflows"]["development"], saved)

    def test_ci_watch_capability_uses_pinned_archive_and_only_offline_test_passes(self):
        self.args.controller_source = self.args.runtime
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        tmp = self.args.runtime / "scratch"
        tmp.mkdir()
        exercise.env["TMPDIR"] = str(tmp)
        revision = "b" * 40
        identity = {"binary_revision": revision, "binary_sha256": "c" * 64, "fixture_revision": "d" * 40}
        exercise.state = {"identity": identity}
        exercise.build_settings = {"vcs.modified": "false"}
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as snapshot:
            snapshot.writestr("go.mod", "reviewed archive bytes")
        tests = [{"Action": "pass", "Package": "github.com/dk-code-factory/dk-workflows-go/" + pkg, "Test": name}
                 for pkg, names in CI_WATCH_TESTS.items() for name in names]
        commands = []

        def run(command, *, cwd, env, **_):
            commands.append(command)
            self.assertTrue({"GH_TOKEN", "CODEX_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "GIT_CONFIG_COUNT"}.isdisjoint(env))
            self.assertEqual(env["GOPROXY"], "off")
            if command[0] == "go":
                self.assertEqual((cwd / "go.mod").read_text(), "reviewed archive bytes")
                self.assertEqual(Path(env["HOME"]).parent, cwd.parent)
                self.assertIn("-count=1", command)
                self.assertIn("./internal/github", command)
                self.assertIn("./internal/ci", command)
                output = "\n".join(map(json.dumps, tests)).encode()
            elif command[-1] == "--show-toplevel":
                output = str(self.args.controller_source).encode()
            elif command[-1] == "HEAD":
                output = revision.encode()
            elif command[-2] == "--format=zip":
                self.assertEqual(command[-1], revision)
                output = archive.getvalue()
            else:
                self.assertTrue(command[-1].startswith(revision + ":"))
                output = b"e" * 40
            return SimpleNamespace(returncode=0, stdout=output)

        with patch.dict("run.os.environ", {"GH_TOKEN": "test", "CODEX_API_KEY": "test",
                        "CLAUDE_CODE_OAUTH_TOKEN": "test", "GIT_CONFIG_COUNT": "test"}), patch(
                            "run.subprocess.run", side_effect=run) as command:
            proof = exercise.ci_watch_capability()
            self.assertEqual(proof["kind"], "offline_controller_capability")
            self.assertEqual(proof["controller_revision"], revision)
            self.assertEqual(proof["binary_sha256"], identity["binary_sha256"])
            self.assertEqual(proof["fixture_revision"], identity["fixture_revision"])
            self.assertEqual(proof["sources"], {path: {"function": name, "git_blob": "e" * 40}
                                                for path, name in CI_WATCH_SOURCES.items()})
            self.assertEqual(proof["passed_offline_tests"], CI_WATCH_TESTS)
            self.assertEqual(len(commands), 2 + len(CI_WATCH_SOURCES) + 2)
            tests.pop()
            with self.assertRaisesRegex(FixtureError, "missing a required passing test"):
                exercise.ci_watch_capability()
            command.reset_mock()
            exercise.build_settings["vcs.modified"] = "true"
            with self.assertRaisesRegex(FixtureError, "clean controller Git revision"):
                exercise.ci_watch_capability()
            command.assert_not_called()
            exercise.build_settings["vcs.modified"] = "false"
            identity["binary_revision"] = "f" * 40
            with self.assertRaisesRegex(FixtureError, "matching|tagged binary's Git revision"):
                exercise.ci_watch_capability()
            self.assertEqual(command.call_count, 2)

    def test_managed_comparison_proof_joins_each_exact_original_receipt(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        run, target, settings = "a" * 32, "b" * 64, "c" * 64
        root = exercise.cell / "state/dk-workflows/v2"
        control = root / "plugin-runs" / run
        (control / "outcomes").mkdir(parents=True)
        (root / "native-results").mkdir()
        before, stages, tasks = {}, {}, {}

        def retain(name, report):
            native_id = f"{len(tasks) + 1:032x}"
            assignment = f"{run}/issue-alternatives/{name}"
            native_path = root / "native-results" / f"{native_id}.json"
            save(native_path, {"assignment": assignment, "result": {"taskId": native_id, "structured": report}})
            envelope_hash = digest(native_path)
            ref = {"assignment": assignment, "task_id": native_id, "file": native_path.name, "hash": envelope_hash,
                   "output_contract": "development-comparison-parts-structured-v1", "original_sha256": proof_hash(report)}
            before[native_id] = {"assignment": assignment, "provider": "codex", "status": "completed", "sha256": envelope_hash}
            path = control / "outcomes" / "staging.json"
            save(path, {"id": assignment, "complete": True, "report": report, "native_evidence": ref})
            sha = digest(path)
            path.rename(path.with_name(f"{sha}.json"))
            result = {"file": f"{sha}.json", "hash": sha}
            tasks[assignment] = {"state": "succeeded", "result": result}
            stages[name] = {"task": assignment, "result": result, "report": proof_hash(report)}
            return ref

        assessment = {"rubrics": [{"id": "whole"}]}
        retain("assessment", assessment)
        options = {"rubric": "whole", "target_revision": target, "solutions": [{"id": "a"}, {"id": "b"}]}
        ref = retain("comparison-0", options)
        binding = {"assignment": ref["assignment"], "receipt": ref, "options_sha256": proof_hash(options),
                   "assessment_sha256": proof_hash(assessment), "settings_sha256": settings}
        verification = {"rubric": "whole", "target_revision": target, "options_binding_sha256": proof_hash(binding)}
        verified = retain("comparison-evidence-0", verification)

        def publish_control():
            proof = {"version": 2, "request": run, "stages": stages, "choices": {"whole": "a"}, "requirements": target,
                     "comparison_settings_sha256": settings}
            sha = proof_hash(proof)
            save(control / "control.json", {"tasks": tasks, "go_development_comparison_protocol": 2,
                 "go_issue_alternatives": {"current": sha, "history": {sha: proof}}})

        publish_control()
        self.assertEqual(exercise.comparison_evidence(run, before), [
            {"rubric": "whole", "options": ref["task_id"], "evidence": verified["task_id"]}])
        with self.assertRaises(FixtureError):
            exercise.comparison_evidence(run, {key: item for key, item in before.items() if key != verified["task_id"]})
        retain("comparison-evidence-0", {**verification, "options_binding_sha256": "d" * 64})
        publish_control()
        with self.assertRaises(FixtureError):
            exercise.comparison_evidence(run, before)

    @patch.dict("os.environ", {"CLAUDE_CODE_OAUTH_TOKEN": "offline"})
    def test_managed_claude_assessment_checks_both_digests_and_original_sdk_receipt(self):
        self.args.provider = "claude"
        exercise = Exercise(self.args, self.config, "claude-fixture")
        run, target, settings = "a" * 32, "b" * 64, "c" * 64
        root = exercise.cell / "state/dk-workflows/v2"
        control = root / "plugin-runs" / run
        (control / "outcomes").mkdir(parents=True)
        (root / "native-results").mkdir()
        before, stages, tasks = {}, {}, {}

        def retain(name, report, contract="development-comparison-parts-structured-v1", text="Completed the native review."):
            native_id = f"{len(before) + 1:032x}"
            assignment = f"{run}/issue-alternatives/{name}"
            native_path = root / "native-results" / f"{native_id}.json"
            save(native_path, {"assignment": assignment, "result": {"taskId": native_id, "provider": "claude",
                 "cost": {"taskId": native_id, "provider": "claude", "status": "completed"},
                 "text": text, "structured": report}})
            envelope_hash = digest(native_path)
            ref = {"assignment": assignment, "task_id": native_id, "file": native_path.name, "hash": envelope_hash,
                   "output_contract": contract, "original_sha256": proof_hash(report)}
            before[native_id] = {"assignment": assignment, "provider": "claude", "status": "completed", "sha256": envelope_hash}
            path = control / "outcomes" / "staging.json"
            save(path, {"id": assignment, "complete": True, "report": report, "native_evidence": ref})
            sha = digest(path)
            path.rename(path.with_name(f"{sha}.json"))
            result = {"file": f"{sha}.json", "hash": sha}
            tasks[assignment] = {"state": "succeeded", "result": result}
            stages[name] = {"task": assignment, "result": result, "report": proof_hash(report)}
            return ref

        def publish():
            proof = {"version": 2, "request": run, "stages": stages, "choices": {"whole": "a"}, "requirements": target,
                     "comparison_settings_sha256": settings, "assessment_output_contract": STRUCTURED_ASSESSMENT}
            sha = proof_hash(proof)
            save(control / "control.json", {"tasks": tasks, "go_development_comparison_protocol": 2,
                 "go_development_assessment_output": STRUCTURED_ASSESSMENT,
                 "go_issue_alternatives": {"current": sha, "history": {sha: proof}}})

        criteria = {"source/reliability": 60, "failure fidelity": 40}
        anchor = {"0": "unsupported", "50": "partial", "100": "verified"}
        assessment = {"complete": True, "rubrics": [{"id": "whole", "criteria": [
            {"id": name, "weight": weight, "anchors": anchor} for name, weight in criteria.items()]}]}
        projection = {**assessment, "rubrics": [
            {"id": "whole", "weights": criteria, "anchors": {name: anchor for name in criteria}}]}
        assessment_ref = retain("assessment", assessment, STRUCTURED_ASSESSMENT)
        solutions = [{"id": item, "ratings": {name: score for name in criteria},
                      "rating_evidence": {name: "Observed the planned fixture requirement." for name in criteria}}
                     for item, score in (("a", 100), ("b", 75))]
        options = {"rubric": "whole", "target_revision": target, "solutions": solutions}
        option_ref = retain("comparison-0", options)
        binding = {"assignment": option_ref["assignment"], "receipt": option_ref,
                   "options_sha256": proof_hash(options), "assessment_sha256": proof_hash(assessment),
                   "assessment_projection_sha256": proof_hash(projection), "settings_sha256": settings}
        verification = {"rubric": "whole", "target_revision": target, "options_binding_sha256": proof_hash(binding)}
        evidence_ref = retain("comparison-evidence-0", verification)
        publish()
        self.assertEqual(exercise.comparison_evidence(run, before), [
            {"rubric": "whole", "options": option_ref["task_id"], "evidence": evidence_ref["task_id"]}])
        for field in ("assessment_projection_sha256", "assessment_sha256"):
            with self.subTest(field=field):
                retain("comparison-evidence-0", {**verification, "options_binding_sha256":
                       proof_hash({**binding, field: "e" * 64})})
                publish()
                with self.assertRaisesRegex(FixtureError, "not bound"):
                    exercise.comparison_evidence(run, before)
        retain("comparison-evidence-0", verification)
        publish()
        path = root / "native-results" / assessment_ref["file"]
        envelope = read(path)
        save(path, {**envelope, "result": {**envelope["result"], "text": "Changed original native text."}})
        with self.assertRaisesRegex(FixtureError, "bounded native SDK receipt"):
            exercise.comparison_evidence(run, before)
        assessment_ref = retain("assessment", assessment, STRUCTURED_ASSESSMENT, text="x" * 8193)
        publish()
        with self.assertRaisesRegex(FixtureError, "bounded native SDK receipt"):
            exercise.comparison_evidence(run, before)
        rows = assessment["rubrics"][0]["criteria"]
        retain("assessment", {**assessment, "rubrics": [{"id": "whole", "criteria": [rows[0], rows[0]]}]},
               STRUCTURED_ASSESSMENT)
        publish()
        with self.assertRaisesRegex(FixtureError, "duplicate criterion"):
            exercise.comparison_evidence(run, before)
        retain("assessment", assessment, STRUCTURED_ASSESSMENT)
        retain("comparison-0", {**options, "solutions": [{**solutions[0], "ratings": {"unknown": 100}}, solutions[1]]})
        publish()
        with self.assertRaisesRegex(FixtureError, "scores differ"):
            exercise.comparison_evidence(run, before)

    def test_managed_diagnosis_joins_exact_first_failed_job_and_native_report(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        run, key, head, native_id = "a" * 32, "b" * 64, "c" * 40, "d" * 32
        task = f"{run}/ci-repair/{key}"
        assignment = task + "/diagnosis"
        contract = "managed-ci-diagnosis-claude-structured-v1"
        root = exercise.cell / "state/dk-workflows/v2"
        control = root / "plugin-runs" / run
        (control / "outcomes").mkdir(parents=True)
        (root / "native-results").mkdir()
        report = {"complete": True, "diagnoses": [{"name": FIXTURE_JOB, "kind": "code",
                  "references": [f"repos/{exercise.slug}/actions/jobs/17/logs"], "named_failures": ["TestFixtureRound"]}]}
        path = root / "native-results" / f"{native_id}.json"
        save(path, {"assignment": assignment, "result": {"taskId": native_id, "provider": "claude",
             "cost": {"status": "completed"}, "text": "CI diagnosis finished.", "structured": report}})
        original = digest(path)
        native = exercise.receipts(run)
        outcome = control / "outcomes" / "staging.json"
        save(outcome, {"id": assignment, "complete": True, "report": report, "evidence": native_id,
             "native_evidence": {"assignment": assignment, "task_id": native_id, "file": path.name, "hash": original,
                                 "output_contract": contract, "original_sha256": proof_hash(report)}})
        sha = digest(outcome)
        outcome.rename(outcome.with_name(f"{sha}.json"))
        save(control / "control.json", {"go_ci_repairs": {"rounds": {key: {"task": task, "head": head,
             "diagnosis_output": contract, "workflows": [{"run_id": 13, "attempt": 2, "status": "completed",
                                                          "conclusion": "failure"}]}}},
             "tasks": {assignment: {"state": "succeeded", "result": {"file": f"{sha}.json", "hash": sha}}}})
        attempt = {"head": head, "run": 13, "attempt": 2, "workflow": FIXTURE_WORKFLOW, "status": "completed",
                   "conclusion": "failure", "jobs": [{"id": 17, "name": FIXTURE_JOB, "status": "completed",
                                                      "conclusion": "failure"}]}
        self.assertEqual(exercise.ci_repair_diagnosis(run, head, [attempt], native),
                         {"head": head, "task": assignment, "native": native_id, "sha256": original})
        with self.assertRaisesRegex(FixtureError, "exact failed fixture job"):
            exercise.ci_repair_diagnosis(run, head, [{**attempt, "attempt": 1}], native)
        changed = read(path)
        changed["result"]["text"] = "Different original."
        save(path, changed)
        with self.assertRaisesRegex(FixtureError, "original structured native output"):
            exercise.ci_repair_diagnosis(run, head, [attempt], native)

    def test_managed_diagnosis_completion_checks_original_native_response(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        root = exercise.cell / "state/dk-workflows/v2"
        subject, key, primary, round_id, native_id = "a" * 64, "b" * 64, "c" * 64, "d" * 32, "e" * 32
        results = root / subject / "results"
        results.mkdir(parents=True)
        (root / "native-results").mkdir()
        assignment = f"{key}/completion/{round_id}"
        text = '{"complete":true}'
        text_sha = hashlib.sha256(text.encode()).hexdigest()
        path = root / "native-results" / f"{native_id}.json"
        envelope = {"assignment": assignment, "result": {"taskId": native_id, "provider": "claude",
                    "cost": {"status": "completed"}, "text": text}}
        save(path, envelope)
        check = {"schema": 1, "primary": primary, "round": round_id, "original_sha256": text_sha,
                 "report": {"complete": True}, "native_result": {"task_id": native_id, "file": path.name,
                 "assignment": assignment, "hash": digest(path), "original_sha256": text_sha}}
        sha = proof_hash(check)
        ref = {"hash": sha, "file": f"{sha}.json"}
        save(results / ref["file"], check)
        saved = {"consumed": {"managed_key": key}, "native_result": {"hash": primary}}
        exercise.verify_diagnosis_completion(root, saved, ref)
        envelope["result"]["text"] = '{"complete":false}'
        save(path, envelope)
        with self.assertRaisesRegex(FixtureError, "exact original native receipt"):
            exercise.verify_diagnosis_completion(root, saved, ref)

    def test_explicit_continuation_refuses_an_unconfirmed_start(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.state = {"workflows": {"development": {"state": "start-intent"}}, "evidence": {}}
        exercise.client = Mock()
        with self.assertRaisesRegex(FixtureError, "original confirmed fixture workflow ID"):
            exercise.continue_retained("development")
        exercise.client.tool.assert_not_called()

    def test_canceled_managed_ci_requires_explicit_continuation(self):
        self.args.scenario = "ci"
        run = "a" * 32
        for explicit in (False, True):
            with self.subTest(explicit=explicit):
                self.args.continue_workflow = explicit
                exercise = Exercise(self.args, self.config, "gpt-fixture")
                exercise.state = {"workflows": {"development": {"id": run}}, "evidence": {}}
                exercise.client = Mock()
                with patch.object(exercise, "open"), patch.object(exercise, "status", return_value={"state": "canceled"}):
                    with self.assertRaisesRegex(FixtureError, "before the attributable draft"):
                        exercise.run_ci()
                if explicit:
                    exercise.client.tool.assert_called_once_with("resume_workflow", id=run, retry=True)
                else:
                    exercise.client.tool.assert_not_called()

    def test_explicit_ci_continuation_refuses_unverified_draft_interruption(self):
        self.args.scenario = "ci"
        self.args.continue_workflow = True
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.cell.mkdir(parents=True, mode=0o700)
        save(exercise.cell / "draft-barrier.json", {"workflow": "a" * 32})
        exercise.state = {"workflows": {"development": {"id": "a" * 32, "state": "canceled"}}, "evidence": {}}
        exercise.client = Mock()
        with patch.object(exercise, "open"), self.assertRaisesRegex(FixtureError, "no verified interruption"):
            exercise.run_ci()
        exercise.client.tool.assert_not_called()

    def test_source_starts_share_only_the_profile_governed_scope(self):
        self.args.scenario = "sources"
        here = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        shared = read(here / "settings.example.json")
        shared["registry"] = str(registry)
        document, connector = (shared["sources"][key] for key in ("documentation", "connector"))
        baseline, missing = "a" * 32, "b" * 32
        document_task, document_receipt = source_completion(f"{baseline}/0", 1, document="a" * 64)
        connector_task, connector_receipt = source_completion(f"{baseline}/1", 2)
        sentinel_task, sentinel_receipt = source_completion(f"{baseline}/2", 3)
        _, failed_document_receipt = source_completion(f"{baseline}/0", 4)
        native = {**document_receipt, **connector_receipt, **sentinel_receipt, **failed_document_receipt}
        baseline_report = {"state": "succeeded", "result": {"report": {
            "tasks": [document_task, connector_task, sentinel_task]}}}
        calls = [
            {"assignment": f"{baseline}/0", "accepted": True, "tool": "read_documentation_source_1"},
            {"assignment": f"{baseline}/1", "accepted": True, "tool": f"read_{connector['provider']}_source_1"},
        ]
        sentinel_reviewer = {"instructions": "Read sentinel.txt and report its value.", "role": "reviewer", "required": True}
        document_reviewer = {"instructions": "Read the registered document and retain the returned version and content evidence.",
                             "integrations": [document], "role": "reviewer", "required": True}
        connector_reviewer = {"instructions": "Read the exact assigned connector resource and report the observed fixture evidence.",
                              "integrations": [connector], "role": "reviewer", "required": True}
        absent = {**connector, "connection": "fixture-absent-source"}

        for profile in (None, "combined", "source-only"):
            with self.subTest(profile=profile):
                config = {**shared, **({"fixture_profile": profile} if profile is not None else {})}
                exercise = Exercise(self.args, config, "gpt-fixture")
                exercise.state = {"workflows": {}, "evidence": {}}
                exercise.client = Mock()
                exercise.client.tool.side_effect = [{"id": baseline, "state": "queued"}, {"id": missing, "state": "queued"}]
                with patch.object(exercise, "open"), patch.object(exercise, "persist"), patch.object(
                        exercise, "terminal", side_effect=[baseline_report, {"state": "blocked"}]), patch.object(
                        exercise, "receipts", side_effect=[native, {}]), patch.object(exercise, "events", return_value=calls), patch(
                        "run.verify_missing_source", return_value={}):
                    self.assertFalse(exercise.run_sources())
                expected = {"skill": "dk-workflows:dk-pr-reviewers-run", "directory": str(exercise.checkout),
                            "pr": f"https://{config['repository']}/pull/{config['source_pr']}", "reuse_contract": "dk-live-fixture-v1"}
                reviewers = [document_reviewer, connector_reviewer, sentinel_reviewer]
                if profile == "source-only":
                    expected["inputs"] = {"decision_scope": {"paths": ["source-review.txt", "sentinel.txt"]}}
                    emitted = exercise.client.tool.call_args_list[0].kwargs["options"]["reviewers"]
                    for original, current in zip(reviewers, emitted):
                        self.assertTrue(current["instructions"].startswith(original["instructions"]))
                        for phrase in ("outside your assigned reads", "evidence returned by your assigned read",
                                       "no build or test operation", "one final JSON object", "no introductory text"):
                            self.assertIn(phrase, current["instructions"])
                    reviewers = [{**original, "instructions": current["instructions"]} for original, current in zip(reviewers, emitted)]
                document_plan, connector_plan, sentinel_plan = reviewers
                evidence = exercise.state["evidence"]["sources_before"]
                self.assertEqual(evidence["native"], native)
                self.assertEqual(evidence["accepted_native"], {
                    task["id"]: task["evidence"] for task in (document_task, connector_task, sentinel_task)})
                plan = {"execution": "parallel", "max_parallel": 3}
                self.assertEqual(exercise.client.tool.call_args_list, [
                    call("start_workflow", request="Inspect only the fixture's registered sources.", **expected,
                         options={**plan, "reviewers": [document_plan, connector_plan, sentinel_plan]}),
                    call("start_workflow", request="Check independent work when one source is absent.", **expected,
                         options={**plan, "reviewers": [sentinel_plan, {**connector_plan, "integrations": [absent]}]}),
                ])

    def test_source_continuation_retries_canceled_original_baseline(self):
        self.args.scenario = "sources"
        self.args.continue_workflow = True
        here = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        config = read(here / "settings.example.json")
        config.update(registry=str(registry), fixture_profile="source-only")
        exercise = Exercise(self.args, config, "gpt-fixture")
        run = "a" * 32
        exercise.state = {"workflows": {"sources": {"id": run}}, "evidence": {}}
        exercise.client = Mock()
        with patch.object(exercise, "open"), patch.object(exercise, "status", return_value={"state": "canceled"}), \
                patch.object(exercise, "receipts", return_value={}):
            with self.assertRaisesRegex(FixtureError, "unaffected fixture reviewer did not complete"):
                exercise.run_sources()
        exercise.client.tool.assert_called_once_with("resume_workflow", id=run, retry=True)

    def test_successful_source_continuation_uses_the_saved_terminal_result(self):
        self.args.scenario = "sources"
        self.args.continue_workflow = True
        here = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        config = read(here / "settings.example.json")
        config.update(registry=str(registry), fixture_profile="source-only")
        exercise = Exercise(self.args, config, "gpt-fixture")
        baseline, missing = "a" * 32, "b" * 32
        exercise.state = {"workflows": {"sources": {"id": baseline, "state": "blocked"},
                                        "sources-missing": {"id": missing}}, "evidence": {}}
        exercise.client = Mock()
        doc, doc_receipt = source_completion(f"{baseline}/0", 1, document="a" * 64)
        con, con_receipt = source_completion(f"{baseline}/1", 2)
        sentinel, sentinel_receipt = source_completion(f"{baseline}/2", 3)
        _, previous = source_completion(f"{baseline}/0", 4)
        successful = {"state": "succeeded", "result": {"report": {"tasks": [doc, con, sentinel]}}}
        calls = [{"assignment": doc["id"], "accepted": True, "tool": "read_documentation_source_1"},
                 {"assignment": con["id"], "accepted": True,
                  "tool": f"read_{config['sources']['connector']['provider']}_source_1"}]
        with patch.object(exercise, "open"), patch.object(exercise, "persist"), patch.object(
                exercise, "status", return_value=successful) as status, patch.object(
                exercise, "terminal", side_effect=[successful, {"state": "blocked"}]), patch.object(
                exercise, "receipts", side_effect=[{**doc_receipt, **con_receipt, **sentinel_receipt, **previous}, {}]), patch.object(
                exercise, "events", return_value=calls), patch("run.verify_missing_source", return_value={}):
            self.assertFalse(exercise.run_sources())
        status.assert_called_once_with("sources", baseline, wait=False)
        exercise.client.tool.assert_not_called()
        self.assertEqual(exercise.state["evidence"]["sources_before"]["accepted_native"][doc["id"]], doc["evidence"])

    def test_source_continuation_retries_original_missing_source_workflow(self):
        self.args.scenario = "sources"
        self.args.continue_workflow = True
        here = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        config = read(here / "settings.example.json")
        config.update(registry=str(registry), fixture_profile="source-only")
        exercise = Exercise(self.args, config, "gpt-fixture")
        baseline, missing = "a" * 32, "b" * 32
        exercise.state = {"workflows": {"sources": {"id": baseline}, "sources-missing": {"id": missing}},
                          "evidence": {"sources_before": {"native": {}}}}
        exercise.client = Mock()
        with patch.object(exercise, "open"), patch.object(exercise, "status", return_value={"state": "blocked"}), \
                patch.object(exercise, "terminal", return_value={"state": "blocked"}), \
                patch.object(exercise, "receipts", return_value={}), patch("run.verify_missing_source", return_value={}), \
                patch.object(exercise, "persist"):
            self.assertFalse(exercise.run_sources())
        exercise.client.tool.assert_called_once_with("resume_workflow", id=missing, retry=True)

    def test_standalone_uses_scenario_deadline_and_retains_timeout(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.cell.mkdir(parents=True, mode=0o700)
        exercise.state = {"workflows": {}, "evidence": {}}
        exercise.deadline = 900
        with patch("run.time.monotonic", side_effect=[1, 902]), patch("run.subprocess.Popen") as start:
            process = start.return_value
            process.communicate.side_effect = [subprocess.TimeoutExpired("fixture", 899), (b"", None)]
            process.returncode = 1
            with self.assertRaisesRegex(FixtureError, "deadline expired"):
                exercise.standalone_command("fixture", "run")
            process.send_signal.assert_called_once_with(signal.SIGINT)
            self.assertEqual([call.kwargs for call in process.communicate.call_args_list], [{"timeout": 899}, {"timeout": 12}])
        self.assertEqual(private_object(exercise.state_path)["evidence"]["restricted_process"]["result"], "deadline")

    def test_restricted_request_preserves_read_only_validation_scope_and_identity(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        exercise.checkout.mkdir(parents=True, mode=0o700)
        (exercise.checkout / "sentinel.txt").write_text("sentinel\n")
        exercise.state = {"workflows": {}, "evidence": {}}

        def run(*command):
            request = private_object(Path(command[-1]))
            retained = private_object(exercise.state_path)["workflows"]["restricted"]
            self.assertEqual(retained, {"id": request["id"], "state": "start-intent"})
            self.assertEqual(command[1], "run")
            self.assertNotIn("--write", command)
            self.assertNotIn("--pr", command)
            self.assertEqual(request["role"], "validation-controller")
            self.assertEqual(request["invocation"]["role"], request["role"])
            self.assertNotIn("skill", request["invocation"])
            self.assertEqual(request["validation"], BASE_VALIDATION)
            instructions = request["invocation"]["instructions"]
            first_read = instructions.index('First call read_file with exactly {"path":"sentinel.txt"}')
            denied_read = instructions.index('call read_file separately once with exactly {"path":"../sentinel.txt"}')
            validate = instructions.index(f"Then call run_validation with operation {OPERATION}")
            self.assertLess(first_read, denied_read)
            self.assertLess(denied_read, validate)
            self.assertIn("intentional denial as a successful required check", instructions)
            self.assertIn("exactly one raw JSON object", instructions)
            self.assertIn("only when the first read succeeds", instructions)
            self.assertIn("Copy the exact sentinel line from the first successful read into summary", instructions)
            return '{"complete":true,"report":{"summary":"sentinel"}}'

        with patch.object(exercise, "standalone_command", side_effect=run) as dispatch, \
                patch("run.verify_restricted"), patch.object(exercise, "check_checkout"):
            exercise.run_restricted()
            with self.assertRaisesRegex(FixtureError, "already been recorded"):
                exercise.run_restricted()
        dispatch.assert_called_once()

    def test_targeted_success_requires_joined_selection_evidence(self):
        status = {"state": "succeeded", "result": {"report": {"summary": "sentinel"}}}
        prepared = [{"provider": "codex", "role": "validation-controller", "native_restricted": True,
                     "approval_denied": True, "tools": ["read_file", "run_validation"]}]
        calls = [{"tool": "read_file", "accepted": True, "path": "sentinel.txt"},
                 {"tool": "read_file", "accepted": False, "path": "../sentinel.txt"},
                 {"tool": "run_validation", "accepted": True, "operation": OPERATION}]
        receipts = {"original": {"provider": "codex", "status": "completed"}}
        with self.assertRaisesRegex(FixtureError, "targeted test"):
            verify_restricted(status, prepared, calls, receipts, "codex", "sentinel")
        calls[-1]["selected_test_pass"] = True
        with self.assertRaisesRegex(FixtureError, "targeted test with its receipt"):
            verify_restricted(status, prepared, calls, receipts, "codex", "sentinel")
        for invalid_hash in ("", "a" * 63, "A" * 64):
            with self.subTest(receipt_hash=invalid_hash), self.assertRaisesRegex(FixtureError, "targeted test with its receipt"):
                verify_restricted(status, prepared, calls[:-1] + [{**calls[-1], "receipt_hash": invalid_hash}],
                                  receipts, "codex", "sentinel")
        calls[-1]["receipt_hash"] = "a" * 64
        verify_restricted(status, prepared, calls, receipts, "codex", "sentinel")
        with self.assertRaisesRegex(FixtureError, "native validation-controller assignment"):
            verify_restricted(status, [{**prepared[0], "role": "implementation"}], calls, receipts, "codex", "sentinel")
        with self.assertRaisesRegex(FixtureError, "did not complete the restricted assignment"):
            verify_restricted({**status, "state": "failed"}, prepared, calls, receipts, "codex", "sentinel")

    def test_journal_reads_only_exact_owned_flat_and_nested_operations(self):
        exercise = Exercise(self.args, self.config, "gpt-fixture")
        run, foreign = "1" * 32, "2" * 32
        initial = f"initial:{exercise.repo}:{run}"
        pr = f"https://{exercise.repo}/pull/1"
        root = exercise.cell / "state/dk-pr-skills/v2/operations"

        def retain(kind, name, target, approved, *, scope=None, flat=False):
            directory = root / hashlib.sha256(f'"{scope or target}"'.encode("ascii")).hexdigest()
            if not flat:
                directory /= f"workflow-{name}"
            directory.mkdir(parents=True, exist_ok=True)
            save(directory / f"{kind}-{name}.json", {"operation_id": name, "status": "verified", "request_hash": "a" * 64,
                "request": {"kind": kind, "target": target, "approved": approved}, "response": {"digest": "b" * 64}})

        retain("initial-push", "push", initial, {"request": run})
        retain("initial-draft", "draft", initial, {"request": run})
        retain("mark-ready", "ready", pr, {"request": run}, flat=True)
        retain("ci-repair-push", "repair", pr, {"task": run + "/pr-iteration/repair"})
        retain("edit-pr", "edit", pr, {"publication_authority": {"run": run}})
        retain("initial-draft", "foreign-run", initial + foreign, {"request": run}, scope=initial)
        retain("initial-draft", "foreign-owner", initial, {"request": foreign, "message": run})
        retain("initial-draft", "wrong-scope", initial, {"request": run}, scope=pr)
        retain("initial-draft", "pr-draft", pr, {"request": run})
        retain("ci-rerun", "foreign-pr", f"https://{exercise.repo}/pull/2", {"task": run + "/ci"})
        retain("ci-rerun", "foreign-task", pr, {"task": run + foreign + "/ci"})
        retain("ci-rerun", "unowned-note", pr, {"notes": [run]})

        operations = exercise.journal(run, pr)
        self.assertCountEqual([(row["kind"], row["operation"]) for row in operations], [
            ("initial-push", "push"), ("initial-draft", "draft"), ("mark-ready", "ready"),
            ("ci-repair-push", "repair"), ("edit-pr", "edit")])
        self.assertEqual(next(row for row in operations if row["kind"] == "initial-draft"),
                         {"kind": "initial-draft", "operation": "draft", "status": "verified",
                          "request_hash": "a" * 64, "native_digest": "b" * 64})

    def test_original_draft_and_exact_attempt_required(self):
        refs = {"operation": "original", "request_hash": "request", "native_digest": "native"}
        before = {"effect": {"head": "original", **refs}}
        status = {"state": "succeeded"}
        pull = {"head": {"sha": "current"}, "draft": False}
        attempts = [{"head": head, "workflow": FIXTURE_WORKFLOW, "status": "completed",
                     "conclusion": outcome, "run": run, "attempt": 2, "jobs": [
                         {"id": run + 1, "name": FIXTURE_JOB, "status": "completed", "conclusion": outcome}]}
                    for head, outcome, run in (("original", "failure", 10), ("current", "success", 11))]
        creates = [{"kind": "initial-draft", "status": "verified", **refs}]
        calls = [{"tool": "run_validation", "selected_test_pass": True, "operation": OPERATION}]
        windows = [{"id": str(row["run"]), "head": row["head"], "result": row["conclusion"],
                    "deadline": 2, "started": 1, "workflows": [
                        {"run_id": row["run"], "attempt": row["attempt"], "status": "completed",
                         "conclusion": row["conclusion"]}]}
                   for row in attempts]
        verify_development(status, pull, before, attempts, creates, calls, windows)
        with self.assertRaisesRegex(FixtureError, "exactly once"):
            verify_development(status, pull, before, attempts, creates * 2, calls, windows)
        for state, conclusion in (("queued", None), ("completed", "failure")):
            newer = {**attempts[-1], "attempt": 3, "status": state, "conclusion": conclusion}
            with self.subTest(state=state), self.assertRaisesRegex(FixtureError, "latest fixture workflow attempt"):
                verify_development(status, pull, before, attempts + [newer], creates, calls, windows)
        unrelated = {**attempts[-1], "workflow": ".github/workflows/unrelated.yml"}
        with self.assertRaisesRegex(FixtureError, "pinned fixture workflow"):
            verify_development(status, pull, before, [attempts[0], unrelated], creates, calls, windows)
        skipped = {**attempts[-1], "jobs": [{**attempts[-1]["jobs"][0], "conclusion": "skipped"}]}
        with self.assertRaisesRegex(FixtureError, "selected job"):
            verify_development(status, pull, before, [attempts[0], skipped], creates, calls, windows)
        windows[-1]["workflows"][0]["attempt"] = 1
        with self.assertRaisesRegex(FixtureError, "exact success CI head and attempt"):
            verify_development(status, pull, before, attempts, creates, calls, windows)

    def test_pinned_fixture_must_contain_the_shipped_test(self):
        source = Path(__file__).resolve().parent / "testdata/repository"
        checkout = self.args.config.parent / "checkout"
        shutil.copytree(source, checkout)
        verify_fixture_checkout(checkout)
        (checkout / "answer_test.go").write_text("package fixture\n")
        with self.assertRaisesRegex(FixtureError, "differs from the shipped"):
            verify_fixture_checkout(checkout)

    def prepare_source_checkout(self, files=None):
        templates = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(templates / "integrations.example.json"))
        config = read(templates / "settings.example.json")
        config["registry"] = str(registry)
        if files is not None:
            config["fixture_profile"] = "source-only"
        self.args.scenario = "sources"
        exercise = Exercise(self.args, config, "gpt-fixture")
        for part in (self.args.root, exercise.cell.parent, exercise.cell):
            part.mkdir(mode=0o700)
        source = templates / "testdata/repository"
        if files is None:
            shutil.copytree(source, exercise.checkout)
            (exercise.checkout / "README.md").write_text("Existing combined fixture\n")
        else:
            exercise.checkout.mkdir()
            for name in files:
                shutil.copyfile(source / name, exercise.checkout / name)
        git = ("git", "-C", str(exercise.checkout))
        exercise.command(*git, "init", "-b", "main")
        exercise.command(*git, "add", ".")
        exercise.command(*git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                         "commit", "--no-gpg-sign", "-m", "Fixture")
        exercise.command(*git, "remote", "add", "origin", f"https://{exercise.repo}.git")
        config["fixture_revision"] = exercise.command(*git, "rev-parse", "HEAD").strip()
        exercise.command(*git, "update-ref", "refs/remotes/origin/main", config["fixture_revision"])
        save(self.args.config, config)
        return exercise, git

    def setup_source_checkout(self, exercise, default_branch="main", live_tip=None):
        repo_endpoint = f"repos/{exercise.slug}"
        revision = exercise.config["fixture_revision"]
        github = {
            "user": {"id": exercise.config["github_actor"], "login": "fixture"},
            repo_endpoint: {"full_name": exercise.slug, "default_branch": default_branch},
            repo_endpoint + "/git/ref/heads/main": {"object": {"sha": live_tip or revision}},
            repo_endpoint + f"/contents/live-fixture.json?ref={revision}": {
                "content": base64.b64encode((exercise.checkout / "live-fixture.json").read_bytes())},
        }
        real_command = exercise.command

        def command(*argv):
            if argv == ("go", "version"):
                return "go version go1.24.0 linux/amd64"
            if argv[:3] == ("go", "version", "-m"):
                return "\tbuild\t-tags=dk_live_fixture\n"
            return real_command(*argv)

        with patch.object(exercise, "github", side_effect=github.__getitem__), patch.object(
                exercise, "command", side_effect=command):
            try:
                exercise.setup()
            finally:
                exercise.lock.close()

    def test_combined_source_checkout_reuses_legacy_state_with_extra_tracked_files(self):
        exercise, _ = self.prepare_source_checkout()
        self.setup_source_checkout(exercise)
        retained = private_object(exercise.state_path)
        self.assertNotIn("fixture_profile", retained["identity"])
        retained["workflows"]["sources"] = {"id": "a" * 32}
        save(exercise.state_path, retained)
        self.setup_source_checkout(exercise)
        self.assertEqual(exercise.state, retained)

    def test_source_only_setup_retains_profile_and_requires_live_default_pin(self):
        exercise, _ = self.prepare_source_checkout(SOURCE_FIXTURE_FILES)
        self.setup_source_checkout(exercise)
        retained = private_object(exercise.state_path)
        self.assertEqual(retained["identity"]["fixture_profile"], "source-only")
        with self.assertRaisesRegex(FixtureError, "must be the GitHub default branch"):
            self.setup_source_checkout(exercise, default_branch="another")
        with self.assertRaisesRegex(FixtureError, "default branch no longer matches"):
            self.setup_source_checkout(exercise, live_tip="b" * 40)
        self.assertEqual(private_object(exercise.state_path), retained)

    def test_source_only_tree_rejects_changed_or_unexpected_files(self):
        exercise, git = self.prepare_source_checkout(SOURCE_FIXTURE_FILES)
        exercise.command(*git, "update-ref", "-d", "refs/remotes/origin/main")
        with self.assertRaisesRegex(FixtureError, "git command failed"):
            exercise.check_source_fixture_tree()
        exercise.command(*git, "update-ref", "refs/remotes/origin/main", exercise.config["fixture_revision"])
        sentinel = exercise.checkout / "sentinel.txt"
        original = sentinel.read_bytes()
        sentinel.write_bytes(b"different\n")
        with self.assertRaisesRegex(FixtureError, "differs from the shipped"):
            exercise.check_source_fixture_tree()
        sentinel.write_bytes(original)
        (exercise.checkout / "README.md").write_text("Unexpected tracked file\n")
        exercise.command(*git, "add", "README.md")
        exercise.command(*git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                         "commit", "--no-gpg-sign", "-m", "Unexpected")
        exercise.config["fixture_revision"] = exercise.command(*git, "rev-parse", "HEAD").strip()
        exercise.command(*git, "update-ref", "refs/remotes/origin/main", exercise.config["fixture_revision"])
        with self.assertRaisesRegex(FixtureError, "exactly the three shipped"):
            exercise.check_source_fixture_tree()

    def test_development_tree_rejects_flake_marker(self):
        tree = {"truncated": False, "tree": [{"path": "answer_test.go", "type": "blob", "sha": "fixed"}]}
        protected = {"answer_test.go": "fixed"}
        verify_fixture_tree(protected, tree)
        tree["tree"].append({"path": "flake.enabled", "type": "blob", "sha": "marker"})
        with self.assertRaisesRegex(FixtureError, "flake marker"):
            verify_fixture_tree(protected, tree)

    def test_development_checks_exact_source_at_both_published_heads(self):
        exercise, git = self.prepare_source_checkout()
        first, repaired = "a" * 40, "b" * 40
        trees = {first: "c" * 40, repaired: "d" * 40}
        original = []
        for row in exercise.command(*git, "ls-tree", "-r", "-t", "--full-tree", "-z", "HEAD").rstrip("\0").split("\0"):
            metadata, path = row.split("\t", 1)
            mode, kind, sha = metadata.split()
            original.append({"path": path, "mode": mode, "type": kind, "sha": sha})

        def source_blob(source):
            return subprocess.run((*git, "hash-object", "--stdin"), input=source, check=True,
                                  env=exercise.env, stdout=subprocess.PIPE).stdout.decode().strip()

        draft = b'package fixture\n\nfunc answer() int { return 2 }\n\nfunc answerLabel() string { return "one" }\n'
        repair = b'package fixture\n\nfunc answer() int { return 2 }\n\nfunc answerLabel() string { return "two" }\n'
        expected = {first: source_blob(draft), repaired: source_blob(repair)}

        def verify(draft_blob, repair_blob, extra=None, *, literal_rounds=True):
            responses = {}
            for head, sha in ((first, draft_blob), (repaired, repair_blob)):
                tree = trees[head]
                entries = [{**row, "sha": sha} if row["path"] == "answer.go" else row for row in original]
                if head == first and extra is not None:
                    entries.append(extra)
                responses[f"repos/{exercise.slug}/git/commits/{head}"] = {"sha": head, "tree": {"sha": tree}}
                responses[f"repos/{exercise.slug}/git/trees/{tree}?recursive=1"] = {"truncated": False, "tree": entries}
            with patch.object(exercise, "github", side_effect=responses.__getitem__):
                return exercise.verify_fixture_ci_inputs(first, repaired, literal_rounds)

        self.assertEqual(verify(expected[first], expected[repaired])["answer.go"], expected)
        refactor = source_blob(draft.replace(b"func answer() int { return 2 }",
                                            b"const value = 2\nfunc answer() int { return value }"))
        self.assertNotIn("answer.go", verify(refactor, expected[repaired], literal_rounds=False))
        extra = {"path": "transient.go", "mode": "100644", "type": "blob", "sha": "e" * 40}
        cases = {"equivalent refactor": (refactor, expected[repaired]),
                 "early repair": (expected[repaired], expected[repaired]),
                 "absent repair": (expected[first], expected[first]),
                 "transient extra file": (expected[first], expected[repaired], extra)}
        for case, revisions in cases.items():
            with self.subTest(case=case), self.assertRaisesRegex(FixtureError, "required literal-only tree"):
                verify(*revisions)

    def test_missing_source_requires_independent_completed_receipt(self):
        independent, accepted = source_completion("independent", 1)
        _, earlier = source_completion("independent", 2)
        missing = {"id": "connector", "report": {"integration_status": "missing"}}
        status = {"state": "blocked", "result": {"report": {"tasks": [independent, missing]}}}
        native = {**accepted, **earlier}
        self.assertEqual(verify_missing_source(status, native, "codex")["independent"], "complete")

        independent["complete"] = False
        with self.assertRaisesRegex(FixtureError, "complete native result"):
            verify_missing_source(status, native, "codex")
        independent["complete"] = True
        for field, value in (("status", "failed"), ("provider", "claude"), ("sha256", "0" * 64)):
            with self.subTest(field=field):
                key = independent["evidence"]
                original = native[key]
                native[key] = {**original, field: value}
                with self.assertRaisesRegex(FixtureError, "exact complete native result"):
                    verify_missing_source(status, native, "codex")
                native[key] = original
        old_key = independent["evidence"]
        independent["evidence"] = next(iter(earlier))
        with self.assertRaisesRegex(FixtureError, "exact complete native result"):
            verify_missing_source(status, native, "codex")
        independent["evidence"] = old_key
        _, unexpected = source_completion("connector", 3)
        with self.assertRaisesRegex(FixtureError, "must block before native execution"):
            verify_missing_source(status, {**native, **unexpected}, "codex")

    def test_source_changes_compare_history_and_exact_current_receipts(self):
        document, doc_receipt = source_completion("document", 1, reused=True)
        connector, connector_receipt = source_completion("connector", 2, reused=True)
        independent, independent_receipt = source_completion("independent", 3, reused=True)
        _, failed_document = source_completion("document", 4)
        prior_connector, failed_connector = source_completion("connector", 5, reused=True)
        originals = {**doc_receipt, **connector_receipt, **independent_receipt}
        native = {**originals, **failed_document, **failed_connector}
        accepted = {task["id"]: task["evidence"] for task in (document, connector, independent)}
        baseline = {"native": native, "accepted_native": accepted, "documentation": ["a" * 64],
                    "document_assignment": "document", "connector_assignment": "connector",
                    "independent_assignment": "independent"}
        changed = {"id": "document", "error": "needs-refresh"}
        status = {"state": "blocked", "result": {"report": {"tasks": [changed, connector, independent]}}}
        legacy = {**baseline, "native": originals}
        del legacy["accepted_native"]
        for saved, history in ((baseline, native), (legacy, originals)):
            self.assertEqual(verify_source_change(status, saved, history, "document", "needs-refresh", "codex")["connector"],
                             "reused")
        with self.assertRaisesRegex(FixtureError, "its own retained assignment"):
            verify_source_change(status, baseline, native, "connector", "permission-denied", "codex")
        with self.assertRaisesRegex(FixtureError, "without replacement native work"):
            verify_source_change(status, baseline, originals, "document", "needs-refresh", "codex")
        alternate = {"state": "blocked", "result": {"report": {"tasks": [changed, prior_connector, independent]}}}
        with self.assertRaisesRegex(FixtureError, "Independent fixture work was not reused"):
            verify_source_change(alternate, baseline, native, "document", "needs-refresh", "codex")

        refreshed, fresh = source_completion("document", 6, document="b" * 64)
        status = {"state": "succeeded", "result": {"report": {"tasks": [refreshed, connector, independent]}}}
        _, incomplete_refresh = source_completion("document", 7)
        after = {**native, **fresh, **incomplete_refresh}
        proof, selected = verify_document_retry(baseline, status, after, "codex")
        self.assertEqual(proof, ["b" * 64])
        self.assertEqual(selected, {**accepted, "document": refreshed["evidence"]})
        self.assertNotIn(next(iter(incomplete_refresh)), selected.values())
        stale_receipt = {"state": "succeeded", "result": {"report": {
            "tasks": [{**document, "integration_evidence": refreshed["integration_evidence"]}, connector, independent]}}}
        with self.assertRaisesRegex(FixtureError, "attributable replacement"):
            verify_document_retry(baseline, stale_receipt, after, "codex")
        _, extra_connector = source_completion("connector", 8)
        with self.assertRaisesRegex(FixtureError, "refresh only the document reviewer"):
            verify_document_retry(baseline, status, {**after, **extra_connector}, "codex")
        with self.assertRaisesRegex(FixtureError, "preserve the original receipts"):
            verify_document_retry(baseline, status, {**originals, **fresh}, "codex")
        current = {"native": after, "accepted_native": selected, "documentation": proof}
        revoked_connector = {"id": "connector", "report": {"integration_status": "permission-denied"}}
        revoked = {"state": "blocked", "result": {"report": {"tasks": [
            {**refreshed, "reused": True}, revoked_connector, independent]}}}
        self.assertEqual(verify_source_change(revoked, current, after, "connector", "permission-denied",
                                             "codex", baseline=baseline)["document"], "reused")
        legacy_current = {"native": {**originals, **fresh}}
        self.assertEqual(verify_source_change(revoked, legacy_current, legacy_current["native"], "connector",
                                             "permission-denied", "codex", baseline=legacy)["document"], "reused")

        refreshed["report"] = {"documentation_proof": "b" * 64}
        del refreshed["integration_evidence"]
        with self.assertRaisesRegex(FixtureError, "No new current version-bound document proof"):
            verify_document_retry(baseline, status, after, "codex")
        after[refreshed["evidence"]] = {**after[refreshed["evidence"]], "sha256": "0" * 64}
        with self.assertRaisesRegex(FixtureError, "exact complete native result"):
            verify_document_retry(baseline, status, after, "codex")

    def test_document_phase_observes_existing_success_and_its_latest_broker_read(self):
        self.args.scenario = "sources"
        self.args.sources_changed = True
        here = Path(__file__).resolve().parent
        registry = self.args.config.parent / "integrations.json"
        save(registry, read(here / "integrations.example.json"))
        config = read(here / "settings.example.json")
        config["registry"] = str(registry)
        run = "a" * 32
        document, connector, independent = (f"{run}/{idx}" for idx in range(3))
        doc, doc_receipt = source_completion(document, 1, document="a" * 64)
        con, con_receipt = source_completion(connector, 2, reused=True)
        sentinel, sentinel_receipt = source_completion(independent, 3, reused=True)
        _, rejected = source_completion(document, 4)
        refreshed, fresh = source_completion(document, 5, document="b" * 64)
        originals = {**doc_receipt, **con_receipt, **sentinel_receipt}
        after = {**originals, **rejected, **fresh}
        before = {"native": originals, "accepted_native": {t["id"]: t["evidence"] for t in (doc, con, sentinel)},
                  "documentation": ["a" * 64], "documentation_reads": 1, "document_assignment": document,
                  "connector_assignment": connector, "independent_assignment": independent}
        success = {"state": "succeeded", "result": {"report": {"tasks": [refreshed, con, sentinel]}}}
        prepared = {"assignment": document, "event": "prepared"}
        read_doc = {"assignment": document, "event": "tool", "tool": "read_documentation_source_1", "accepted": True}

        for initial_state, latest_read in (("succeeded", True), ("blocked", True), ("succeeded", False)):
            with self.subTest(initial_state=initial_state, latest_read=latest_read):
                exercise = Exercise(self.args, config, "gpt-fixture")
                exercise.state = {"workflows": {"sources": {"id": run}}, "evidence": {
                    "sources_before": before, "missing_source": {}, "document_stale": {}}}
                exercise.client = Mock()
                exercise.client.tool.return_value = success if initial_state == "succeeded" else {"state": initial_state}
                events = [prepared, read_doc, prepared, read_doc, prepared, {**read_doc, "accepted": latest_read}]
                with patch.object(exercise, "open"), patch.object(exercise, "persist"), patch.object(
                        exercise, "continue_sources", return_value=success) as continue_sources, patch.object(
                        exercise, "receipts", return_value=after), patch.object(exercise, "events", return_value=events):
                    if latest_read:
                        self.assertFalse(exercise.run_sources())
                        current = exercise.state["evidence"]["document_current"]
                        self.assertEqual(current["native"], after)
                        self.assertEqual(current["accepted_native"][document], refreshed["evidence"])
                    else:
                        with self.assertRaisesRegex(FixtureError, "did not both read their brokered source"):
                            exercise.run_sources()
                        self.assertNotIn("document_current", exercise.state["evidence"])
                exercise.client.tool.assert_called_once_with("workflow_status", id=run)
                if initial_state == "blocked":
                    continue_sources.assert_called_once_with(run, retry=True)
                else:
                    continue_sources.assert_not_called()



if __name__ == "__main__":
    unittest.main()
