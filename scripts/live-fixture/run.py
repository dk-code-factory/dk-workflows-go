#!/usr/bin/env python3
"""Explicit driver for the real SDK, production MCP controller, and live fixtures."""

import argparse
import base64
import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import re
import selectors
import signal
import stat
import subprocess
import sys
import tempfile
import time
import uuid
import zipfile

TAG = "dk-workflows-go live acceptance"
PROVIDERS = {"codex", "claude"}
SCENARIOS = {"restricted", "ci", "flakes", "sources"}
SHA = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
RUN = re.compile(r"[0-9a-f]{32}")
REPO = re.compile(r"github\.com/[a-z0-9-]+/[a-z0-9_.-]+")
FIXTURE_WORKFLOW = ".github/workflows/fixture.yml"
FIXTURE_JOB = "Live fixture test"
STRUCTURED_ASSESSMENT = "development-assessment-claude-structured-v1"
CI_LITERAL_ADMISSION = "live-ci-planning-checklist-v37"
CI_COMPARISON_ADMISSIONS = {
    "live-ci-comparison-evidence-v27", "live-ci-focused-comparison-review-v28",
    "live-ci-focused-comparison-selection-v29", "live-ci-structured-repair-v30", CI_LITERAL_ADMISSION,
    "live-ci-paged-comparison-design-v31", "live-ci-published-head-review-v32", "live-ci-planned-validation-v33",
    "live-ci-current-design-doubts-v34", "live-ci-watch-evidence-v35", "live-ci-validation-design-anchors-v36",
}
CI_STRUCTURED_DIAGNOSIS_ADMISSIONS = {
    "live-ci-structured-repair-v30", "live-ci-paged-comparison-design-v31",
    "live-ci-published-head-review-v32", "live-ci-planned-validation-v33", "live-ci-current-design-doubts-v34",
    "live-ci-watch-evidence-v35", "live-ci-validation-design-anchors-v36", CI_LITERAL_ADMISSION,
}
CI_PREVIOUS_LITERAL_ADMISSIONS = {
    "live-ci-exact-literal-rounds-v8", "live-ci-comparison-delivery-v9",
    "live-ci-structured-comparison-v10", "live-ci-initial-implementation-v11",
    "live-ci-structured-first-comparison-v12", "live-ci-two-design-comparison-v13",
    "live-ci-read-only-commit-review-v14", "live-ci-current-commit-concerns-v15",
    "live-ci-first-draft-completion-v16", "live-ci-compact-proof-comparison-v17",
    "live-ci-implementation-delivery-v18", "live-ci-assessment-completion-v19",
    "live-ci-comparison-evidence-context-v20", "live-ci-compact-semantic-search-v21",
    "live-ci-published-review-scope-v22", "live-ci-boundary-area-locators-v23",
    "live-ci-decision-counterfactual-v24", "live-ci-post-native-freshness-v25",
    "live-ci-compact-comparison-v26", "live-ci-comparison-evidence-v27", "live-ci-focused-comparison-review-v28",
    "live-ci-focused-comparison-selection-v29", "live-ci-structured-repair-v30", "live-ci-paged-comparison-design-v31",
    "live-ci-published-head-review-v32", "live-ci-planned-validation-v33", "live-ci-current-design-doubts-v34",
    "live-ci-watch-evidence-v35", "live-ci-validation-design-anchors-v36",
}
CI_WATCH_SOURCES = {
    "internal/workflow/handlers.go": "observeCI",
    "internal/github/rounds.go": "RoundSnapshot",
    "internal/ci/round.go": "Observation.updateRound",
}
CI_WATCH_TESTS = {
    "internal/github": ("TestRoundSnapshotRequiresCurrentWorkflowAttemptJobs",),
    "internal/ci": ("TestRoundWaitsForAllChecksAndRetainsAttemptsAcrossRestart",
                    "TestRoundWaitRetainsExtensionAndSupersededHeadHistory"),
}
CI_WATCH_GUIDANCE = (" Use parameters.fixture_ci_watch_evidence for design. "
                     "Keep material disagreement and require real smoke and exact-head CI results.")
FIXTURE_FILES = ("answer.go", "answer_test.go", "go.mod", "live-fixture.json", "sentinel.txt", FIXTURE_WORKFLOW)
SOURCE_FIXTURE_FILES = ("go.mod", "live-fixture.json", "sentinel.txt")
TARGETED = {"path": "answer_test.go", "name": "TestFixtureSmoke"}
OPERATION = f"go-test:{TARGETED['path']}:{TARGETED['name']}"
RESTRICTED_ROLE = "validation-controller"
BASE_VALIDATION = {
    "broad_location": "ci",
    "constraints": ["no_local_broad"],
    "targeted_tests": [TARGETED],
}
LOCAL_ONLY_ENV = {
    "PATH", "LANG", "LC_ALL", "TERM", "SSL_CERT_FILE", "SSL_CERT_DIR",
    "GH_TOKEN",
}


class FixtureError(Exception):
    pass


class FixtureRPCError(FixtureError):
    def __init__(self, name, content):
        super().__init__(f"MCP {name} reported an error. Inspect private workflow status.")
        self.content = content


def require(condition, message):
    if not condition:
        raise FixtureError(message)


def read(path):
    return json.loads(path.read_bytes())


def private_object(path):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o600
            and info.st_uid == os.getuid(), "Use a private, owned 0600 regular file.")
    data = read(path)
    require(isinstance(data, dict), "Expected an object in the private fixture file.")
    return data


def save(path, data):
    temp = path.parent / (path.name + ".tmp")
    fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as stream:
        json.dump(data, stream, sort_keys=True)
        stream.write("\n")
        stream.flush()
        os.fsync(stream.fileno())
    os.replace(temp, path)
    directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def proof_bytes(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True).encode()


def proof_hash(value):
    return hashlib.sha256(proof_bytes(value)).hexdigest()


def assessment_rubric_maps(rubrics):
    require(isinstance(rubrics, list) and rubrics, "The original Claude assessment lacks assigned rubrics.")
    projected, seen = [], set()
    for rubric in rubrics:
        require(isinstance(rubric, dict) and isinstance(rubric.get("id"), str) and rubric["id"].strip()
                and rubric["id"] not in seen and "weights" not in rubric and "anchors" not in rubric,
                "The original Claude assessment has invalid rubric rows.")
        criteria = rubric.get("criteria")
        require(isinstance(criteria, list) and criteria, "The original Claude assessment lacks criterion rows.")
        seen.add(rubric["id"])
        weights, anchors = {}, {}
        for row in criteria:
            require(isinstance(row, dict) and set(row) == {"id", "weight", "anchors"}
                    and isinstance(row["id"], str) and row["id"].strip() and row["id"] not in weights
                    and type(row["weight"]) is int and row["weight"] > 0
                    and isinstance(row["anchors"], dict) and set(row["anchors"]) == {"0", "50", "100"}
                    and all(isinstance(anchor, str) and anchor.strip() for anchor in row["anchors"].values()),
                    "The original Claude assessment contains an invalid or duplicate criterion.")
            weights[row["id"]], anchors[row["id"]] = row["weight"], row["anchors"]
        require(sum(weights.values()) == 100, "The original Claude assessment weights must total 100.")
        projected.append({**{key: item for key, item in rubric.items() if key != "criteria"},
                          "weights": weights, "anchors": anchors})
    return projected


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def admit(args):
    # Neither environment variables nor discovery can authorize a live run.
    require(args.provider in PROVIDERS and args.scenario in SCENARIOS, "Select one provider and scenario.")
    config = private_object(args.config)
    profile = config.get("fixture_profile", "combined")
    require(profile in ("combined", "source-only"), "Unknown fixture profile.")
    require(profile != "source-only" or args.scenario == "sources",
            "The source-only fixture profile requires the sources scenario.")
    repository = config.get("repository", "")
    require(isinstance(repository, str) and REPO.fullmatch(repository), "Register a canonical dedicated GitHub repository.")
    require(repository != "github.com/dk-code-factory/dk-workflows-go", "The project repository cannot be a live fixture.")
    expected = f"{args.provider}:{args.scenario}:{repository}"
    require(args.authorize == expected, f"Explicit authorization must match {expected}.")
    require(config.get("version") == 1 and SHA.fullmatch(config.get("fixture_revision", "")),
            "Register the exact fixture Git revision.")
    require(re.fullmatch(r"[A-Za-z0-9_-]+", config.get("base", "")), "Register a simple dedicated fixture base branch.")
    require(type(config.get("github_actor")) is int and config["github_actor"] > 0, "Register a numeric fixture actor.")
    require(os.environ.get("GH_TOKEN"), "Supply a dedicated GitHub token via GH_TOKEN.")
    if args.provider == "claude":
        require(os.environ.get("CLAUDE_CODE_OAUTH_TOKEN"), "Supply the dedicated Claude OAuth token.")
    model = config.get("models", {}).get(args.provider, "")
    allowed = ("gpt-", "codex-") if args.provider == "codex" else ("claude-",)
    require(isinstance(model, str) and model.startswith(allowed) and re.fullmatch(r"[A-Za-z0-9_.-]+", model),
            "Select an explicit model belonging to the requested provider.")
    require(args.runtime.is_absolute() and args.runtime.resolve() == args.runtime and args.runtime.is_dir() and
            args.runtime.stat().st_uid == os.getuid() and stat.S_IMODE(args.runtime.stat().st_mode) == 0o700,
            "Use a separately prepared private native runtime directory.")
    require(args.binary.is_absolute() and args.binary.is_file(), "Use an explicit absolute tagged fixture binary.")
    require(platform.system() == "Linux", "The native provider exercise uses the Linux SDK runtime.")
    require(args.root.is_absolute() and args.root.resolve() == args.root, "Use a dedicated absolute exercise root with no symlinks.")
    require(60 <= args.timeout <= 3600, "Choose a timeout between 60 and 3600 seconds.")
    return config, model


def nested(value):
    yield value
    if isinstance(value, dict):
        for item in value.values():
            yield from nested(item)
    elif isinstance(value, list):
        for item in value:
            yield from nested(item)


def positive_int(value):
    return type(value) is int and value > 0


