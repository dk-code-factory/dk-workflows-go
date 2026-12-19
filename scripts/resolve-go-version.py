#!/usr/bin/env python3
"""Resolve the CI's Go selectors before restoring an exact toolchain cache."""

import json
import re
import sys
import urllib.request


def resolve(selector, releases):
    if selector not in ("latest", "stable") and not re.fullmatch(r"1\.\d+\.x", selector):
        raise ValueError("expected latest, stable or 1.MINOR.x")
    versions = {}
    for release in releases:
        version = release["version"].removeprefix("go")
        match = re.fullmatch(r"1\.(\d+)(?:\.(\d+)|(beta|rc)(\d+))?", version)
        if not match:
            continue
        minor, patch, stage, number = match.groups()
        if selector != "latest" and (not release["stable"] or stage):
            continue
        if selector in ("latest", "stable") or version.startswith(selector[:-1]):
            # Compare numeric components, with beta < rc < final for a minor.
            versions[version] = (
                int(minor), int(patch or 0),
                {"beta": 0, "rc": 1, None: 2}[stage], int(number or 0),
            )
    if not versions:
        raise ValueError(f"no Go release matches {selector}")
    return max(versions, key=versions.get)


def cache_version(version):
    # setup-go stores toolchains under their normalized semver directory.
    match = re.fullmatch(r"(1\.\d+)(beta|rc)(\d+)", version)
    if match:
        minor, stage, number = match.groups()
        return f"{minor}.0-{stage}.{number}"
    return version if version.count(".") == 2 else version + ".0"


if __name__ == "__main__":
    with urllib.request.urlopen("https://go.dev/dl/?mode=json&include=all", timeout=30) as response:
        releases = json.load(response)
    version = resolve(sys.argv[1], releases)
    print("version=" + version)
    print("cache-version=" + cache_version(version))
