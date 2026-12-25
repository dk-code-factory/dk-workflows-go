"""Verify the installed development entry points in an extracted host archive."""

import json
import os
import pathlib
import re
import subprocess
import sys


def check(condition, message):
    if not condition:
        raise SystemExit(message)


def run(args, env, input_text=None):
    return subprocess.run(args, env=env, input=input_text, text=True, check=True,
                          stdout=subprocess.PIPE, timeout=30).stdout


def discover(package, host, env, runtime):
    manifest = json.loads((package / f".{host}-plugin/plugin.json").read_text())
    config = json.loads((package / manifest["mcpServers"]).read_text())
    server = config["mcpServers"]["dk_workflows_go"]
    check(server["type"] == "stdio" and server["command"] == "dk-workflows",
          f"{host} manifest does not launch the packaged Go MCP server")
    check(server["args"] == ["plugin", "serve", "--provider", host],
          f"{host} manifest has unexpected MCP arguments")
    messages = [
        {"id": 1, "method": "initialize", "params": {"protocolVersion": "2025-06-18"}},
        {"method": "notifications/initialized"},
        {"id": 2, "method": "tools/list"},
    ]
    request = "".join(json.dumps({"jsonrpc": "2.0", **message}) + "\n" for message in messages)
    output = run([server["command"], *server["args"], "--runtime", runtime], env, request)
    replies = {row["id"]: row["result"] for row in map(json.loads, output.splitlines())}
    check(replies[1]["serverInfo"]["name"] == "dk-workflows-go", f"unexpected {host} MCP server")
    tools = {tool["name"]: tool["inputSchema"] for tool in replies[2]["tools"]}
    for name in ("inspect_setup", "start_workflow", "workflow_status", "wait_workflow",
                 "list_workflows", "resume_workflow", "answer_workflow"):
        check(name in tools, f"{host} archive does not expose {name}")
    check({"skill", "directory", "request"} <= set(tools["start_workflow"]["required"])
          and "development" in tools["start_workflow"]["properties"],
          f"{host} MCP server cannot admit the packaged development request")
    check(set(tools["resume_workflow"]["required"]) == {"id"}, f"unexpected {host} resume inputs")
    answer_fields = {"id", "question", "governing", "statement", "interpretation"}
    check(set(tools["answer_workflow"]["required"]) == answer_fields, f"unexpected {host} answer inputs")


def main(package, root):
    root.mkdir(mode=0o700)
    guard = root / "guard"
    guard.mkdir()
    gh = guard / "gh"
    gh.write_text('#!/bin/sh\n: > "$DK_RELEASE_SMOKE_UNEXPECTED_GH"\nexit 1\n')
    gh.chmod(0o700)
    unexpected_gh = root / "unexpected-gh"
    env = {
        "PATH": os.pathsep.join((str(guard), str(package), os.environ["PATH"])),
        "XDG_CONFIG_HOME": str(root / "config"),
        "XDG_STATE_HOME": str(root / "state"),
        "XDG_DATA_HOME": str(root / "data"),
        "XDG_CACHE_HOME": str(root / "cache"),
        "GIT_ALLOW_PROTOCOL": "file",
        "GOTOOLCHAIN": "local",
        "GOPROXY": "off",
        "GOSUMDB": "off",
        "DK_RELEASE_SMOKE_UNEXPECTED_GH": str(unexpected_gh),
    }
    runtime = root / "no-provider-runtime"
    for host in ("codex", "claude"):
        discover(package, host, env, runtime)

    checkout = root / "checkout"
    run(["git", "init", "-q", "--initial-branch=main", checkout], env)
    run(["git", "-C", checkout, "-c", "user.name=Offline Fixture", "-c",
         "user.email=offline@example.test", "commit", "-q", "--allow-empty", "-m", "Fixture"], env)
    examples = package / "examples/development"
    request = json.loads((examples / "request.json").read_text())
    request["directory"] = str(checkout)
    input_path = root / "request.json"
    binary = package / "dk-workflows"
    for mode in ("ci", "local"):
        settings = root / mode / "dk-workflows/v2/user.json"
        settings.parent.mkdir(parents=True)
        settings.write_bytes((examples / f"settings-{mode}.json").read_bytes())
        isolated = {**env, "XDG_CONFIG_HOME": str(root / mode),
                    "XDG_STATE_HOME": str(root / f"state-{mode}")}
        selected = json.loads(run([binary, "config", "--skill", "dk-workflows:dk-pr-iter",
                                   "--directory", checkout], isolated))
        configured = json.loads(settings.read_text())["skill_defaults"]["dk-workflows:dk-pr-iter"]["options"]
        check(selected["options"]["routes"]["own_pr"] == configured["routes"]["own_pr"],
              f"{mode} packaged settings did not select the documented iteration route")
        request["development"]["admission_key"] = f"release-smoke-{mode}"
        input_path.write_text(json.dumps(request))
        args = [binary, "develop"]
        first = json.loads(run([*args, "start", "--input", input_path, "--runtime", runtime], isolated))
        identity = first.get("id", "")
        check(re.fullmatch("[0-9a-f]{32}", identity), f"{mode} development request was not admitted")
        for invocation in (["status"], ["resume", "--runtime", runtime]):
            retained = json.loads(run([*args, *invocation, "--id", identity], isolated))
            check(retained["id"] == identity and retained["state"] == "blocked"
                  and retained["result"]["report"]["prerequisite"] == "native-model",
                  f"{mode} packaged development did not preserve the original offline run: {retained}")
            profile = retained["validation_profile"]
            check(profile["broad_location"] == mode
                  and profile["targeted_tests"] == request["validation"]["targeted_tests"],
                  f"{mode} packaged development selected the wrong validation profile")
    check(not unexpected_gh.exists() and not runtime.exists(),
          "development release smoke attempted GitHub access or prepared a provider runtime")


if __name__ == "__main__":
    main(*(pathlib.Path(arg).resolve() for arg in sys.argv[1:]))
