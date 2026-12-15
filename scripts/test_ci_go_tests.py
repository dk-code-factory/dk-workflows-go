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
import tempfile
from unittest.mock import patch


def check(report_dir):
    script = Path(__file__).resolve().with_name("ci-go-tests.py")
    spec = importlib.util.spec_from_file_location("ci_go_tests", script)
    runner = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(runner)
    report_dir = Path(report_dir).resolve()
    report_dir.mkdir(parents=True, exist_ok=False)
    original_cwd = Path.cwd()
    original_wait = subprocess.Popen.wait

    def bounded_wait(process, timeout=None):
        # Fixture-only wall bound. The runner kills and joins its command's
        # process group before the temporary module can be removed.
        return original_wait(process, timeout=min(timeout, 30) if timeout is not None else None)

    manifests = {}
    with tempfile.TemporaryDirectory(prefix="ci-go-coverage-") as temporary:
        fixture = Path(temporary) / "module"
        shutil.copytree(script.parent / "testdata/ci-go-fixture", fixture)
        try:
            os.chdir(fixture)
            for kind in ("normal", "tagged", "command-failure"):
                environment = dict(os.environ, GOMAXPROCS="2", GOFLAGS="", CI_PARTITION_FORCE_FAIL="")
                if kind == "tagged":
                    environment["GOFLAGS"] = "-tags=ci_partition_fixture"
                if kind == "command-failure":
                    environment["CI_PARTITION_FORCE_FAIL"] = "1"
                with patch.dict(os.environ, environment, clear=True), patch.object(subprocess.Popen, "wait", bounded_wait):
                    code = runner.run_ci(report_dir / kind, ["-race", "-count=1", "-timeout=240s", "-parallel=8"], target_size=2)
                manifest = json.loads((report_dir / kind / "manifest.json").read_text())
                manifests[kind] = manifest
                if kind == "command-failure":
                    assert code != 0 and not manifest["complete"] and manifest["state"] == "failed"
                    assert any(command["exit"] != 0 for command in manifest["commands"])
                    continue
                assert code == 0 and manifest["complete"] and manifest["state"] == "passed"
                names = manifest["inventory"]["example.invalid/ci-fixture/internal/workflow"]
                assert "Example" in names and "FuzzRoundTrip" in names
                assert ("TestLinuxPlatform" in names) == (os.uname().sysname == "Linux")
                assert "TestWindowsPlatform" not in names
                assert ("TestOptinTag" in names) == (kind == "tagged")
                assert manifest["inventory"]["example.invalid/ci-fixture/empty"] == []
                dispositions = [row for result in manifest["results"] for row in result["dispositions"]]
                assert any(row["test"] == "TestSkipped" and row["action"] == "skip" for row in dispositions)
                for name in ("TestDynamic/first", "TestDynamic/second", "FuzzRoundTrip/seed#0", "FuzzRoundTrip/seed#1"):
                    assert any(row["test"] == name and row["action"] == "run" for row in dispositions)
        finally:
            os.chdir(original_cwd)

    normal = manifests["normal"]
    catalog, plan = normal["inventory"], normal["plan"]
    rejected_cases = []

    def rejected(name, function):
        try:
            function()
        except runner.CoverageError as error:
            rejected_cases.append({"case": name, "error": str(error)})
            return
        raise AssertionError(name + " unexpectedly accepted")

    missing = copy.deepcopy(plan)
    missing[-1][next(iter(missing[-1]))].pop()
    rejected("missing-assignment", lambda: runner.validate_assignment(catalog, missing))
    duplicate = copy.deepcopy(plan)
    duplicate[-1][next(iter(duplicate[-1]))].append(duplicate[1][next(iter(duplicate[1]))][0])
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
    result = {"runner_sha256": hashlib.sha256(script.read_bytes()).hexdigest(), "fixture_command_wall_bound_seconds": 30,
              "runs": {kind: {"state": manifest["state"], "complete": manifest["complete"]} for kind, manifest in manifests.items()},
              "rejected_coverage_mutations": rejected_cases}
    (report_dir / "fixture-proof.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--report-dir", required=True)
    check(parser.parse_args().report_dir)
