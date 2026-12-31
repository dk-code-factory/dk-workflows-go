#!/usr/bin/env python3
"""Run the complete CI Go inventory with bounded workflow and package commands."""
import argparse
from collections import Counter
import hashlib
import json
import math
import os
from pathlib import Path
import re
import shlex
import signal
import subprocess
import sys
import time


class CoverageError(RuntimeError):
    pass


def objects(text):
    decoder = json.JSONDecoder()
    while text.strip():
        text = text.lstrip()
        item, end = decoder.raw_decode(text)
        yield item
        text = text[end:]


def validate_assignment(catalog, plan):
    expected = Counter((package, name) for package, names in catalog.items() for name in names)
    assigned = Counter((package, name) for group in plan for package, names in group.items() for name in names)
    if assigned != expected or any(count != 1 for count in assigned.values()):
        raise CoverageError("missing/duplicate test assignment")
    assigned_packages = Counter(package for group in plan for package in group)
    if set(assigned_packages) != set(catalog):
        raise CoverageError("missing/unknown package assignment")
    for package, names in catalog.items():
        if not names and assigned_packages[package] != 1:
            raise CoverageError("empty-test package must execute once")


def make_plan(catalog, split_package, target_size):
    rest = {package: names for package, names in catalog.items() if package != split_package}
    # The bounded native Cargo probe observed actual Cargo/compiler folio waits
    # late in the Go/source workload. Run it once before those runtime fixtures;
    # this schedules the real compilation, without warming or retrying it.
    early = ("TestProjectExecutionNativeCargoSmoke",)
    plan = [{split_package: [name]} for name in early if name in catalog[split_package]]
    if rest:
        plan.append(rest)
    isolated = (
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
        "TestKnownFlakeRerunWaitsForSuccessfulCurrentAttempt",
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
        "TestDevelopmentReadinessRedraftsOnConfirmedIntegrationDrift",
        "TestDevelopmentLocalReadinessRefreshesValidationOnDocumentationDrift",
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
    # Multi-round repair parents and measured long source/CI fixtures need
    # separate commands to retain their observation margins when other native
    # fixtures run. Sequential source preludes also exhausted shared race shards.
    # Retain each whole parent/subtest under the same command and runtime bounds.
    names = [name for name in catalog[split_package] if name not in (*early, *isolated)]
    plan.extend({split_package: [name]} for name in isolated if name in catalog[split_package])
    if names or not catalog[split_package]:
        count = max(1, math.ceil(len(names) / target_size))
        plan.extend({split_package: names[index::count]} for index in range(count))
    validate_assignment(catalog, plan)
    return plan


def duration_hints():
    hints = json.loads(Path(__file__).with_name("ci-test-durations.json").read_text())
    values = [hints["default_seconds"], *hints["packages"].values(),
              *(seconds for tests in hints["tests"].values() for seconds in tests.values())]
    if any(type(value) not in (int, float) or not math.isfinite(value) or value <= 0
           for value in values):
        raise CoverageError("invalid CI duration hint")
    return hints


def cargo_group(plan):
    return next((index for index, group in enumerate(plan)
                 if any(names == ["TestProjectExecutionNativeCargoSmoke"]
                        for names in group.values())), None)


def validate_shard_assignment(plan, assignment, shard_count):
    if (type(shard_count) is not int or shard_count < 1 or not isinstance(assignment, list)
            or len(assignment) != shard_count or any(not isinstance(indices, list) for indices in assignment)):
        raise CoverageError("invalid shard assignment")
    indices = [index for shard in assignment for index in shard]
    if any(type(index) is not int or not 0 <= index < len(plan) for index in indices):
        raise CoverageError("invalid shard group index")
    if Counter(indices) != Counter(range(len(plan))):
        raise CoverageError("missing/duplicate shard group assignment")
    early = cargo_group(plan)
    if early is not None and (not assignment[0] or assignment[0][0] != early):
        raise CoverageError("Cargo probe must run first on shard zero")


def assign_shards(plan, shard_count, hints=None):
    # Hints only choose which runner owns an existing whole group. Discovery,
    # group boundaries and exact-once execution remain authoritative.
    if type(shard_count) is not int or shard_count < 1:
        raise CoverageError("invalid shard count")
    hints = duration_hints() if hints is None else hints

    def seconds(group):
        estimates = []
        for package, names in group.items():
            estimate = hints["packages"].get(package, hints["default_seconds"])
            if len(names) == 1:
                estimate = hints["tests"].get(package, {}).get(names[0], estimate)
            estimates.append(estimate)
        return max(estimates, default=hints["default_seconds"])

    costs = [seconds(group) for group in plan]
    assignment = [[] for _ in range(shard_count)]
    loads = [0.0] * shard_count
    early = cargo_group(plan)
    if early is not None:
        assignment[0].append(early)
        loads[0] = costs[early]
    for index in sorted((index for index in range(len(plan)) if index != early),
                        key=lambda index: (-costs[index], index)):
        shard = min(range(shard_count), key=lambda shard: (loads[shard], shard))
        assignment[shard].append(index)
        loads[shard] += costs[index]
    # Retain the established command ordering within each runner, especially
    # the real Cargo probe's position before other runtime fixtures.
    for indices in assignment:
        indices.sort(key=lambda index: (index != early, index))
    validate_shard_assignment(plan, assignment, shard_count)
    return assignment


def events(log):
    for line in Path(log).read_text().splitlines():
        if not line.strip():
            continue
        yield json.loads(line)


def validate_execution(expected, rows):
    runs = Counter()
    terminals = Counter()
    package_terminals = {}
    dispositions = []
    for event in rows:
        package, name, action = event.get("Package"), event.get("Test"), event.get("Action")
        if name and action in ("run", "pass", "skip", "fail"):
            dispositions.append({"package": package, "test": name, "action": action})
        if name and "/" not in name:
            if action == "run":
                runs[(package, name)] += 1
            elif action in ("pass", "skip", "fail"):
                terminals[(package, name)] += 1
        if not name and action in ("pass", "skip", "fail"):
            if package in package_terminals:
                raise CoverageError("duplicate package terminal")
            package_terminals[package] = action
    wanted = Counter((package, name) for package, names in expected.items() for name in names)
    if runs != wanted or terminals != wanted:
        raise CoverageError("missing/duplicate/unassigned test execution or terminal")
    if set(package_terminals) != set(expected) or any(state == "fail" for state in package_terminals.values()):
        raise CoverageError("missing/failed package terminal")
    if any(row["action"] == "fail" for row in dispositions):
        raise CoverageError("failed test disposition")
    return {"top_level_runs": [{"package": p, "test": n} for p, n in sorted(runs)],
            "dispositions": dispositions, "package_terminals": package_terminals}


def validated_profile(args):
    # Only the audited Linux and native macOS flag bundles may reach execution.
    # The nonrace bundle applies to Go 1.22 x86 and stable ARM; it does not
    # identify a Go version or architecture. Actual provenance is in CI logs.
    # Normalization accepts the workflow's separated timeout argument without
    # accepting extra flags, duplicate controls or a mismatched race mode.
    normalized = []
    index = 0
    while index < len(args):
        token = args[index]
        if token in ("-count", "-timeout", "-parallel", "-p"):
            index += 1
            if index == len(args):
                raise CoverageError("missing CI test control value")
            token += "=" + args[index]
        normalized.append(token)
        index += 1
    profiles = {
        "linux-race": (["-race", "-count=1", "-timeout=240s", "-parallel=8"], True, 240),
        "linux-nonrace": (["-count=1", "-timeout=120s"], False, 120),
        "darwin-race": (["-race", "-count=1", "-timeout=600s", "-parallel=3", "-p=1"], True, 600),
    }
    selected = next(((name, race, timeout) for name, (flags, race, timeout) in profiles.items()
                     if sorted(normalized) == sorted(flags)), None)
    if selected is None:
        raise CoverageError("unsupported CI test controls")
    forbidden = {"-run", "-skip", "-list", "-fuzz", "-fuzztime", "-fuzzminimizetime",
                 "-short", "-bench", "-benchtime", "-count", "-timeout", "-parallel", "-p",
                 "-race", "-cpu", "-shuffle", "-failfast", "-json", "-vet",
                 "-cover", "-covermode", "-coverpkg"}
    for flag in shlex.split(os.environ.get("GOFLAGS", "")):
        name = flag.split("=", 1)[0].replace("-test.", "-", 1)
        if name in forbidden:
            raise CoverageError("ambient Go test filter/control")
    return selected


def validate_results(plan, results):
    if len(plan) != len(results):
        raise CoverageError("missing/extra Go test command results")
    for group, result in zip(plan, results):
        expected = Counter((package, name) for package, names in group.items() for name in names)
        actual = Counter((row["package"], row["test"]) for row in result["top_level_runs"])
        if actual != expected or set(result["package_terminals"]) != set(group):
            raise CoverageError("final missing/duplicate coverage")


def verify_compatibility(manifests, coverage):
    module = next(line.split()[1] for line in Path("go.mod").read_text().splitlines()
                  if line.startswith("module "))
    required = {f"{module}/{test}" for item in json.loads(coverage.read_text()).values()
                for test in item.get("acceptanceTests", [])}
    passed = {row["package"] + "." + row["test"]
              for shard in manifests for result in shard["results"]
              for row in result["dispositions"] if row["action"] == "pass"}
    if not required or required - passed:
        raise CoverageError(f"missing passing compatibility tests: {sorted(required - passed)}")


def verify_shards(report_dir, targets, shard_count, coverage=None):
    for target in targets:
        manifests = [
            json.loads((report_dir / f"go-test-manifest-{target}-{index}" / "manifest.json").read_text())
            for index in range(shard_count)
        ]
        reference = manifests[0]
        plan = reference["plan"]
        validate_assignment(reference["inventory"], plan)
        assignment = reference["assignment"]
        validate_shard_assignment(plan, assignment, shard_count)
        if assignment != assign_shards(plan, shard_count):
            raise CoverageError(f"{target}: unexpected shard assignment")
        for index, shard in enumerate(manifests):
            if shard["state"] != "passed" or not shard["complete"]:
                raise CoverageError(f"{target}: incomplete shard {index}")
            if shard["shard"] != {"index": index, "count": shard_count}:
                raise CoverageError(f"{target}: wrong shard identity for shard {index}")
            for key in ("inventory", "plan", "assignment", "profile", "args", "target_size"):
                if shard[key] != reference[key]:
                    raise CoverageError(f"{target}: mismatched {key} in shard {index}")
            validate_results([plan[group] for group in assignment[index]], shard["results"])
        if coverage and target == targets[0]:
            verify_compatibility(manifests, coverage)
        print(f"CI Go coverage complete: {target}, {len(plan)} groups across {shard_count} shards",
              flush=True)


def run_ci(report_dir, args, target_size=48, shard_index=0, shard_count=1):
    if target_size < 1:
        raise CoverageError("invalid partition size")
    if not 0 <= shard_index < shard_count:
        raise CoverageError("invalid shard index or count")
    profile, race, command_timeout = validated_profile(args)
    report_dir = Path(report_dir)
    report_dir.mkdir(parents=True, exist_ok=True)
    if any(report_dir.iterdir()):
        raise CoverageError("refuse to overwrite CI evidence")
    report = {"schema": 1, "state": "discovering", "complete": False,
              "cwd": str(Path.cwd()), "args": args, "target_size": target_size,
              "profile": profile, "race": race,
              "shard": {"index": shard_index, "count": shard_count},
              "per_command_timeout_seconds": command_timeout, "commands": []}
    manifest = report_dir / "manifest.json"

    def save():
        temporary = manifest.with_suffix(".tmp")
        temporary.write_text(json.dumps(report, indent=2) + "\n")
        temporary.replace(manifest)

    def command(argv):
        number = len(report["commands"])
        log = report_dir / ("command-%03d.jsonl" % number)
        print("CI Go command: " + shlex.join(argv), flush=True)
        started = time.monotonic()
        with log.open("w") as output:
            process = subprocess.Popen(argv, stdout=output, stderr=subprocess.STDOUT, start_new_session=True)
            timed_out = False
            try:
                code = process.wait(timeout=command_timeout)
            except subprocess.TimeoutExpired:
                timed_out = True
                os.killpg(process.pid, signal.SIGKILL)
                code = process.wait()
        row = {"argv": argv, "exit": code, "timed_out": timed_out,
               "elapsed_seconds": time.monotonic() - started, "log": str(log),
               "sha256": hashlib.sha256(log.read_bytes()).hexdigest()}
        report["commands"].append(row)
        save()
        return row

    save()
    try:
        listed = command(["go", "list", *(["-race"] if race else []), "-json", "./..."])
        if listed["exit"] != 0:
            raise CoverageError("Go package discovery failed")
        packages = list(objects(Path(listed["log"]).read_text()))
        imports = [package["ImportPath"] for package in packages]
        if not imports or len(imports) != len(set(imports)):
            raise CoverageError("empty/duplicate Go package inventory")
        split = [package["ImportPath"] for package in packages
                 if Path(package["Dir"]).resolve() == (Path.cwd() / "internal/workflow").resolve()]
        if len(split) != 1:
            raise CoverageError("workflow package identity unavailable")
        report["packages"] = [{"import_path": p["ImportPath"], "directory": p["Dir"]} for p in packages]
        discovery = command(["go", "test", "-json", *args, "-list=.", "./..."])
        if discovery["exit"] != 0:
            raise CoverageError("Go test discovery failed")
        catalog = {package: [] for package in imports}
        package_terminal = {}
        for event in events(discovery["log"]):
            package = event.get("Package")
            if event.get("Test") and event.get("Action") == "run":
                raise CoverageError("test executed during inventory discovery")
            if event.get("Action") == "output":
                for line in event.get("Output", "").splitlines():
                    if re.fullmatch(r"(?:Test|Example|Fuzz)\S*", line):
                        if package not in catalog or line in catalog[package]:
                            raise CoverageError("unknown/duplicate listed test")
                        catalog[package].append(line)
            if not event.get("Test") and event.get("Action") in ("pass", "skip", "fail"):
                if package in package_terminal:
                    raise CoverageError("duplicate inventory package terminal")
                package_terminal[package] = event["Action"]
        if set(package_terminal) != set(imports) or "fail" in package_terminal.values():
            raise CoverageError("incomplete Go package discovery dispositions")
        catalog = {package: sorted(names) for package, names in catalog.items()}
        plan = make_plan(catalog, split[0], target_size)
        if profile == "darwin-race":
            # Serial packages need separate command deadlines on native macOS.
            plan = [{package: names} for group in plan for package, names in sorted(group.items())]
            validate_assignment(catalog, plan)
        assignment = assign_shards(plan, shard_count)
        report.update(inventory=catalog, plan=plan, assignment=assignment, state="running", results=[])
        save()
        assigned = [plan[index] for index in assignment[shard_index]]
        for group in assigned:
            # Other packages run without a per-test filter. Every workflow top
            # level appears in one anchored alternative; all its subtests and
            # fuzz seeds retain the normal Go test execution semantics.
            names = group.get(split[0])
            selection = [] if names is None else ["-run=^(?:" + "|".join(re.escape(name) for name in names) + ")$"]
            if names == []:
                selection = ["-run=^$"]
            executed = command(["go", "test", "-json", *args, *selection, *sorted(group)])
            parsed = list(events(executed["log"]))
            executed["observed_dispositions"] = [{k: event[k] for k in ("Package", "Test", "Action") if k in event}
                                                  for event in parsed if event.get("Action") in ("run", "pass", "skip", "fail")]
            save()
            if executed["exit"] != 0:
                raise CoverageError("Go test command failed; coverage incomplete")
            result = validate_execution(group, parsed)
            report["results"].append(result)
            save()
        validate_results(assigned, report["results"])
        report.update(state="passed", complete=True)
        save()
        test_count = sum(len(names) for group in assigned for names in group.values())
        print(f"CI Go shard {shard_index}/{shard_count} complete: "
              f"{len(assigned)} groups, {test_count} top-level tests/examples/fuzz targets")
        return 0
    except Exception as error:
        report.update(state="failed", complete=False, error=str(error))
        save()
        print("CI Go validation failed: " + str(error), file=sys.stderr)
        return 1


def main():
    parser = argparse.ArgumentParser()
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--report-dir")
    mode.add_argument("--verify-shards", type=Path)
    parser.add_argument("--coverage", type=Path, help="require passing upstream tests on the first target")
    parser.add_argument("--target-size", type=int, default=48)
    parser.add_argument("--shard-index", type=int, default=0)
    parser.add_argument("--shard-count", type=int, default=1)
    parser.add_argument("args", nargs=argparse.REMAINDER)
    options = parser.parse_args()
    args = options.args[1:] if options.args[:1] == ["--"] else options.args
    try:
        if options.verify_shards is not None:
            if not args or options.shard_count < 1:
                raise CoverageError("missing coverage targets or invalid shard count")
            verify_shards(options.verify_shards, args, options.shard_count, options.coverage)
            return 0
        return run_ci(options.report_dir, args, options.target_size,
                      options.shard_index, options.shard_count)
    except Exception as error:
        print("CI Go admission failed: " + str(error), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
