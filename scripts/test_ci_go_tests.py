#!/usr/bin/env python3
"""Exercise CI coverage accounting against an isolated, bounded Go fixture.

Run from any directory with --report-dir pointing to a new evidence directory.
No Go command discovers or executes tests in the enclosing repository.
"""
import argparse
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from unittest.mock import patch


def check(report_dir):
    script = Path(__file__).resolve().with_name("ci-go-tests.py")
    spec = importlib.util.spec_from_file_location("ci_go_tests", script)
    runner = importlib.util.module_from_spec(spec)
    sys.dont_write_bytecode = True
    spec.loader.exec_module(runner)
    report_dir = Path(report_dir).resolve()
    report_dir.mkdir(parents=True, exist_ok=False)
    original_cwd = Path.cwd()
    original_wait = subprocess.Popen.wait

    def bounded_wait(process, timeout=None):
        # Fixture-only wall bound. The runner kills and joins its command's
        # process group before the temporary module can be removed.
        return original_wait(process, timeout=min(timeout, 30) if timeout is not None else None)

    profiles = {
        "race": (["-race", "-count=1", "-timeout=240s", "-parallel=8"], 240),
        "nonrace": (["-count=1", "-timeout=120s"], 120),
        "darwin-race": (["-race", "-count=1", "-timeout=600s", "-parallel=3", "-p=1"], 600),
    }
    expected_profiles = {"race": "linux-race", "nonrace": "linux-nonrace", "darwin-race": "darwin-race"}
    manifests = {}
    with tempfile.TemporaryDirectory(prefix="ci-go-coverage-") as temporary:
        fixture = Path(temporary) / "module"
        shutil.copytree(script.parent / "testdata/ci-go-fixture", fixture)
        isolated = (
            "TestProjectExecutionNativeCargoSmoke",
            "TestInitialPublicationOneShotTerminalAndAncillaryStops",
            "TestFeedbackFinalizersRepairAllLocationsAndPublish",
            "TestFeedbackFinalizersRecoverLostReplyWithoutResend",
            "TestFeedbackFinalizersScopedCodeAndFeedbackRefresh",
            "TestFeedbackFinalizersChangedFeedbackRefreshKeepsScopedSiblings",
            "TestFeedbackFinalizersRebindRepliesAfterMetadataChange",
            "TestFeedbackFinalizersMetadataRefreshKeepsUnchangedReply",
            "TestFeedbackFinalizersRebindRepliesAfterUnrelatedCommit",
    "TestFeedbackFinalizersDecisionOnlyRefreshKeepsScopedSibling",
    "TestFeedbackFinalizersPreserveExternalDescriptionSections",
            "TestInitialPublicationCompatibleMovementAndOriginalAttribution",
            "TestInitialPublicationUnsentRetirementAfterMovement",
            "TestFixCyclesFindingAfterSelectedEditReachesRepair",
            "TestFixCyclesPublicationRecoveryPrepared",
    "TestFixCyclesPublicationRecoveryPreparedAdvanced",
    "TestFixCyclesPublicationRecoveryPublished",
    "TestFixCyclesPublicationRecoveryLeaseRejected",
            "TestMalformedLifecycleHistoryRefusesManagerResumeBeforeSDKPreparation",
            "TestCIRerunUsesActualAttemptAndWaitsWithoutEditing",
            "TestFixCyclesPublishesBeforeNextSelectedSourceOwner",
            "TestFixCyclesDismissedFindingRetainsRequiredFailure",
            "TestDevelopmentAcceptanceSmallBugLocalAndCI",
            "TestDevelopmentReadinessRecoversAndRedraftsOnExternalPush",
            "TestDevelopmentReadinessChecksPublishedLocalRepair",
            "TestDevelopmentReadinessHeadMovesDuringMarkReady",
            "TestDevelopmentReadinessRequiresNewScopedAnswerAfterHeadChange",
            "TestDevelopmentReadinessRedraftsStaleHeadWhileSetupBlocksWork",
            "TestDevelopmentReadinessRetainsSelectedLocalSuiteBeforePush",
            "TestDevelopmentReadinessRetainsObservedCheckBeforeFirstMark",
            "TestFixCyclesHistoricalReviewCannotCompleteIteration",
            "TestFixCyclePublicationUsesCurrentReviewedHead",
            "TestFixCyclesHistoricalFindingsRepairAndResume",
            "TestFixCyclesInterruptedRepairKeepsIdentity",
            "TestFixCyclesExhaustOriginalReviewBudget",
            "TestFixCyclesRelevantRefreshRetainsScopedSibling",
            "TestFixCyclesMalformedVerifierConcernsBlockRepair",
            "TestFixCyclesAlternateRouteRetainsOuterRevisionPin",
            "TestCIRemoteFormattingUsesManagedEffectsAndNewHeadCI",
            "TestDevelopmentDraftSelectedValidationRemainsControllerOwned",
            "TestDevelopmentHeldCapabilityStopsAfterTerminalRestoration",
            "TestCIRepairUnknownDiagnosisBlocksEdits",
            "TestCIRepairRetainsAndExhaustsOriginalRoundBudget",
            "TestCIRepairDevelopmentBudgetSurvivesReopenAndNewFailedHead",
            "TestCIRepairPendingPushReconcilesWithoutRepeatingRepair",
            "TestCIRepairPublishesSupportedLargeSource",
            "TestCIRepairDistinctWorkflowsMayShareFailedJobName",
            "TestCIRepairReconcilesCompatiblePushBeforeReadback",
            "TestCIRepairNativeLeaseRejectionRecoversWithoutResend",
            "TestCIRepairCallbackGitFailureRetiresManagedJob",
            "TestDevelopmentImplementationSingleSlotNonemptySemanticCatalog",
            "TestInitialPublicationRecoveryRevalidatesImplementationSelections",
            "TestManagedImplementationRestrictiveUmask",
        )
        # The plan assertions below cover every named exception. The subprocess
        # checks need an early group and a representative isolated parent.
        fixture_parents = isolated[:2]
        source = 'package workflow\nimport "testing"\n'
        for name in fixture_parents:
            source += 'func ' + name + '(t *testing.T) { for _, name := range []string{"first", "second"} { t.Run(name, func(t *testing.T) { if Value() != 1 { t.Fatal("value") } }) } }\n'
        (fixture / "internal/workflow/isolated_test.go").write_text(source)
        try:
            os.chdir(fixture)
            for profile, (args, timeout) in profiles.items():
                for kind in ("normal", "tagged", "command-failure"):
                    # These synthetic tests do no background work at exit.
                    # Avoid paying the race runtime's one-second exit delay
                    # for each small test binary the runner starts.
                    environment = dict(os.environ, GOMAXPROCS="2", GOFLAGS="", CI_PARTITION_FORCE_FAIL="",
                                       GORACE="atexit_sleep_ms=0")
                    if kind == "tagged":
                        environment["GOFLAGS"] = "-tags=ci_partition_fixture"
                    if kind == "command-failure":
                        environment["CI_PARTITION_FORCE_FAIL"] = "1"
                    observed_waits = []
                    def profile_wait(process, timeout=None):
                        if timeout is not None:
                            observed_waits.append(timeout)
                        return bounded_wait(process, timeout)
                    target_size = 48 if profile == "nonrace" else 12
                    cli = [str(script), "--report-dir", str(report_dir / profile / kind)]
                    if profile != "nonrace":
                        cli.extend(["--target-size", str(target_size)])
                    cli.extend(["--", *args])
                    with patch.dict(os.environ, environment, clear=True), patch.object(subprocess.Popen, "wait", profile_wait), patch.object(sys, "argv", cli):
                        code = runner.main()
                    manifest = json.loads((report_dir / profile / kind / "manifest.json").read_text())
                    manifests[profile + "/" + kind] = manifest
                    assert manifest["args"] == args and manifest["per_command_timeout_seconds"] == timeout
                    assert manifest["race"] == (profile != "nonrace")
                    assert manifest["profile"] == expected_profiles[profile]
                    assert manifest["target_size"] == target_size
                    if profile == "darwin-race":
                        assert all(len(group) == 1 for group in manifest["plan"])
                    else:
                        assert any(len(group) > 1 for group in manifest["plan"])
                    assert observed_waits and all(bound == timeout for bound in observed_waits)
                    assert manifest["commands"][0]["argv"] == ["go", "list", *(["-race"] if profile != "nonrace" else []), "-json", "./..."]
                    if kind == "command-failure":
                        assert code != 0 and not manifest["complete"] and manifest["state"] == "failed"
                        assert any(command["exit"] != 0 for command in manifest["commands"])
                        continue
                    assert code == 0 and manifest["complete"] and manifest["state"] == "passed"
                    names = manifest["inventory"]["example.invalid/ci-fixture/internal/workflow"]
                    assert "Example" in names and "FuzzRoundTrip" in names
                    split = "example.invalid/ci-fixture/internal/workflow"
                    assert manifest["plan"][0] == {split: ["TestProjectExecutionNativeCargoSmoke"]}
                    for name in fixture_parents:
                        assert sum(group == {split: [name]} for group in manifest["plan"]) == 1, (name, manifest["plan"])
                        commands = [command for command in manifest["commands"] if "-run=^(?:" + name + ")$" in command["argv"]]
                        assert len(commands) == 1, (name, commands)
                    assert ("TestLinuxPlatform" in names) == (os.uname().sysname == "Linux")
                    assert "TestWindowsPlatform" not in names
                    assert ("TestOptinTag" in names) == (kind == "tagged")
                    assert manifest["inventory"]["example.invalid/ci-fixture/empty"] == []
                    dispositions = [row for result in manifest["results"] for row in result["dispositions"]]
                    assert any(row["test"] == "TestSkipped" and row["action"] == "skip" for row in dispositions)
                    for name in ("TestDynamic/first", "TestDynamic/second", "FuzzRoundTrip/seed#0", "FuzzRoundTrip/seed#1", *[parent + "/" + child for parent in fixture_parents for child in ("first", "second")]):
                        assert sum(row["test"] == name and row["action"] == "run" for row in dispositions) == 1
                        assert sum(row["test"] == name and row["action"] == "pass" for row in dispositions) == 1

            target, shard_count = "fixture-nonrace", 4
            shards = report_dir / "shards"
            baseline = manifests["nonrace/normal"]
            with patch.dict(os.environ, {"GOMAXPROCS": "2", "GOFLAGS": "", "CI_PARTITION_FORCE_FAIL": ""}), patch.object(subprocess.Popen, "wait", bounded_wait):
                for index in range(shard_count):
                    directory = shards / f"go-test-manifest-{target}-{index}"
                    args, _ = profiles["nonrace"]
                    cli = [str(script), "--report-dir", str(directory), "--shard-index", str(index),
                           "--shard-count", str(shard_count), "--", *args]
                    with patch.object(sys, "argv", cli):
                        assert runner.main() == 0
                    shard = json.loads((directory / "manifest.json").read_text())
                    # Go can interleave event order differently across processes.
                    assert ([row["top_level_runs"] for row in shard["results"]]
                            == [baseline["results"][group]["top_level_runs"]
                                for group in shard["assignment"][index]])
                    assert shard["assignment"] == runner.assign_shards(baseline["plan"], shard_count)
            verify_cli = [str(script), "--verify-shards", str(shards), "--shard-count", str(shard_count), "--", target]
            coverage = fixture / "coverage.json"
            with patch.object(sys, "argv", verify_cli[:-2] + ["--coverage", str(coverage), "--", target]):
                for name, expected in (("TestDynamic", 0), ("TestSkipped", 1), ("TestMissing", 1)):
                    coverage.write_text(json.dumps({"skill": {"acceptanceTests": ["internal/workflow." + name]}}))
                    assert runner.main() == expected
            with patch.object(sys, "argv", verify_cli):
                assert runner.main() == 0
                manifest_path = shards / f"go-test-manifest-{target}-1" / "manifest.json"
                original = manifest_path.read_text()
                for key, invalid in (("shard", {"index": 0, "count": shard_count}),
                                     ("results", []), ("inventory", {}), ("assignment", [])):
                    changed = json.loads(original)
                    changed[key] = invalid
                    manifest_path.write_text(json.dumps(changed))
                    assert runner.main() == 1
                # A valid global partition changed on just one sibling is also
                # inconsistent evidence; missing assignment is not legacy reuse.
                changed = json.loads(original)
                changed["assignment"] = changed["assignment"][1:] + changed["assignment"][:1]
                manifest_path.write_text(json.dumps(changed))
                assert runner.main() == 1
                changed = json.loads(original)
                del changed["assignment"]
                manifest_path.write_text(json.dumps(changed))
                assert runner.main() == 1
                manifest_path.unlink()
                assert runner.main() == 1
                manifest_path.write_text(original)
                # Even a mutually consistent, complete reassignment must match
                # the checked-in deterministic scheduler, not caller-provided
                # runner ownership. Keep Cargo on zero to isolate that guard.
                paths = sorted(shards.glob("*/manifest.json"))
                originals = {path: path.read_text() for path in paths}
                changed_assignment = copy.deepcopy(json.loads(original)["assignment"])
                changed_assignment[1], changed_assignment[2] = changed_assignment[2], changed_assignment[1]
                for path in paths:
                    changed = json.loads(originals[path])
                    changed["assignment"] = changed_assignment
                    changed["results"] = [baseline["results"][group]
                                          for group in changed_assignment[changed["shard"]["index"]]]
                    path.write_text(json.dumps(changed))
                assert runner.main() == 1
                for path, text in originals.items():
                    path.write_text(text)
        finally:
            os.chdir(original_cwd)

    # Unknown/absent heavy parents never create synthetic test commands.
    absent = {"example.invalid/rest": [], "example.invalid/workflow": ["TestOrdinary"]}
    assert runner.make_plan(absent, "example.invalid/workflow", 48) == [{"example.invalid/rest": []}, {"example.invalid/workflow": ["TestOrdinary"]}]
    partial = {"example.invalid/workflow": [isolated[1], "TestOrdinary"]}
    assert runner.make_plan(partial, "example.invalid/workflow", 48) == [{"example.invalid/workflow": [isolated[1]]}, {"example.invalid/workflow": ["TestOrdinary"]}]
    early = {"example.invalid/rest": [], "example.invalid/workflow": [isolated[0], "TestOrdinary"]}
    assert runner.make_plan(early, "example.invalid/workflow", 48) == [{"example.invalid/workflow": [isolated[0]]}, {"example.invalid/rest": []}, {"example.invalid/workflow": ["TestOrdinary"]}]
    only_isolated = {"example.invalid/workflow": list(isolated)}
    assert runner.make_plan(only_isolated, "example.invalid/workflow", 48) == [{"example.invalid/workflow": [name]} for name in isolated]
    empty = {"example.invalid/workflow": []}
    assert runner.make_plan(empty, "example.invalid/workflow", 48) == [{"example.invalid/workflow": []}]
    for size in (12, 24, 48):
        catalog = {"example.invalid/workflow": [*isolated, *["TestOrdinary%d" % n for n in range(201)]]}
        plan = runner.make_plan(catalog, "example.invalid/workflow", size)
        assert all(len(group["example.invalid/workflow"]) <= size for group in plan)
        assert plan[:len(isolated)] == [{"example.invalid/workflow": [name]} for name in isolated]
        runner.validate_assignment(catalog, plan)
        # Release, main and PR matrices must each cover the entire plan.
        for count in (4, 8, 10):
            shards = runner.assign_shards(plan, count)
            assert len(shards) == count and shards[0][0] == 0
            runner.validate_assignment(catalog, [plan[i] for shard in shards for i in shard])

    # Durations affect only runner ownership of the same complete groups. A
    # deliberately uneven example proves the scheduling improvement rather
    # than merely restating the implementation's chosen assignment.
    package = "example.invalid/workflow"
    times = [4, 40, 35, 30, 25, 20, 15, 10, 5]
    names = [isolated[0], *["TestTimed%d" % index for index in range(1, len(times))]]
    timed_plan = [{package: [name]} for name in names]
    hints = {"default_seconds": 5, "packages": {}, "tests": {package: dict(zip(names, times))}}
    assignment = runner.assign_shards(timed_plan, 3, hints)
    assert assignment == runner.assign_shards(timed_plan, 3, hints)
    assert assignment[0][0] == 0
    assert max(sum(times[index] for index in shard) for shard in assignment) < max(sum(times[index] for index in range(shard, len(times), 3)) for shard in range(3))
    assert runner.assign_shards(timed_plan, 1, hints) == [list(range(len(timed_plan)))]
    # Stale names and unknown packages use one stable fallback, including an
    # empty-test package. Extra runners may own no groups and still reconcile.
    unknown = [{"new/package": ["TestNew"]}, {"new/empty": []}, {package: ["TestUnmeasured"]}]
    assert runner.assign_shards(unknown, 2, hints) == [[0, 2], [1]]
    assert runner.assign_shards(unknown, 5, hints) == [[0], [1], [2], [], []]
    assert runner.assign_shards([], 2, hints) == [[], []]
    # Package hints also schedule the existing combined non-workflow command;
    # a top-level test hint takes precedence for a single-test command.
    package_hints = {"default_seconds": 1, "packages": {"slow/package": 20},
                     "tests": {"slow/package": {"TestFast": 2}}}
    package_plan = [{"fast/package": ["TestA"]}, {"slow/package": [], "other/package": []},
                    {"slow/package": ["TestFast"]}]
    assert runner.assign_shards(package_plan, 2, package_hints) == [[1], [0, 2]]
    rejected_assignments = []
    for name, invalid in (
        ("missing-shard", assignment[:-1]),
        ("duplicate-group", [assignment[0] + [0], *assignment[1:]]),
        ("missing-group", [assignment[0][1:], *assignment[1:]]),
        ("negative-index", [[-1], *assignment[1:]]),
        ("unknown-index", [[len(timed_plan)], *assignment[1:]]),
        ("boolean-index", [[True], *assignment[1:]]),
        ("fractional-index", [[1.0], *assignment[1:]]),
        ("wrong-cargo-shard", assignment[1:] + assignment[:1]),
        ("cargo-not-first", [list(reversed(assignment[0])), *assignment[1:]]),
    ):
        try:
            runner.validate_shard_assignment(timed_plan, invalid, 3)
        except runner.CoverageError:
            rejected_assignments.append(name)
        else:
            raise AssertionError(name + " assignment unexpectedly accepted")
    rejected_cases = []

    def rejected(name, function):
        try:
            function()
        except runner.CoverageError as error:
            rejected_cases.append({"case": profile + "/" + name, "error": str(error)})
            return
        raise AssertionError(name + " unexpectedly accepted")

    for profile in profiles:
        normal = manifests[profile + "/normal"]
        catalog, plan = normal["inventory"], normal["plan"]
        missing = copy.deepcopy(plan)
        missing[-1][next(iter(missing[-1]))].pop()
        rejected("missing-assignment", lambda: runner.validate_assignment(catalog, missing))
        duplicate = copy.deepcopy(plan)
        duplicate_names = duplicate[-1][next(iter(duplicate[-1]))]
        duplicate_names.append(duplicate_names[0])
        rejected("duplicate-assignment", lambda: runner.validate_assignment(catalog, duplicate))
        expected = plan[-1]
        last = [command for command in normal["commands"] if any(arg.startswith("-run=") for arg in command["argv"])][-1]
        events = list(runner.events(last["log"]))
        run = next(i for i, row in enumerate(events) if row.get("Action") == "run" and row.get("Test") and "/" not in row["Test"])
        terminal = next(i for i, row in enumerate(events) if row.get("Action") in ("pass", "skip") and row.get("Test") and "/" not in row["Test"])
        rejected("missing-run", lambda: runner.validate_execution(expected, events[:run] + events[run + 1:]))
        rejected("duplicate-run", lambda: runner.validate_execution(expected, events + [events[run]]))
        rejected("missing-terminal", lambda: runner.validate_execution(expected, events[:terminal] + events[terminal + 1:]))
        rejected("duplicate-terminal", lambda: runner.validate_execution(expected, events + [events[terminal]]))
        rejected("missing-package", lambda: runner.validate_execution(expected, [row for row in events if row.get("Test") or row.get("Action") not in ("pass", "skip")]))
    rejected_profiles = []

    def rejected_profile(name, args, ambient=""):
        destination = report_dir / "rejected" / name
        with patch.dict(os.environ, {"GOFLAGS": ambient}), patch.object(subprocess, "Popen", side_effect=AssertionError("invalid profile dispatched a command")):
            try:
                runner.run_ci(destination, args)
            except runner.CoverageError as error:
                rejected_profiles.append({"case": name, "args": args, "GOFLAGS": ambient, "error": str(error)})
            else:
                raise AssertionError("invalid profile admitted: " + name)
            with patch.object(sys, "argv", [str(script), "--report-dir", str(destination), "--", *args]):
                assert runner.main() == 1
        assert not destination.exists()

    bad_args = {
        "empty": [], "missing-value": ["-count=1", "-timeout"],
        "nonrace-240": ["-count=1", "-timeout=240s"],
        "race-120": ["-race", "-count=1", "-timeout=120s", "-parallel=8"],
        "nonrace-parallel": [*profiles["nonrace"][0], "-parallel=8"],
        "race-missing-parallel": ["-race", "-count=1", "-timeout=240s"],
        "race-false": [*profiles["nonrace"][0], "-race=false"],
        "count-two": ["-count=2", "-timeout=120s"],
        "duplicate-count": [*profiles["nonrace"][0], "-count=1"],
        "explicit-filter": [*profiles["nonrace"][0], "-run=TestRoot"],
        "darwin-missing-package-bound": ["-race", "-count=1", "-timeout=600s", "-parallel=3"],
        "darwin-package-parallel": ["-race", "-count=1", "-timeout=600s", "-parallel=3", "-p=2"],
        "darwin-test-parallel": ["-race", "-count=1", "-timeout=600s", "-parallel=8", "-p=1"],
        "darwin-duplicate-package-bound": [*profiles["darwin-race"][0], "-p=1"],
    }
    for name, args in bad_args.items():
        rejected_profile(name, args)
    for profile, (args, _) in profiles.items():
        for flag in ("-race", "-race=false", "-race=true", "-run=TestRoot", "-skip=TestRoot", "-list=.",
                     "-fuzz=FuzzRoundTrip", "-short", "-bench=.", "-count=2", "-timeout=1s", "-parallel=2",
                     "-cpu=1,2", "-shuffle=on", "-test.run=TestRoot", "-p=2"):
            rejected_profile(profile + "-ambient-" + flag.split("=", 1)[0].lstrip("-") + ("-" + flag.split("=", 1)[1] if flag.startswith("-race=") else ""), args, flag)

    result = {"runner_sha256": hashlib.sha256(script.read_bytes()).hexdigest(), "fixture_command_wall_bound_seconds": 30, "isolated_whole_parents": list(isolated),
              "plan_edge_cases": ["absent", "partial", "early-before-other-packages", "only-isolated", "empty", "remainder-12", "remainder-24", "remainder-48"],
              "sharded_coverage": {"count": shard_count, "rejected": ["identity", "results", "inventory", "assignment", "missing"],
                                   "rejected_assignments": rejected_assignments},
              "runs": {kind: {"state": manifest["state"], "complete": manifest["complete"]} for kind, manifest in manifests.items()},
              "rejected_coverage_mutations": rejected_cases, "rejected_profiles": rejected_profiles}
    (report_dir / "fixture-proof.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--report-dir", required=True)
    check(parser.parse_args().report_dir)