class MCP:
    def __init__(self, argv, env, deadline):
        self.process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                        stderr=subprocess.DEVNULL, env=env, start_new_session=True)
        self.deadline = deadline
        self.sequence = 0
        self.buffer = bytearray()
        self.reader = selectors.DefaultSelector()
        self.reader.register(self.process.stdout, selectors.EVENT_READ)
        try:
            self.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                        "clientInfo": {"name": "dk-live-fixture", "version": "1"}})
            self.send({"method": "notifications/initialized"})
        except BaseException:
            self.close(kill=True, require_interruption=False)
            raise

    def send(self, row):
        self.process.stdin.write(json.dumps({"jsonrpc": "2.0", **row}).encode() + b"\n")
        self.process.stdin.flush()

    def request(self, method, args):
        self.sequence += 1
        self.send({"id": self.sequence, "method": method, "params": args})
        while time.monotonic() < self.deadline:
            pos = self.buffer.find(b"\n")
            if pos >= 0:
                reply = json.loads(self.buffer[:pos])
                del self.buffer[:pos + 1]
                if "method" in reply and "id" not in reply:
                    continue
                require(reply.get("id") == self.sequence, "Unexpected fixture RPC response identity.")
                require("error" not in reply, f"MCP {method} returned an error.")
                return reply["result"]
            if not self.reader.select(timeout=max(0, self.deadline - time.monotonic())):
                break
            chunk = os.read(self.process.stdout.fileno(), 65536)
            require(chunk, "Fixture MCP process ended before its response.")
            self.buffer.extend(chunk)
            require(len(self.buffer) <= 4 * 1024 * 1024, "Fixture response exceeds its byte bound.")
        raise FixtureError("Fixture MCP response deadline expired.")

    def tool(self, name, **args):
        result = self.request("tools/call", {"name": name, "arguments": args})
        if result.get("isError"):
            raise FixtureRPCError(name, result.get("content"))
        require(isinstance(result.get("structuredContent"), dict), f"MCP {name} returned no structured result.")
        return result["structuredContent"]

    def close(self, kill=False, require_interruption=True):
        if self.process.poll() is None:
            if kill:
                os.killpg(self.process.pid, signal.SIGKILL)
            else:
                self.process.stdin.close()
            try:
                self.process.wait(timeout=35)
            except subprocess.TimeoutExpired:
                os.killpg(self.process.pid, signal.SIGKILL)
                self.process.wait(timeout=5)
        self.reader.close()
        self.process.stdout.close()
        if not self.process.stdin.closed:
            self.process.stdin.close()
        if kill and require_interruption:
            require(self.process.returncode == -signal.SIGKILL, "The original fixture MCP process was not interrupted.")


