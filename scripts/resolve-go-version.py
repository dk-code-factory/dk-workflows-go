#!/usr/bin/env python3
"""Resolve the CI's Go selectors before restoring an exact toolchain cache."""

import json
import re
import sys
import urllib.request


def resolve(selector, releases):
    if selector != "stable" and not re.fullmatch(r"1\.\d+\.x", selector):
        raise ValueError("expected stable or 1.MINOR.x")
    versions = []
    for release in releases:
        version = release["version"].removeprefix("go")
        if not release["stable"] or not re.fullmatch(r"1\.\d+(?:\.\d+)?", version):
            continue
        if selector == "stable" or version.startswith(selector[:-1]):
            versions.append(version)
    if not versions:
        raise ValueError(f"no Go release matches {selector}")
    return max(versions, key=lambda version: tuple(map(int, version.split("."))))


if __name__ == "__main__":
    with urllib.request.urlopen("https://go.dev/dl/?mode=json&include=all", timeout=30) as response:
        releases = json.load(response)
    print("version=" + resolve(sys.argv[1], releases))
