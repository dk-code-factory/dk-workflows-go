"""Offline tests for the operator driver."""

import base64
from pathlib import Path
import signal
import subprocess
import tempfile
import shutil
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, call, patch

from run import (BASE_VALIDATION, Exercise, FIXTURE_JOB, FIXTURE_WORKFLOW, FixtureError, FixtureRPCError, OPERATION,
                 SOURCE_FIXTURE_FILES, admit, private_object, read, save, verify_development, verify_document_retry,
                 verify_fixture_checkout, verify_fixture_tree, verify_missing_source, verify_restricted, verify_source_change)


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
        native = {f"native-{n}": {"assignment": f"{baseline}/{n}"} for n in range(3)}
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
                        exercise, "terminal", side_effect=[{"state": "succeeded"}, {"state": "blocked"}]), patch.object(
                        exercise, "receipts", side_effect=[native, {}]), patch.object(exercise, "events", return_value=calls), patch(
                        "run.source_proofs", return_value=[{"version": "v1"}]), patch("run.verify_missing_source", return_value={}):
                    self.assertFalse(exercise.run_sources())
                expected = {"skill": "dk-workflows:dk-pr-reviewers-run", "directory": str(exercise.checkout),
                            "pr": f"https://{config['repository']}/pull/{config['source_pr']}", "reuse_contract": "dk-live-fixture-v1"}
                if profile == "source-only":
                    expected["inputs"] = {"decision_scope": {"paths": ["source-review.txt", "sentinel.txt"]}}
                plan = {"execution": "parallel", "max_parallel": 3}
                self.assertEqual(exercise.client.tool.call_args_list, [
                    call("start_workflow", request="Inspect only the fixture's registered sources.", **expected,
                         options={**plan, "reviewers": [document_reviewer, connector_reviewer, sentinel_reviewer]}),
                    call("start_workflow", request="Check independent work when one source is absent.", **expected,
                         options={**plan, "reviewers": [sentinel_reviewer, {**connector_reviewer, "integrations": [absent]}]}),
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

    def test_missing_source_requires_independent_completed_receipt(self):
        independent = {"id": "independent", "complete": True, "evidence": "receipt"}
        missing = {"id": "connector", "report": {"integration_status": "missing"}}
        status = {"state": "blocked", "result": {"report": {"tasks": [independent, missing]}}}
        native = {"receipt": {"assignment": "independent", "status": "completed"}}
        self.assertEqual(verify_missing_source(status, native)["independent"], "complete")
        independent["complete"] = False
        with self.assertRaisesRegex(FixtureError, "complete native result"):
            verify_missing_source(status, native)
        independent["complete"] = True
        native["receipt"]["status"] = "failed"
        with self.assertRaisesRegex(FixtureError, "complete native result"):
            verify_missing_source(status, native)

    def test_source_changes_block_only_the_retained_consumer(self):
        native = {key: {"assignment": key, "status": "completed"} for key in ("document", "connector", "independent")}
        untouched = [{"id": key, "complete": True, "reused": True} for key in ("connector", "independent")]
        changed = {"id": "document", "error": "needs-refresh"}
        status = {"state": "blocked", "result": {"report": {"tasks": [changed, *untouched]}}}
        self.assertEqual(verify_source_change(status, native, native, "document", "needs-refresh")["connector"], "reused")
        with self.assertRaisesRegex(FixtureError, "its own retained assignment"):
            verify_source_change(status, native, native, "connector", "permission-denied")
        with self.assertRaisesRegex(FixtureError, "without replacement native work"):
            verify_source_change(status, native, {}, "document", "needs-refresh")
        baseline = {"native": native, "documentation": ["old"], "document_assignment": "document",
                    "connector_assignment": "connector", "independent_assignment": "independent"}
        refreshed = {"id": "document", "complete": True, "evidence": "fresh", "integration_evidence": [
            {"proof": {"documentation_proof": "new"}}]}
        status = {"state": "succeeded", "result": {"report": {"tasks": [refreshed, *untouched]}}}
        after = {**native, "fresh": {"assignment": "document", "status": "completed"}}
        self.assertEqual(verify_document_retry(baseline, status, after), ["new"])
        after["fresh"]["assignment"] = "independent"
        with self.assertRaisesRegex(FixtureError, "attributable replacement"):
            verify_document_retry(baseline, status, after)



if __name__ == "__main__":
    unittest.main()