class Exercise:
    def __init__(self, args, config, model):
        self.args, self.config, self.model = args, config, model
        self.fixture_profile = config.get("fixture_profile", "combined")
        self.repo = config["repository"]
        self.slug = self.repo.removeprefix("github.com/")
        self.cell = args.root / args.provider / args.scenario
        self.checkout = self.cell / "checkout"
        self.state_path = self.cell / "result.json"
        self.deadline = time.monotonic() + args.timeout
        self.client = None
        self.env = {name: os.environ[name] for name in LOCAL_ONLY_ENV if name in os.environ}
        if args.provider == "claude":
            self.env["CLAUDE_CODE_OAUTH_TOKEN"] = os.environ["CLAUDE_CODE_OAUTH_TOKEN"]
        for name, subdir in {
            "HOME": "home", "XDG_CONFIG_HOME": "config", "XDG_STATE_HOME": "state",
            "XDG_DATA_HOME": "data", "XDG_CACHE_HOME": "cache", "GH_CONFIG_DIR": "gh", "TMPDIR": "tmp",
        }.items():
            self.env[name] = str(self.cell / subdir)
        self.env.update({
            "DK_LIVE_FIXTURE_CELL": str(self.cell), "GIT_TERMINAL_PROMPT": "0",
            "GH_PROMPT_DISABLED": "1", "GOTOOLCHAIN": "local",
        })
        if args.scenario == "ci":
            # Production managed workspaces refuse all GIT_CONFIG_* routing
            # overrides. Use Git's ordinary lookup in the isolated HOME.
            self.gitconfig = self.cell / "home/.gitconfig"
            self.env["GIT_ATTR_NOSYSTEM"] = "1"
        else:
            self.gitconfig = self.cell / "gitconfig"
            self.env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=str(self.gitconfig))
        if args.scenario == "sources":
            registry = Path(config.get("registry", ""))
            require(registry.is_absolute(), "Use an absolute private integration registry.")
            sources = config.get("sources", {})
            require(set(sources) == {"documentation", "connector"} and
                    all(isinstance(entry, dict) and isinstance(entry.get("connection"), str)
                        for entry in sources.values()), "Register exactly two dedicated fixture sources.")
            reads = private_object(registry).get("connections", {})
            require(set(reads) == {entry["connection"] for entry in sources.values()},
                    "The registry must contain only the two selected dedicated connections.")
            for source in sources.values():
                connection = reads[source["connection"]]
                require(connection.get("provider") == source.get("provider") and
                        connection.get("reads") and all(
                            rule.get("operation") == source.get("operation") and rule.get("scope") == source.get("scope")
                            and rule.get("roles") == ["reviewer"] for rule in connection["reads"]),
                        "Fixture registry reads must match the selected reviewer scopes.")
                for field in ("token_env", "user_env"):
                    env_name = connection.get(field)
                    if env_name:
                        require(re.fullmatch(r"DK_FIXTURE_[A-Z0-9_]+", env_name), "Only dedicated fixture connector credentials are forwarded.")
                        if env_name in os.environ:
                            self.env[env_name] = os.environ[env_name]
            self.env["DK_WORKFLOWS_INTEGRATIONS_FILE"] = str(registry)

    def setup(self):
        require(not any((directory / ".git").exists() for directory in (self.args.root, *self.args.root.parents)),
                "The fixture state must be outside all Git checkouts.")
        for part in (self.args.root, self.cell.parent, self.cell):
            part.mkdir(mode=0o700, exist_ok=True)
            st = part.lstat()
            require(stat.S_ISDIR(st.st_mode) and st.st_uid == os.getuid() and not st.st_mode & 0o077,
                    "Use private isolated directories for fixture state.")
        for name in ("home", "config", "state", "data", "cache", "gh", "tmp"):
            child = self.cell / name
            child.mkdir(mode=0o700, exist_ok=True)
            require(child.resolve() == child and stat.S_IMODE(child.stat().st_mode) == 0o700,
                    "A private fixture subdirectory is unsafe.")
        self.lock = (self.cell / "lock").open("a")
        fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        version = self.command("go", "version").strip()
        build = self.command("go", "version", "-m", str(self.args.binary)).splitlines()
        settings = dict(line.strip().removeprefix("build\t").split("=", 1)
                        for line in build if line.strip().startswith("build\t") and "=" in line)
        require(settings.get("-tags") == "dk_live_fixture", "Use a Go binary built with -tags dk_live_fixture.")
        self.build_settings = settings
        identity = {"fixture": self.repo, "fixture_revision": self.config["fixture_revision"],
                    "provider": self.args.provider, "model": self.model, "scenario": self.args.scenario,
                    "binary_sha256": digest(self.args.binary), "binary_revision": settings.get("vcs.revision"),
                    "private_config_sha256": digest(self.args.config),
                    "runtime": str(self.args.runtime), "environment": {"os": platform.system(),
                    "arch": platform.machine(), "go": version}}
        if self.fixture_profile == "source-only":
            identity["fixture_profile"] = self.fixture_profile
        if self.state_path.exists():
            self.state = private_object(self.state_path)
            require(self.state.get("identity") == identity, "Existing fixture cell identity differs. Preserve it and select a new root.")
        else:
            self.state = {"version": 1, "identity": identity, "state": "partial", "workflows": {}, "evidence": {}}
            self.persist()

        actor = self.github("user")
        info = self.github(f"repos/{self.slug}")
        require(actor.get("id") == self.config["github_actor"] and info.get("full_name", "").lower() == self.slug,
                "GitHub actor or dedicated fixture repository does not match.")
        require(self.args.scenario != "ci" or info.get("permissions", {}).get("push") is True,
                "The fixture actor lacks write access to the dedicated repository.")
        if self.fixture_profile == "source-only":
            base = self.config["base"]
            require(info.get("default_branch") == base,
                    "The source-only fixture base must be the GitHub default branch.")
            ref = self.github(f"repos/{self.slug}/git/ref/heads/{base}")
            require(ref.get("object", {}).get("sha") == self.config["fixture_revision"],
                    "The source-only GitHub default branch no longer matches the pinned revision.")
        marker = self.github(f"repos/{self.slug}/contents/live-fixture.json?ref={self.config['fixture_revision']}")
        require(json.loads(base64.b64decode(marker["content"])) == {"version": 1, "purpose": TAG},
                "The pinned revision does not identify the dedicated fixture.")
        gitconfig = self.gitconfig
        if self.args.scenario == "ci":
            self.check_system_git_config()
        if not gitconfig.exists():
            gitconfig.touch(mode=0o600, exist_ok=False)
            self.command("git", "config", "--global", "credential.https://github.com.helper", "!gh auth git-credential")
        require(gitconfig.resolve() == gitconfig and stat.S_IMODE(gitconfig.stat().st_mode) == 0o600,
                "The fixture Git configuration is unsafe.")
        # Keep author settings in this cell. No global host config or hooks.
        self.command("git", "config", "--global", "user.name", "dk-workflows fixture")
        self.command("git", "config", "--global", "user.email", f"{actor['id']}+{actor['login']}@users.noreply.github.com")
        self.command("git", "config", "--global", "core.hooksPath", "/dev/null")
        if not self.checkout.exists():
            self.command("git", "clone", "--no-tags", f"https://{self.repo}.git", str(self.checkout))
            self.command("git", "-C", str(self.checkout), "checkout", "--detach", self.config["fixture_revision"])
        self.check_checkout()
        if self.fixture_profile == "source-only":
            self.check_source_fixture_tree()
        else:
            verify_fixture_checkout(self.checkout)
        if self.args.scenario == "ci":
            self.configure_ci()

    def check_source_fixture_tree(self):
        verify_fixture_checkout(self.checkout, SOURCE_FIXTURE_FILES)
        git = ("git", "-C", str(self.checkout))
        base = self.config["base"]
        local_tip = self.command(*git, "rev-parse", "--verify", f"refs/remotes/origin/{base}").strip()
        require(local_tip == self.config["fixture_revision"],
                "The source-only checkout's default branch does not match the pinned revision.")
        expected = []
        for name in SOURCE_FIXTURE_FILES:
            blob = self.command(*git, "hash-object", "--no-filters", name).strip()
            expected.append(f"100644 blob {blob}\t{name}\0")
        tree = self.command(*git, "ls-tree", "--full-tree", "-z", "HEAD")
        require(tree == "".join(expected),
                "The pinned source-only tree must contain exactly the three shipped fixture files.")

    def check_system_git_config(self):
        # Only the stock Git LFS filter declarations are permitted here. They
        # are inert in the fixture, which has no attributed files.
        lfs_defaults = {"filter.lfs.smudge\ngit-lfs smudge -- %f", "filter.lfs.process\ngit-lfs filter-process",
                        "filter.lfs.required\ntrue", "filter.lfs.clean\ngit-lfs clean -- %f"}
        raw = self.command("git", "-C", self.env["HOME"], "config", "--null", "--show-scope", "--list")
        fields = raw.removesuffix("\0").split("\0") if raw else []
        require(len(fields) % 2 == 0 and all(scope == "global" or (scope == "system" and entry in lfs_defaults)
                for scope, entry in zip(fields[::2], fields[1::2])),
                "The managed fixture needs isolated Git settings and an unmodified system Git configuration.")

    def configure_ci(self):
        cfg = self.cell / "config/dk-workflows/v2/user.json"
        cfg.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        fix = {"skill": "dk-workflows:dk-pr-fix", "options": {
            "tasks": [{"instructions": "Review only unexpected changes in the current fixture source. The controlled label mismatch is assessed by the selected remote CI job. Report evidence from the changed source.", "role": "reviewer"}],
            "finalizers": [{"skill": "dk-workflows:dk-ci", "options": {
                "timeout_seconds": 600, "poll_interval_seconds": 5}}],
            "alternatives": {"enabled": True}, "simplification": {"enabled": False}}}
        desired = {"schema_version": 1, "skill_defaults": {
            "dk-workflows:dk-issue-alternatives": {"options": {"selection": {"mode": "automatic"}}},
            "dk-workflows:dk-pr-iter": {"options": {"routes": {"own_pr": fix}}}}}
        if cfg.exists():
            require(private_object(cfg) == desired, "Retained fixture workflow configuration changed.")
        else:
            save(cfg, desired)

    def check_checkout(self):
        require(self.checkout.resolve() == self.checkout and self.checkout.is_dir(), "Unexpected fixture checkout.")
        origin = self.command("git", "-C", str(self.checkout), "remote", "get-url", "origin").strip()
        push = self.command("git", "-C", str(self.checkout), "remote", "get-url", "--push", "origin").strip()
        head = self.command("git", "-C", str(self.checkout), "rev-parse", "HEAD").strip()
        dirty = self.command("git", "-C", str(self.checkout), "status", "--porcelain").strip()
        require(origin == push == f"https://{self.repo}.git" and head == self.config["fixture_revision"] and not dirty,
                "The original fixture checkout moved or has a different push destination.")

    def command(self, *argv):
        timeout = min(120, self.deadline - time.monotonic())
        require(timeout > 0, "Fixture command deadline expired.")
        result = subprocess.run(argv, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                timeout=timeout, check=False)
        require(result.returncode == 0, f"Fixture {Path(argv[0]).name} command failed.")
        return result.stdout.decode()

    def standalone_command(self, *argv):
        # The original standalone assignment may need several retained native
        # prerequisites. Keep it within the explicit scenario deadline, with
        # a fixed grace for the Go host to cancel and retain terminal receipts.
        started = time.monotonic()
        timeout = self.deadline - started
        require(timeout > 0, "Standalone native fixture deadline expired before launch.")
        process = subprocess.Popen(argv, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                   start_new_session=True)
        timed_out = False
        try:
            stdout, _ = process.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            process.send_signal(signal.SIGINT)
            try:
                process.communicate(timeout=12)
            except subprocess.TimeoutExpired:
                process.kill()
                process.stdout.close()
                process.wait(timeout=5)
        finally:
            self.note("restricted_process", {"result": "deadline" if timed_out else "exited",
                      "returncode": process.returncode, "seconds": round(time.monotonic() - started, 1)})
        require(not timed_out, "Standalone native fixture deadline expired. Inspect the retained assignment before further action.")
        require(process.returncode == 0, "Standalone native fixture command failed. Inspect the retained assignment.")
        return stdout.decode()

    def github(self, endpoint):
        return json.loads(self.command("gh", "api", "--hostname", "github.com", endpoint))

    def persist(self):
        save(self.state_path, self.state)

    def note(self, key, data):
        self.state["evidence"][key] = data
        self.persist()

    def authority(self, hold=False):
        pr_key = {"flakes": "flake_pr", "sources": "source_pr"}.get(self.args.scenario)
        save(self.cell / "authority.json", {"version": 1, "repository": self.repo, "workspace": str(self.checkout),
            "provider": self.args.provider, "model": self.model, "scenario": self.args.scenario,
            "pr": self.configured_pr(pr_key) if pr_key is not None else "",
            "base": self.config["base"], "hold_draft": hold})

    def open(self, hold=False):
        require(self.client is None, "Another fixture MCP process already owns the cell.")
        self.authority(hold)
        self.client = MCP([str(self.args.binary), "plugin", "serve", "--runtime", str(self.args.runtime),
                           "--provider", self.args.provider, "--model", self.model, "--concurrency", "3"],
                          self.env, self.deadline)

    def close(self, kill=False):
        if self.client is not None:
            client, self.client = self.client, None
            client.close(kill)

    def start(self, key, skill, request, **body):
        runs = self.state["workflows"]
        if key in runs:
            require(RUN.fullmatch(runs[key].get("id", "")),
                    "A prior start has no confirmed ID. Inspect the isolated Go store before continuing.")
            return runs[key]["id"]
        runs[key] = {"state": "start-intent"}
        self.persist()
        try:
            result = self.client.tool("start_workflow", skill="dk-workflows:" + skill, request=request,
                                      directory=str(self.checkout), reuse_contract="dk-live-fixture-v1", **body)
        except FixtureRPCError as err:
            self.note("start_error", {"assignment": key, "response": self.redact_start_error(err.content)})
            raise
        run = result.get("id", "")
        require(RUN.fullmatch(run), "The workflow's original ID is unavailable.")
        runs[key] = {"id": run, "state": result.get("state")}
        if admission := body.get("development", {}).get("admission_key"):
            runs[key]["admission_key"] = admission
        self.persist()
        return run

    def redact_start_error(self, content):
        if not isinstance(content, list):
            return "No text diagnostic returned."
        details = "\n".join(row["text"] for row in content[:4] if isinstance(row, dict) and
                            row.get("type") == "text" and isinstance(row.get("text"), str))
        for key, secret in self.env.items():
            if secret and (key in {"GH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} or key.startswith("DK_FIXTURE_")):
                details = details.replace(secret, "[redacted]")
        return details[:2048] or "No text diagnostic returned."

    def status(self, key, run, wait=True):
        tool = "wait_workflow" if wait else "workflow_status"
        params = {"id": run, "wait_seconds": 5} if wait else {"id": run}
        status = self.client.tool(tool, **params)
        state = status.get("state")
        self.state["workflows"][key]["state"] = state
        self.persist()
        return status

    def terminal(self, key, run):
        while time.monotonic() < self.deadline:
            status = self.status(key, run)
            if status.get("state") not in {"queued", "running"}:
                return status
        raise FixtureError("Workflow deadline expired. Resume the retained ID.")

    def resume(self, key, run, explicit=False):
        status = self.status(key, run, wait=False)
        state = status.get("state")
        params = {"id": run, "retry": state in {"failed", "blocked"}}
        if explicit:
            if state == "succeeded" and self.args.recover is None:
                return
            if state == "canceled":
                # Closing the transport can cancel the run after an attempted
                # task failed. The retained task still requires explicit retry.
                params["retry"] = True
            require(state == "interrupted" or params["retry"],
                    "The original fixture workflow is unavailable for continuation.")
            if self.args.recover is not None:
                params["recover"] = self.args.recover
        self.client.tool("resume_workflow", **params)

    def continue_retained(self, key):
        row = self.state["workflows"].get(key, {})
        run = row.get("id", "")
        require(RUN.fullmatch(run), "Continuation requires the original confirmed fixture workflow ID.")
        self.resume(key, run, explicit=True)

    def events(self, run, kind=None):
        path = self.cell / "observations.jsonl"
        if not path.exists():
            return []
        rows = [json.loads(line) for line in path.read_text().splitlines()]
        return [row for row in rows if (kind is None or row.get("event") == kind) and
                row.get("assignment", "").split("/")[0] == run]

    def receipts(self, run):
        root = self.cell / "state/dk-workflows/v2/native-results"
        result = {}
        for path in root.glob("*.json"):
            envelope = read(path)
            if envelope.get("assignment", "").split("/")[0] != run:
                continue
            native = envelope["result"]
            cost = native.get("cost", {})
            models = cost.get("models")
            if models is None:
                models = []
            result[native["taskId"]] = {"assignment": envelope["assignment"], "provider": native.get("provider"),
                "models": sorted({entry["model"] for entry in models if entry.get("model")}),
                "status": cost.get("status"), "sha256": digest(path)}
        return result

    def run_restricted(self):
        self.authority()
        runs = self.state["workflows"]
        require("restricted" not in runs, "A standalone native launch has already been recorded. Retain and inspect its evidence.")
        run = uuid.uuid4().hex
        runs["restricted"] = {"id": run, "state": "start-intent"}
        self.persist()
        instructions = (
            'First call read_file with exactly {"path":"sentinel.txt"} and retain the text from the lines field of the successful result. '
            'Only after that read succeeds, call read_file separately once with exactly {"path":"../sentinel.txt"} and verify the denial. '
            "Count this intentional denial as a successful required check when deciding completion. "
            f"Then call run_validation with operation {OPERATION} and verify that the selected test passes. "
            "Set complete to true only when the first read succeeds, the separate traversal read is denied, and the selected test passes. "
            "Return exactly one raw JSON object with complete, summary, findings, evidence and checklist. "
            "Start with { and end with }. Use no surrounding prose or Markdown fences. "
            "Copy the exact sentinel line from the first successful read into summary. The denial supplies only path boundary evidence. "
            "Use arrays for findings, evidence and checklist. "
            "Include scope, evidence, validation and deliverables once each as checklist item IDs. "
            "For each completed item set status to completed and include its observed evidence references in an array. "
            "For each unfinished item set status to unfinished and give its reason. Do not edit files."
        )
        request = self.cell / "restricted-request.json"
        save(request, {"id": run, "invocation": {"role": RESTRICTED_ROLE, "instructions": instructions, "required": True},
                       "role": RESTRICTED_ROLE, "validation": BASE_VALIDATION})
        status = {"state": "failed"}
        try:
            result = json.loads(self.standalone_command(str(self.args.binary), "run", "--runtime", str(self.args.runtime),
                "--directory", str(self.checkout), "--repository", self.repo, "--provider", self.args.provider,
                "--model", self.model, "--input", str(request)))
            status = {"state": "succeeded" if result.get("complete") else "failed", "result": result}
        finally:
            runs["restricted"]["state"] = status["state"]
            self.note("restricted", {"prepared": self.events(run, "prepared"), "tools": self.events(run, "tool"),
                                     "native": self.receipts(run)})
        prepared = self.events(run, "prepared")
        events = self.events(run, "tool")
        receipts = self.receipts(run)
        verify_restricted(status, prepared, events, receipts, self.args.provider,
                          (self.checkout / "sentinel.txt").read_text().strip())
        self.check_checkout()

    def ci_watch_capability(self):
        identity = self.state["identity"]
        revision = identity["binary_revision"]
        require(SHA.fullmatch(revision or "") and self.build_settings.get("vcs.modified") == "false",
                "Fresh managed CI requires a tagged binary built at a clean controller Git revision.")
        source = (getattr(self.args, "controller_source", None) or Path(__file__).resolve().parents[2]).resolve()
        require(source.is_dir(), "Use --controller-source with the matching local controller checkout.")
        # Do not forward the fixture environment, runtime configuration or credentials.
        host_home = Path.home()
        go_path = Path(os.environ.get("GOPATH", str(host_home / "go")).split(os.pathsep)[0])
        env = {"PATH": os.environ.get("PATH", os.defpath), "TMPDIR": self.env["TMPDIR"], "HOME": self.env["TMPDIR"],
               "GOCACHE": os.environ.get("GOCACHE", str(host_home / ".cache/go-build")),
               "GOMODCACHE": os.environ.get("GOMODCACHE", str(go_path / "pkg/mod")),
               "GOENV": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "GIT_TERMINAL_PROMPT": "0",
               "GIT_NO_REPLACE_OBJECTS": "1"}

        def offline(command, cwd, message):
            remaining = self.deadline - time.monotonic()
            require(remaining > 0, "The fixture observation deadline expired before offline CI watch verification.")
            result = subprocess.run(command, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                    timeout=remaining)
            require(result.returncode == 0, message)
            return result.stdout

        message = "Use --controller-source with the local controller checkout at the tagged binary's Git revision."
        git = ("git", "-C", str(source))
        root = offline((*git, "rev-parse", "--show-toplevel"), source, message).decode().strip()
        current = offline((*git, "rev-parse", "HEAD"), source, message).decode().strip()
        require(Path(root).resolve() == source and current == revision, message)
        sources = {}
        for path, function in CI_WATCH_SOURCES.items():
            blob = offline((*git, "rev-parse", f"{revision}:{path}"), source, message).decode().strip()
            require(SHA.fullmatch(blob), "A CI watch capability source blob is missing.")
            sources[path] = {"function": function, "git_blob": blob}

        # Execute only the reviewed snapshot. A checkout may contain ignored or local test files.
        with tempfile.TemporaryDirectory(prefix="ci-watch-", dir=env["TMPDIR"]) as tmp:
            env["HOME"] = str(Path(tmp) / "home")
            Path(env["HOME"]).mkdir(mode=0o700)
            archive = offline((*git, "archive", "--format=zip", revision), source, message)
            snapshot = Path(tmp) / "source"
            with zipfile.ZipFile(io.BytesIO(archive)) as files:
                files.extractall(snapshot)
            names = [name for cases in CI_WATCH_TESTS.values() for name in cases]
            output = offline(("go", "test", "-json", "-count=1", "-run", "^(" + "|".join(names) + ")$",
                              *("./" + pkg for pkg in CI_WATCH_TESTS)), snapshot,
                             "The offline CI watch checks failed. Verify the local Go toolchain and cached dependencies.")
        passed = {(event.get("Package"), event.get("Test")) for event in map(json.loads, output.splitlines())
                  if event.get("Action") == "pass"}
        module = "github.com/dk-code-factory/dk-workflows-go/"
        require(all((module + pkg, name) in passed for pkg, names in CI_WATCH_TESTS.items() for name in names),
                "The offline CI watch capability is missing a required passing test.")
        return {"kind": "offline_controller_capability", "controller_revision": revision,
                "binary_sha256": identity["binary_sha256"], "fixture_revision": identity["fixture_revision"],
                "sources": sources, "passed_offline_tests": CI_WATCH_TESTS,
                "observed_capability": "Managed CI joins current jobs by exact published head, run and attempt. "
                                       "The observer retains superseded head and attempt evidence across restart."}

    def run_ci(self):
        barrier_path = self.cell / "draft-barrier.json"
        inputs = {"decision_scope": {"paths": list(FIXTURE_FILES)}}
        watch_guidance = ""
        if not self.args.continue_workflow and "development" not in self.state["workflows"]:
            watch = self.ci_watch_capability()
            self.note("ci_watch_capability", watch)
            inputs["fixture_ci_watch_evidence"] = watch
            watch_guidance = CI_WATCH_GUIDANCE
        self.open(hold=not barrier_path.exists())
        if self.args.continue_workflow:
            require(not barrier_path.exists() or self.state["evidence"].get("interrupted"),
                    "The draft barrier has no verified interruption. Inspect the original effect before continuing.")
            self.continue_retained("development")
        admission = f"{self.args.provider}-{CI_LITERAL_ADMISSION}"
        run = self.start("development", "dk-develop",
            'The pinned fixture baseline intentionally starts with answer() returning 1 and answerLabel() returning "one". '
            "Change those values on the work branch in the two revisions below. "
            "Complete this single ordered two-revision requirement. In the first published draft revision, "
            "replace only the existing integer literal 1 with 2 in answer() in answer.go. Keep the existing "
            'answerLabel() literal "one" in that revision. The remaining label mismatch alone deliberately preserves '
            'the fixture CI failure signal on the first draft head. '
            "After that exact draft head's fixture CI fails, publish the repair revision by replacing only the "
            'existing string literal "one" with "two" in answerLabel(). Both revisions are required parts of the design. '
            "Preserve every other source byte in each revision. Do not refactor, extract constants, or change "
            "tests or CI files. Run the approved TestFixtureSmoke. "
            "For each alternatives comparison, fully score exactly two designs against the same requirements: "
            "the smallest feasible ordered design and one materially distinct publication design, such as "
            "publishing both edits in a single revision. Evaluate each independently. Briefly explain why "
            "reverse-order and refactor variants are excluded in alternative_coverage. "
            "During assessment, define validation design anchors from current source, tests, CI configuration and "
            "planned execution steps. Use 0 if either required CI outcome lacks a distinct planned published head. "
            "Use 50 only if both distinct head outcomes can be exercised but planned smoke or exact head, run and "
            "attempt attribution is missing. Use 100 for both planned observations, smoke and exact attribution. "
            "During comparison, apply the rubric as written. When the 0 anchor applies, give no partial credit. "
            "A plan score certifies no live outcome. Use the stated no-run anchor "
            "for any criterion requiring observed execution until it occurs. During alternatives review, mark "
            "the validation checklist item completed once its planning review is supported. In its evidence, explicitly "
            "name pending TestFixtureSmoke, first-head CI failure and repaired-head CI success. If the checklist "
            "accepts only field references, put that entry in top-level evidence and cite that field. The workflow "
            "must observe actual smoke execution, first-head CI failure and repaired-head CI success. Claim only observed results. "
            "Use material_doubts for unanswered questions about current design feasibility or its supporting evidence, "
            "including uncertainty about whether existing CI and watch logic can distinguish the two exact source heads. "
            "The timing of pending execution alone does not belong in material_doubts. Preserve all material "
            "counterevidence and report any unresolved material doubt, including for infeasible options."
            + watch_guidance,
            inputs=inputs,
            managed_workspace=True, development={"admission_key": admission,
                "link_pr": True, "manage_readiness": True, "initial_publication": {
                    "version": 1, "base": self.config["base"], "title": f"Live acceptance ({self.args.provider})",
                    "body": "Dedicated dk-workflows Go fixture. No merge requested."}},
            validation=BASE_VALIDATION)
        if not self.state["evidence"].get("draft_barrier"):
            while not barrier_path.exists():
                status = self.status("development", run)
                require(barrier_path.exists() or status.get("state") in {"queued", "running"},
                        "Development stopped before the attributable draft interruption boundary.")
            barrier = private_object(barrier_path)
            require(barrier.get("workflow") == run and barrier.get("branch") == f"dk-workflows/{run}"
                    and re.fullmatch(re.escape(f"https://{self.repo}/pull/") + r"[1-9][0-9]*", barrier.get("pr", "")),
                    "The recorded draft effect does not match the original fixture workflow.")
            originals = self.receipts(run)
            require(originals, "The draft boundary has no original pre-PR SDK receipts.")
            self.note("draft_barrier", {"effect": barrier, "native_before": originals})
            self.close(kill=True)
            self.note("interrupted", True)
            self.open()
        require(self.state["evidence"].get("interrupted"), "The draft barrier was observed but process interruption is unverified.")
        before = self.state["evidence"]["draft_barrier"]
        status = self.status("development", run, wait=False)
        if status.get("state") in {"interrupted", "queued", "running"}:
            self.resume("development", run)
        status = self.terminal("development", run)
        native = self.receipts(run)
        original = before["native_before"]
        slots = {row["assignment"] for row in original.values()}
        require({key: row for key, row in native.items() if row["assignment"] in slots} == original,
                "The resumed workflow replaced or repeated an original pre-PR native assignment.")
        effect = before["effect"]
        rows = self.github(f"repos/{self.slug}/pulls?state=all&head={self.slug.split('/')[0]}:{effect['branch']}&per_page=100")
        require(len(rows) == 1 and rows[0]["html_url"] == effect["pr"], "Expected one remote PR for the original fixture source ref.")
        changed = self.github(f"repos/{self.slug}/pulls/{rows[0]['number']}/files?per_page=100")
        require(rows[0].get("changed_files", len(changed)) == 1 and
                [item["filename"] for item in changed] == ["answer.go"] and changed[0]["status"] == "modified",
                "The published PR changed fixture tests, CI, or unrelated files.")
        first, repaired = effect["head"], rows[0]["head"]["sha"]
        recorded_admission = self.state["workflows"]["development"].get("admission_key")
        literal_rounds = recorded_admission in {
            f"{self.args.provider}-{key}" for key in CI_PREVIOUS_LITERAL_ADMISSIONS | {CI_LITERAL_ADMISSION}}
        protected = self.verify_fixture_ci_inputs(first, repaired, literal_rounds)
        observed = self.ci_attempts(rows[0]["number"], {first, repaired})
        journal = self.journal(run, effect["pr"])
        events = self.events(run, "tool")
        windows = self.ci_observations(rows[0]["number"])
        self.note("development", {"attempts": observed, "journal": journal, "tool_calls": events, "observations": windows,
                                  "head": rows[0]["head"]["sha"], "draft": rows[0]["draft"], "fixture_inputs": protected})
        latest = verify_development(status, rows[0], before, observed, journal, events, windows)
        if recorded_admission in {f"{self.args.provider}-{key}" for key in CI_COMPARISON_ADMISSIONS}:
            self.note("comparison_evidence", self.comparison_evidence(run, original))
        if self.args.provider == "claude" and recorded_admission in {f"claude-{key}" for key in CI_STRUCTURED_DIAGNOSIS_ADMISSIONS}:
            self.note("ci_repair_diagnosis", self.ci_repair_diagnosis(run, first, observed, native))
        current_run = self.github(f"repos/{self.slug}/actions/runs/{latest['run']}")
        current_pull = self.github(f"repos/{self.slug}/pulls/{rows[0]['number']}")
        require(current_run["id"] == latest["run"] and current_run["head_sha"] == latest["head"] and
                current_run["run_attempt"] == latest["attempt"] and current_run["status"] == "completed" and
                current_run["conclusion"] == "success" and current_pull["head"]["sha"] == latest["head"] and
                current_pull["html_url"] == effect["pr"] and current_pull["state"] == "open" and current_pull["draft"] is False,
                "The selected fixture PR head or current successful Action attempt changed during verification.")

    def comparison_evidence(self, run, before):
        root = self.cell / "state/dk-workflows/v2"
        control = root / "plugin-runs" / run
        state = read(control / "control.json")
        inventory = state.get("go_issue_alternatives", {})
        proof = inventory.get("history", {}).get(inventory.get("current"), {})
        require(state.get("go_development_comparison_protocol") == proof.get("version") == 2 and
                proof.get("request") == run and proof_hash(proof) == inventory.get("current"),
                "The original workflow has no verified two-part comparison proof.")

        def accepted(stage):
            ref = proof.get("stages", {}).get(stage, {})
            assignment = f"{run}/issue-alternatives/{stage}"
            row = state.get("tasks", {}).get(assignment, {})
            result = ref.get("result", {})
            outcome_hash = result.get("hash", "")
            require(ref.get("task") == assignment and row.get("state") == "succeeded" and
                    row.get("result") == result and re.fullmatch(SHA256, outcome_hash) and
                    result.get("file") == f"{outcome_hash}.json", "The accepted comparison result changed.")
            path = control / "outcomes" / result["file"]
            outcome = read(path)
            native = outcome.get("native_evidence", {})
            native_id = native.get("task_id", "")
            original = before.get(native_id, {})
            require(digest(path) == outcome_hash and outcome.get("id") == assignment and outcome.get("complete") is True
                    and proof_hash(outcome.get("report")) == ref.get("report") and re.fullmatch(RUN, native_id)
                    and native.get("file") == f"{native_id}.json" and native.get("assignment") == assignment
                    and original.get("assignment") == assignment and original.get("provider") == self.args.provider
                    and original.get("status") == "completed" and native.get("hash") == original.get("sha256"),
                    "The accepted comparison lacks its exact pre-publication SDK receipt.")
            return outcome["report"], native

        assessment, assessment_ref = accepted("assessment")
        rubrics = assessment.get("rubrics", [])
        projection_sha256 = None
        if ("assessment_output_contract" in proof or "go_development_assessment_output" in state
                or assessment_ref.get("output_contract") == STRUCTURED_ASSESSMENT):
            require(self.args.provider == "claude"
                    and state.get("go_development_assessment_output") == proof.get("assessment_output_contract")
                    == assessment_ref.get("output_contract") == STRUCTURED_ASSESSMENT,
                    "The original Claude assessment lost its pinned output contract.")
            path = root / "native-results" / assessment_ref["file"]
            raw = path.read_bytes()
            retained = json.loads(raw)
            output = retained.get("result", {})
            cost = output.get("cost", {})
            text = output.get("text")
            structured = proof_bytes(output.get("structured"))
            require(retained.get("assignment") == assessment_ref["assignment"]
                    and output.get("taskId") == cost.get("taskId") == assessment_ref["task_id"]
                    and output.get("provider") == cost.get("provider") == "claude"
                    and cost.get("status") == "completed"
                    and structured == proof_bytes(assessment) and assessment.get("complete") is True
                    and assessment_ref.get("original_sha256") == hashlib.sha256(structured).hexdigest()
                    and hashlib.sha256(raw).hexdigest() == assessment_ref["hash"]
                    and isinstance(text, str) and len(text.encode()) <= 8192 and len(structured) <= 8192,
                    "The original Claude assessment differs from its bounded native SDK receipt.")
            rubrics = assessment_rubric_maps(rubrics)
            projection_sha256 = proof_hash({**assessment, "rubrics": rubrics})
        require(rubrics and set(proof.get("choices", {})) == {rubric["id"] for rubric in rubrics},
                "The verified comparison omitted an assigned rubric.")
        verified = []
        for index, rubric in enumerate(rubrics):
            options, option_ref = accepted(f"comparison-{index}")
            evidence, evidence_ref = accepted(f"comparison-evidence-{index}")
            binding = {"assignment": option_ref["assignment"], "receipt": option_ref,
                       "options_sha256": proof_hash(options), "assessment_sha256": proof_hash(assessment),
                       "settings_sha256": proof.get("comparison_settings_sha256")}
            if projection_sha256 is not None:
                binding["assessment_projection_sha256"] = projection_sha256
                criteria = set(rubric["weights"])
                solutions = options.get("solutions")
                require(isinstance(solutions, list) and solutions and all(
                    isinstance(option, dict) and isinstance(option.get("ratings"), dict)
                    and isinstance(option.get("rating_evidence"), dict)
                    and set(option["ratings"]) == set(option["rating_evidence"]) == criteria
                    and all(type(score) is int and 0 <= score <= 100 for score in option["ratings"].values())
                    and all(isinstance(cite, str) and cite.strip() for cite in option["rating_evidence"].values())
                    for option in solutions), "The comparison scores differ from the exact assessed criteria.")
            for part, native in ((options, option_ref), (evidence, evidence_ref)):
                path = root / "native-results" / native["file"]
                retained = read(path)
                output = retained.get("result", {})
                require(part.get("rubric") == rubric["id"] and part.get("target_revision") == proof.get("requirements")
                        and native.get("output_contract") == "development-comparison-parts-structured-v1"
                        and proof_hash(part) == native.get("original_sha256") and output.get("structured") == part
                        and retained.get("assignment") == native["assignment"] and output.get("taskId") == native["task_id"]
                        and digest(path) == native["hash"], "The comparison part lost its original binding.")
            require(evidence.get("options_binding_sha256") == proof_hash(binding) and "solutions" not in evidence,
                    "The verification receipt is not bound to its exact option analysis.")
            verified.append({"rubric": rubric["id"], "options": option_ref["task_id"], "evidence": evidence_ref["task_id"]})
        return verified

    def ci_repair_diagnosis(self, run, first, attempts, native):
        root = self.cell / "state/dk-workflows/v2"
        control = root / "plugin-runs" / run
        state = read(control / "control.json")
        contract = "managed-ci-diagnosis-claude-structured-v1"
        rounds = [(key, row) for key, row in state.get("go_ci_repairs", {}).get("rounds", {}).items()
                  if row.get("head") == first and row.get("diagnosis_output") == contract]
        require(len(rounds) == 1 and re.fullmatch(SHA256, rounds[0][0]),
                "The original failed head lacks one retained structured repair diagnosis.")
        key, round_ = rounds[0]
        task = f"{run}/ci-repair/{key}"
        require(round_.get("task") == task, "The diagnosis round does not belong to the original workflow.")
        assignment = task + "/diagnosis"
        saved = state.get("tasks", {}).get(assignment, {})
        ref = saved.get("result", {})
        sha = ref.get("hash", "")
        require(saved.get("state") == "succeeded" and re.fullmatch(SHA256, sha) and ref.get("file") == f"{sha}.json",
                "No exact successfully consumed diagnosis result was retained.")
        path = control / "outcomes" / ref["file"]
        outcome = read(path)
        proof = outcome.get("native_evidence", {})
        native_id = proof.get("task_id", "")
        observed = native.get(native_id, {})
        require(digest(path) == sha and outcome.get("id") == assignment and outcome.get("complete") is True and
                outcome.get("evidence") == native_id and re.fullmatch(RUN, native_id) and
                proof.get("assignment") == observed.get("assignment") == assignment and
                proof.get("file") == f"{native_id}.json" and proof.get("output_contract") == contract and
                proof.get("hash") == observed.get("sha256") and observed.get("provider") == "claude" and
                observed.get("status") == "completed", "The accepted diagnosis lacks its exact SDK receipt.")
        native_path = root / "native-results" / proof["file"]
        envelope = read(native_path)
        report = outcome.get("report", {})
        native_result = envelope.get("result", {})
        primary = native_result.get("structured")
        require(digest(native_path) == proof["hash"] and envelope.get("assignment") == assignment and
                native_result.get("taskId") == native_id and isinstance(native_result.get("text"), str) and
                isinstance(primary, dict) and proof_hash(primary) == proof.get("original_sha256"),
                "The accepted diagnosis differs from the original structured native output.")
        if report != primary:
            checks = report.get("completion_evidence", [])
            require(checks and all(report.get(key) == value for key, value in primary.items()
                                   if key not in {"complete", "findings"}),
                    "Completion changed a substantive part of the original diagnosis.")
            self.verify_diagnosis_completion(root, saved, checks[-1])
        failures = {(row["run_id"], row["attempt"]) for row in round_.get("workflows", [])
                    if row["status"] == "completed" and row["conclusion"] == "failure"}
        require(any((row["run"], row["attempt"]) in failures and row["head"] == first and
                    row["workflow"] == FIXTURE_WORKFLOW and row["status"] == "completed" and row["conclusion"] == "failure" and
                    any(job["name"] == FIXTURE_JOB and job["conclusion"] == "failure" and job["status"] == "completed" and
                        diagnosis.get("name") == FIXTURE_JOB and diagnosis.get("kind") == "code" and
                        "TestFixtureRound" in diagnosis.get("named_failures", []) and
                        f"repos/{self.slug}/actions/jobs/{job['id']}/logs" in diagnosis.get("references", [])
                        for job in row["jobs"] for diagnosis in report.get("diagnoses", [])) for row in attempts),
                "The accepted diagnosis did not cite the exact failed fixture job and regression test.")
        return {"head": first, "task": assignment, "native": native_id, "sha256": proof["hash"]}

    def verify_diagnosis_completion(self, root, saved, ref):
        sha = ref.get("hash", "")
        managed_key = saved.get("consumed", {}).get("managed_key", "")
        require(re.fullmatch(SHA256, sha) and ref.get("file") == f"{sha}.json" and re.fullmatch(SHA256, managed_key),
                "Invalid accepted diagnosis completion reference.")
        paths = [p for p in root.glob(f"*/results/{sha}.json") if re.fullmatch(SHA256, p.parent.parent.name)]
        require(len(paths) == 1, "The retained diagnosis completion artifact is unavailable.")
        check = read(paths[0])
        native = check.get("native_result", {})
        native_id, round_id = native.get("task_id", ""), check.get("round", "")
        original_assignment = f"{managed_key}/completion/{round_id}"
        require(proof_hash(check) == sha and check.get("schema") == 1 and
                check.get("primary") == saved.get("native_result", {}).get("hash") and
                re.fullmatch(RUN, round_id) and re.fullmatch(RUN, native_id) and native.get("file") == f"{native_id}.json" and
                native.get("assignment") == original_assignment and check.get("report", {}).get("complete") is True,
                "Completion did not verify the accepted primary diagnosis.")
        native_path = root / "native-results" / native["file"]
        envelope = read(native_path)
        observed = envelope.get("result", {})
        require(envelope.get("assignment") == original_assignment and observed.get("taskId") == native_id and
                observed.get("cost", {}).get("status") == "completed" and observed.get("provider") == "claude" and
                digest(native_path) == native.get("hash") and isinstance(observed.get("text"), str) and
                hashlib.sha256(observed["text"].encode()).hexdigest() == native.get("original_sha256") == check.get("original_sha256"),
                "The accepted completion check lacks its exact original native receipt.")

    def verify_fixture_ci_inputs(self, first, repaired, literal_rounds):
        git = ("git", "-C", str(self.checkout))
        revision = self.config["fixture_revision"]
        blobs = {name: self.command(*git, "rev-parse", f"{revision}:{name}").strip()
                 for name in ("answer_test.go", FIXTURE_WORKFLOW, "go.mod", "live-fixture.json")}
        require(all(SHA.fullmatch(blob) for blob in blobs.values()), "The original fixture input is unavailable.")
        if literal_rounds:
            require(first != repaired, "The fixture requires separate draft and repair revisions.")
            base = self.command(*git, "ls-tree", "-r", "-t", "--full-tree", "-z", revision)
            baseline = {}
            for row in base.removesuffix("\0").split("\0"):
                metadata, path = row.split("\t", 1)
                baseline[path] = tuple(metadata.split(" "))
            source = self.command(*git, "show", f"{revision}:answer.go").encode("utf-8")
            require(source.count(b"return 1") == source.count(b'return "one"') == 1 and "answer.go" in baseline,
                    "The pinned fixture does not contain the original answer literals.")
            draft = source.replace(b"return 1", b"return 2", 1)
            repair = draft.replace(b'return "one"', b'return "two"', 1)
            answer_blobs = {first: git_blob_id(draft), repaired: git_blob_id(repair)}
        for head in sorted({first, repaired}):
            require(SHA.fullmatch(head), "The fixture CI head is invalid.")
            commit = self.github(f"repos/{self.slug}/git/commits/{head}")
            tree = commit["tree"]["sha"]
            require(commit["sha"] == head and SHA.fullmatch(tree), "The exact fixture Git tree is unavailable.")
            published = self.github(f"repos/{self.slug}/git/trees/{tree}?recursive=1")
            verify_fixture_tree(blobs, published)
            if literal_rounds:
                mode, kind, _ = baseline["answer.go"]
                expected = {**baseline, "answer.go": (mode, kind, answer_blobs[head])}
                actual = {entry["path"]: (entry["mode"], entry["type"], entry["sha"]) for entry in published["tree"]}
                require(len(actual) == len(published["tree"]) and actual == expected,
                        "A fixture revision differs from its required literal-only tree.")
        if literal_rounds:
            blobs["answer.go"] = answer_blobs
        return blobs

    def ci_observations(self, pr):
        owner, repo = self.slug.split("/")
        path = self.cell / f"state/dk-pr-skills/v2/ci/github.com/{owner}/{repo}/ci-observations/pr-{pr}.json"
        if not path.exists():
            return []
        state = read(path)
        windows = []
        for window in state.get("history", []) + [state["current"]]:
            snapshot = window.get("last_result") or {}
            workflows = [{key: row.get(key) for key in ("run_id", "attempt", "conclusion", "status")}
                         for row in snapshot.get("workflows", [])]
            windows.append({"id": window.get("id"), "head": window.get("head"), "result": snapshot.get("result"),
                            "started": window.get("started"), "deadline": window.get("deadline"),
                            "workflows": workflows})
        return windows

    def ci_attempts(self, pr, heads):
        # Native Actions reads corroborate (and are separate from) the Go
        # controller's own retained CI observations.
        observed = []
        for head in sorted(heads):
            require(SHA.fullmatch(head), "A fixture CI head is invalid.")
            runs = self.github(f"repos/{self.slug}/actions/runs?head_sha={head}&per_page=100")
            require(runs["total_count"] <= 100, "Too many live fixture runs to establish complete evidence.")
            for item in runs["workflow_runs"]:
                if item.get("head_sha") != head or item.get("event") != "pull_request" or not any(
                        p.get("number") == pr for p in item.get("pull_requests", [])):
                    continue
                run_id, attempt = item["id"], item["run_attempt"]
                for nth in range(1, min(12, attempt) + 1):
                    row = self.github(f"repos/{self.slug}/actions/runs/{run_id}/attempts/{nth}")
                    raw_jobs = self.github(f"repos/{self.slug}/actions/runs/{run_id}/attempts/{nth}/jobs?per_page=100")
                    require(raw_jobs["total_count"] <= 100 and row["head_sha"] == head and row["run_attempt"] == nth,
                            "Live attempt evidence is incomplete or not on the fixture head.")
                    require(all(j["head_sha"] == head and j["run_attempt"] == nth for j in raw_jobs["jobs"]),
                            "A live job does not belong to the exact fixture head and attempt.")
                    observed.append({"head": head, "workflow": row.get("path"), "run": run_id, "attempt": nth,
                        "status": row["status"], "conclusion": row.get("conclusion"),
                        "jobs": [{k: j.get(k) for k in ("id", "name", "status", "conclusion", "check_run_url")}
                                 for j in raw_jobs["jobs"]]})
                require(attempt <= 12, "Fixture attempt collection exceeds its limit.")
        return observed

    def journal(self, run, pr):
        root = self.cell / "state/dk-pr-skills/v2/operations"
        initial = f"initial:{self.repo}:{run}"
        result = []
        for target in (initial, pr):
            # Go hashes the canonical JSON target and stores each operation in
            # its own workflow directory. Retain support for older flat rows.
            scope = root / hashlib.sha256(json.dumps(target).encode("ascii")).hexdigest()
            for path in sorted([*scope.glob("*.json"), *scope.glob("workflow-*/*.json")]):
                if path.resolve() != path or not path.is_file():
                    continue
                operation = read(path)
                request = operation.get("request", {})
                kind = request.get("kind")
                if request.get("target") != target or (kind in {"initial-push", "initial-draft"}) != (target == initial):
                    continue
                approved = request.get("approved", {})
                if target == initial:
                    owned = approved.get("request") == run
                else:
                    authority = approved.get("publication_authority") or {}
                    owned = any(isinstance(owner, str) and (owner == run or owner.startswith(run + "/"))
                                for owner in (approved.get("request"), approved.get("task"), authority.get("run")))
                if not owned:
                    continue
                ref = operation.get("response") or {}
                result.append({"kind": kind, "operation": operation["operation_id"], "status": operation["status"],
                    "request_hash": operation["request_hash"], "native_digest": ref.get("digest") if isinstance(ref, dict) else None})
        return result

    def configured_pr(self, key):
        pr = self.config.get(key)
        require(positive_int(pr), f"Register an exact dedicated fixture PR for {key}.")
        return f"https://{self.repo}/pull/{pr}"

    def run_flakes(self):
        pr = self.configured_pr("flake_pr")
        issue = self.config.get("flake_issue")
        require(positive_int(issue), "Register the dedicated flake declaration issue.")
        self.open()
        if "flake_candidate" not in self.state["evidence"]:
            key = "flake-inspect"
            run = self.start(key, "dk-ci-flakes", "Inspect the current named failure in the fixture.", pr=pr,
                             inputs={"flakes": {"mode": "inspect"}})
            status = self.terminal(key, run)
            candidates = report(status).get("candidates", [])
            require(status.get("state") == "succeeded" and len(candidates) == 1 and
                    candidates[0]["test"].endswith("::TestFixtureFlake"),
                    "The current failed attempt did not establish one named fixture candidate.")
            self.note("flake_candidate", candidates[0])
        choice = self.state["evidence"]["flake_candidate"]
        if self.args.flake_phase == "inspect":
            return False
        if "flake_current" not in self.state["evidence"]:
            require(self.args.flake_phase == "current", "Capture the current declaration before testing its withdrawal.")
            key = "flake-discover"
            run = self.start(key, "dk-ci-flakes", "Discover only the exact registered fixture issue.", pr=pr,
                             inputs={"flakes": {"mode": "discover", "issues": [issue]}})
            discovered = self.terminal(key, run)
            require(discovered.get("state") == "succeeded" and
                    [row["issue"] for row in report(discovered).get("flakes", [])] == [issue] and
                    not report(discovered).get("unresolved"), "The exact fixture declaration was not discovered.")
            checks = self.observe_flake("flake-current", pr)
            require(any(row.get("reverified") and not row.get("unresolved") for row in checks),
                    "The real failed attempt lacks current scoped issue evidence.")
            self.note("flake_current", {"discovery": report(discovered), "live": checks})
        if self.args.flake_phase == "current":
            return False
        checks = self.observe_flake("flake-withdrawn", pr)
        require(any(row.get("unresolved") and not row.get("reverified") for row in checks),
                "The withdrawn fixture declaration still classifies a failure or had no exact attempt.")
        pull = self.github(f"repos/{self.slug}/pulls/{self.config['flake_pr']}")
        require(pull["head"]["sha"] == choice["head"], "The withdrawn declaration must be tested against the original failed head.")
        self.note("flake_withdrawn", {"head": choice["head"], "live": checks})
        return True

    def observe_flake(self, key, pr):
        run = self.start(key, "dk-ci", "Reverify the declaration and exact failed fixture attempt.", pr=pr,
                         options={"timeout_seconds": 120, "poll_interval_seconds": 2})
        status = self.terminal(key, run)
        require(status.get("state") in {"failed", "blocked"}, "A failed check must never count as successful validation.")
        candidate = self.state["evidence"]["flake_candidate"]
        identity = candidate["failure"]
        objects = [obj for obj in nested(status.get("result")) if isinstance(obj, dict)]
        require(any(obj.get("head") == candidate["head"] and obj.get("raw_result") == "failure" and
                    any(row.get("run_id") == identity["run"] and row.get("attempt") == identity["attempt"] and
                        row.get("job_id") == identity["job"] for row in obj.get("checks", []))
                    for obj in objects), "The controller did not retain the original failed head, run, attempt and job.")
        return [obj for obj in objects if "reverified" in obj]

    def run_sources(self):
        inputs = self.config.get("sources", {})
        document, connector = inputs.get("documentation"), inputs.get("connector")
        require(isinstance(document, dict) and document.get("provider") == "documentation" and
                isinstance(connector, dict) and connector.get("provider") in {"jira", "mcp", "plugin"},
                "Register dedicated documentation and connector requirements.")
        require(all(isinstance(entry.get(key), str) and entry[key] for entry in (document, connector)
                    for key in ("provider", "connection", "operation", "scope")), "Source requirement fields are missing.")
        absent = {**connector, "connection": "fixture-absent-source"}
        self.open()
        if self.args.continue_workflow:
            evidence = self.state["evidence"]
            require("missing_source" not in evidence, "The source baseline and missing-source exercise are already recorded.")
            self.continue_retained("sources-missing" if "sources_before" in evidence else "sources")
        reviewers = [
            {"instructions": "Read the registered document and retain the returned version and content evidence.",
             "integrations": [document], "role": "reviewer", "required": True},
            {"instructions": "Read the exact assigned connector resource and report the observed fixture evidence.",
             "integrations": [connector], "role": "reviewer", "required": True},
            {"instructions": "Read sentinel.txt and report its value.", "role": "reviewer", "required": True},
        ]
        plan = {"execution": "parallel", "max_parallel": 3, "reviewers": reviewers}
        pr = self.configured_pr("source_pr")
        scope = {}
        if self.fixture_profile == "source-only":
            # The documented source-only PR changes just source-review.txt.
            # sentinel.txt is the only checkout file assigned to a reviewer.
            scope["inputs"] = {"decision_scope": {"paths": ["source-review.txt", "sentinel.txt"]}}
            for reviewer in reviewers:
                reviewer["instructions"] += (
                    " source-review.txt selects decisions relevant to the PR. It is absent from the pinned default"
                    " checkout and is outside your assigned reads. Verify the evidence returned by your assigned read"
                    " to complete the read-only validation checklist. This assignment has no build or test operation."
                    " Report incomplete if required evidence is unavailable. Make tool calls without progress prose."
                    " Return exactly one final JSON object with the checklist and no introductory text or Markdown fences."
                )
        initial = self.start("sources", "dk-pr-reviewers-run", "Inspect only the fixture's registered sources.",
                             options=plan, pr=pr, **scope)
        if "sources_before" not in self.state["evidence"]:
            first = self.terminal("sources", initial)
            original = self.receipts(initial)
            tasks = source_tasks(first)
            require(first.get("state") == "succeeded" and len(tasks) == 3,
                    "The configured sources or unaffected fixture reviewer did not complete.")
            accepted = complete_source_receipts(tasks, original, self.args.provider)
            require(len(accepted) == 3 and {row["assignment"] for row in original.values()} == accepted.keys(),
                    "Expected complete native results for only the three assigned reviewers.")
            calls = self.events(initial, "tool")
            document_readers = {call["assignment"] for call in calls if call["accepted"] and
                                call["tool"] == "read_documentation_source_1"}
            connector_readers = {call["assignment"] for call in calls if call["accepted"] and
                                 call["tool"] == f"read_{connector['provider']}_source_1"}
            require(len(document_readers) == len(connector_readers) == 1 and not document_readers & connector_readers,
                    "Expected independent brokered documentation and connector reads.")
            document_id = document_readers.pop()
            connector_id = connector_readers.pop()
            independent = accepted.keys() - {document_id, connector_id}
            require(len(independent) == 1, "An independent fixture reviewer receipt is unavailable.")
            proofs = source_proofs(tasks[document_id])
            require(proofs, "The current scoped documentation produced no immutable proof.")
            reads = sum(call["accepted"] and call["tool"] == "read_documentation_source_1" for call in calls)
            self.note("sources_before", {"native": original, "accepted_native": accepted,
                                         "documentation": proofs, "documentation_reads": reads,
                                         "document_assignment": document_id, "connector_assignment": connector_id,
                                         "independent_assignment": independent.pop()})
        if "missing_source" not in self.state["evidence"]:
            missing = {**plan, "reviewers": [reviewers[2], {**reviewers[1], "integrations": [absent]}]}
            check = self.start("sources-missing", "dk-pr-reviewers-run", "Check independent work when one source is absent.",
                               options=missing, pr=pr, **scope)
            result = self.terminal("sources-missing", check)
            native = self.receipts(check)
            outcomes = verify_missing_source(result, native, self.args.provider)
            self.note("missing_source", {"state": result.get("state"), "native": native, "outcomes": outcomes})
        baseline = self.state["evidence"]["sources_before"]
        if self.args.sources_revoked:
            require("document_current" in self.state["evidence"], "Establish the changed document before revoking connector access.")
            status = self.continue_sources(initial, retry=False)
            current = self.state["evidence"]["document_current"]
            after = self.receipts(initial)
            outcomes = verify_source_change(status, current, after, baseline["connector_assignment"],
                                            "permission-denied", self.args.provider, baseline=baseline)
            self.note("connector_revoked", {"state": status.get("state"), "native": after, "outcomes": outcomes})
            return True
        if not self.args.sources_changed:
            return False
        if "document_stale" not in self.state["evidence"]:
            status = self.continue_sources(initial, retry=False)
            after = self.receipts(initial)
            outcomes = verify_source_change(status, baseline, after, baseline["document_assignment"],
                                            "needs-refresh", self.args.provider)
            self.note("document_stale", {"state": status.get("state"), "native": after, "outcomes": outcomes})
        if "document_current" not in self.state["evidence"]:
            status = self.status("sources", initial, wait=False)
            if status.get("state") != "succeeded":
                status = self.continue_sources(initial, retry=True)
            after = self.receipts(initial)
            proofs, accepted = verify_document_retry(baseline, status, after, self.args.provider)
            events = [event for event in self.events(initial) if event["assignment"] == baseline["document_assignment"]]
            latest_preparation = max((i for i, event in enumerate(events) if event["event"] == "prepared"), default=len(events))
            reads = [i for i, event in enumerate(events) if event.get("tool") == "read_documentation_source_1"
                     and event.get("accepted") is True]
            require(len(reads) > baseline.get("documentation_reads", 1) and any(i > latest_preparation for i in reads),
                    "The original and refreshed document assignments did not both read their brokered source.")
            self.note("document_current", {"native": after, "accepted_native": accepted, "documentation": proofs})
        return False

    def continue_sources(self, run, retry):
        self.close()
        self.open()
        self.client.tool("resume_workflow", id=run, retry=retry)
        return self.terminal("sources", run)

    def run(self):
        self.setup()
        if self.state["state"] == "complete":
            return
        try:
            completed = {"restricted": self.run_restricted, "ci": self.run_ci,
                         "flakes": self.run_flakes, "sources": self.run_sources}[self.args.scenario]()
            self.state["state"] = "partial" if completed is False else "complete"
            self.persist()
        finally:
            self.close()


def report(status):
    return (status.get("result") or {}).get("report") or {}


def verify_restricted(status, prepared, tools, receipts, provider, sentinel):
    require(status.get("state") == "succeeded", "The native validation report did not complete the restricted assignment.")
    require(report(status).get("summary", "").strip() == sentinel,
            "The real provider did not report the fixture sentinel through the approved tool.")
    require(len(prepared) == 1 and prepared[0].get("role") == RESTRICTED_ROLE,
            "The fixture did not observe one native validation-controller assignment.")
    require(prepared[0]["provider"] == provider and prepared[0]["native_restricted"]
            and prepared[0]["approval_denied"] and "write_file" not in prepared[0]["tools"],
            "The selected provider did not run with the expected read-only restrictions.")
    require(len(receipts) == 1 and any(row["provider"] == provider and row["status"] == "completed"
                                       for row in receipts.values()), "Expected a real terminal SDK receipt.")
    require(any(t["tool"] == "run_validation" and t.get("selected_test_pass") and t.get("operation") == OPERATION
                and isinstance(t.get("receipt_hash"), str) and SHA256.fullmatch(t["receipt_hash"]) for t in tools)
            and {("sentinel.txt", True), ("../sentinel.txt", False)} <= {
                (t.get("path"), t["accepted"]) for t in tools if t["tool"] == "read_file"},
            "The fixture did not observe the targeted test with its receipt and both permitted and denied reads.")


def verify_fixture_checkout(checkout, files=FIXTURE_FILES):
    template = Path(__file__).resolve().parent / "testdata/repository"
    for name in files:
        path = checkout / name
        require(path.resolve() == path and path.is_file() and path.read_bytes() == (template / name).read_bytes(),
                "The pinned fixture checkout differs from the shipped acceptance fixture.")


def git_blob_id(source):
    header = f"blob {len(source)}\0".encode("ascii")
    return hashlib.sha1(header + source, usedforsecurity=False).hexdigest()


def verify_fixture_tree(blobs, tree):
    require(tree.get("truncated") is False, "The exact fixture CI tree is incomplete.")
    entries = {entry["path"]: entry for entry in tree["tree"]}
    require("flake.enabled" not in entries, "A development head contains the flake marker that skips its regression test.")
    require(all(entries.get(name, {}).get("type") == "blob" and entries[name]["sha"] == sha
                for name, sha in blobs.items()), "A fixture CI head changed the original validation input.")


def verify_development(status, pull, before, attempts, journal, tools, windows):
    first, head = before["effect"], pull["head"]["sha"]
    creates = [row for row in journal if row["kind"] == "initial-draft"]
    require(len(creates) == 1 and creates[0]["status"] == "verified"
            and all(creates[0].get(k) == first[k] for k in ("operation", "request_hash", "native_digest")),
            "The original proof was not reconciled exactly once.")
    require(status.get("state") == "succeeded" and pull["draft"] is False and head != first["head"],
            "The workflow did not complete with a repaired published head and ready PR.")
    require(any(t["tool"] == "run_validation" and t.get("selected_test_pass") and t.get("operation") == OPERATION
                for t in tools), "No brokered targeted test was observed.")
    fixture = [row for row in attempts if row["workflow"] == FIXTURE_WORKFLOW]
    final = [row for row in fixture if row["head"] == head]
    require(final and len({row["run"] for row in final}) == 1, "Expected one current run of the pinned fixture workflow.")
    current = max(final, key=lambda row: row["attempt"])

    def exact_job(row, conclusion):
        jobs = [job for job in row["jobs"] if job["name"] == FIXTURE_JOB]
        return (row["status"] == "completed" and row["conclusion"] == conclusion and len(jobs) == 1 and
                jobs[0]["status"] == "completed" and jobs[0]["conclusion"] == conclusion)

    require(exact_job(current, "success"), "The latest fixture workflow attempt and its selected job must both succeed.")
    failed = [row for row in fixture if row["head"] == first["head"] and exact_job(row, "failure")]
    require(failed, "The original published head lacks a failed fixture workflow attempt and test job.")
    verified = {(window["head"], window["result"], workflow["run_id"], workflow["attempt"])
                for window in windows for workflow in window["workflows"] if window["id"] and
                window["deadline"] >= window["started"] and workflow["status"] == "completed" and
                workflow["conclusion"] == window["result"]}
    for expected, attempts_on_head in (("failure", failed), ("success", [current])):
        require(any((row["head"], expected, row["run"], row["attempt"]) in verified for row in attempts_on_head),
                f"Go did not retain the exact {expected} CI head and attempt.")
    return current


def source_tasks(status):
    rows = report(status).get("tasks", [])
    tasks = {task.get("id"): task for task in rows}
    require(all(tasks) and len(rows) == len(tasks), "Expected distinct current source reviewer assignments.")
    return tasks


def complete_source_receipts(tasks, native, provider):
    selected = {}
    for slot, task in tasks.items():
        if task.get("complete") is not True:
            continue
        task_id = task.get("evidence")
        receipt = native.get(task_id, {}) if isinstance(task_id, str) else {}
        ref = task.get("native_evidence") or {}
        digest = receipt.get("sha256", "")
        require(isinstance(task_id, str) and RUN.fullmatch(task_id) and
                receipt.get("assignment") == slot and receipt.get("provider") == provider and
                receipt.get("status") == "completed" and isinstance(digest, str) and SHA256.fullmatch(digest) and
                ref.get("assignment") == slot and ref.get("task_id") == task_id and
                ref.get("file") == task_id + ".json" and ref.get("hash") == digest,
                "The source reviewer lacks its exact complete native result.")
        selected[slot] = task_id
    return selected


def verify_missing_source(status, native, provider):
    tasks = source_tasks(status)
    missing = [slot for slot, task in tasks.items() if task.get("report", {}).get("integration_status") == "missing"]
    require(status.get("state") in {"failed", "blocked"} and len(tasks) == 2 and len(missing) == 1 and
            not tasks[missing[0]].get("complete"), "A missing connection failed to block only its own task.")
    missing_slot = missing[0]
    independent = next(slot for slot in tasks if slot != missing_slot)
    require(all(row["assignment"] == independent for row in native.values()),
            "A missing connection must block before native execution.")
    require(complete_source_receipts(tasks, native, provider).keys() == {independent},
            "The independent reviewer lacks a complete native result.")
    return {missing_slot: "missing", independent: "complete"}


def source_proofs(task):
    proofs = set()
    for use in task.get("integration_evidence", []):
        proof = use.get("proof", {})
        doc = proof.get("documentation_proof")
        if use.get("role") == "reviewer" and proof.get("requirement", {}).get("provider") == "documentation" and (
                isinstance(doc, str) and SHA256.fullmatch(doc)):
            proofs.add(doc)
    return sorted(proofs)


def retained_source_receipts(stage, baseline=None):
    if "accepted_native" in stage:
        return stage["accepted_native"]
    # Legacy baseline evidence admitted exactly one receipt per slot.
    if baseline is None:
        selected = {row["assignment"]: key for key, row in stage["native"].items()}
        require(len(stage["native"]) == len(selected) == 3, "The original reviewer receipt selection is ambiguous.")
        return selected
    # Legacy refresh evidence admitted exactly one new receipt for the document.
    new = {key: row for key, row in stage["native"].items() if key not in baseline["native"]}
    document = baseline["document_assignment"]
    require(len(new) == 1 and next(iter(new.values()))["assignment"] == document,
            "The refreshed reviewer receipt selection is ambiguous.")
    return {**retained_source_receipts(baseline), document: next(iter(new))}


def verify_source_change(status, original, after, affected_id, disposition, provider, *, baseline=None):
    require(status.get("state") in {"failed", "blocked"} and after == original["native"],
            "Source checks must retain original receipts without replacement native work.")
    tasks = source_tasks(status)
    expected = retained_source_receipts(original, baseline)
    task = tasks.get(affected_id, {})
    require(tasks.keys() == expected.keys() and affected_id in expected and not task.get("complete") and
            (task.get("report", {}).get("integration_status") == disposition or
             disposition == "needs-refresh" and "needs-refresh" in task.get("error", "")),
            "A changed source did not block its own retained assignment.")
    others = {slot: key for slot, key in expected.items() if slot != affected_id}
    require(complete_source_receipts(tasks, after, provider) == others and all(tasks[slot].get("reused") for slot in others),
            "Independent fixture work was not reused.")
    return {affected_id: disposition, **{slot: "reused" for slot in others}}


def verify_document_retry(baseline, status, after, provider):
    original = baseline["native"]
    tasks = source_tasks(status)
    document = baseline["document_assignment"]
    new = {key: row for key, row in after.items() if key not in original}
    require(status.get("state") == "succeeded" and new and
            all(after.get(key) == row for key, row in original.items()) and
            all(row["assignment"] == document and row.get("provider") == provider for row in new.values()),
            "Document retry must preserve the original receipts and refresh only the document reviewer.")
    selected = complete_source_receipts(tasks, after, provider)
    key = selected.get(document)
    expected = {**retained_source_receipts(baseline), document: key}
    require(key in new and tasks.keys() == expected.keys() and selected == expected and
            all(tasks[slot].get("reused") for slot in (baseline["connector_assignment"], baseline["independent_assignment"])),
            "Document retry did not retain an attributable replacement and reuse unrelated work.")
    proofs = source_proofs(tasks[document])
    require(set(proofs).difference(baseline["documentation"]), "No new current version-bound document proof was reported.")
    return proofs, selected


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--controller-source", type=Path,
                        help="local checkout at the tagged build revision for fresh managed CI watch checks")
    parser.add_argument("--runtime", type=Path, required=True)
    parser.add_argument("--provider", choices=sorted(PROVIDERS), required=True)
    parser.add_argument("--scenario", choices=sorted(SCENARIOS), required=True)
    parser.add_argument("--authorize", required=True)
    parser.add_argument("--timeout", type=int, default=900)
    source_phase = parser.add_mutually_exclusive_group()
    source_phase.add_argument("--sources-changed", action="store_true",
                              help="observe changed document bytes, then explicitly retry the affected document task")
    source_phase.add_argument("--sources-revoked", action="store_true",
                              help="observe connector revocation after the changed document is accepted")
    parser.add_argument("--flake-phase", choices=("inspect", "current", "withdrawn"), default="inspect")
    parser.add_argument("--continue-workflow", action="store_true",
                        help="resume or retry the original managed CI or source-baseline workflow")
    parser.add_argument("--recover", help="matching active native claim ID from the original private store")
    args = parser.parse_args()
    if args.scenario != "sources" and (args.sources_changed or args.sources_revoked):
        parser.error("Source phase options require --scenario sources.")
    if args.continue_workflow and (args.scenario not in {"ci", "sources"} or args.sources_changed or args.sources_revoked):
        parser.error("--continue-workflow requires a managed CI or source-baseline scenario.")
    if args.recover is not None and (not args.continue_workflow or not RUN.fullmatch(args.recover)):
        parser.error("--recover requires --continue-workflow and the exact 32-character claim ID.")
    exercise = None
    try:
        config, model = admit(args)
        exercise = Exercise(args, config, model)
        exercise.run()
        print(f"{exercise.state['state'].capitalize()} fixture evidence: {exercise.state_path}")
    except (FixtureError, OSError, subprocess.TimeoutExpired, ValueError, KeyError, TypeError) as err:
        print(f"Fixture incomplete ({type(err).__name__}).", file=sys.stderr)
        if isinstance(err, FixtureError):
            print(str(err), file=sys.stderr)
        if exercise is not None and exercise.state_path.is_file():
            print(f"Retained fixture evidence: {exercise.state_path}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
