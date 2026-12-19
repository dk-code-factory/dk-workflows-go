#!/usr/bin/env python3
"""Check Go release selection without network access."""

import importlib.util
from pathlib import Path
import unittest


spec = importlib.util.spec_from_file_location(
    "resolve_go_version", Path(__file__).with_name("resolve-go-version.py")
)
resolver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(resolver)


def releases(*versions):
    return [
        {"version": "go" + version, "stable": "beta" not in version and "rc" not in version}
        for version in versions
    ]


class ResolveTest(unittest.TestCase):
    def test_latest_orders_minor_patch_and_prerelease_numbers(self):
        ordered = [
            "1.9.12", "1.20beta2", "1.20beta10", "1.20rc2", "1.20rc10",
            "1.20", "1.20.2", "1.20.10", "1.21beta1", "1.21rc1",
            "1.21.0", "1.21.1", "1.22rc1",
        ]
        for index, expected in enumerate(ordered):
            with self.subTest(expected=expected):
                candidates = releases(*reversed(ordered[:index + 1]))
                self.assertEqual(resolver.resolve("latest", candidates), expected)

    def test_stable_and_minor_selectors_exclude_prereleases(self):
        candidates = releases("1.22rc10", "1.22.2", "1.23rc1", "1.22.10", "1.23.0")
        self.assertEqual(resolver.resolve("stable", candidates), "1.23.0")
        self.assertEqual(resolver.resolve("1.22.x", candidates), "1.22.10")

    def test_latest_uses_stable_when_no_newer_prerelease_exists(self):
        candidates = releases("1.27rc3", "1.27.0", "1.27.5")
        self.assertEqual(resolver.resolve("latest", candidates), "1.27.5")

    def test_unsupported_versions_are_ignored(self):
        candidates = releases("1.28rc1", "devel", "1.29rc1-custom", "1.29beta", "2.0.0")
        self.assertEqual(resolver.resolve("latest", candidates), "1.28rc1")

    def test_missing_release_fails(self):
        for selector in ("latest", "stable", "1.22.x"):
            with self.subTest(selector=selector), self.assertRaises(ValueError):
                resolver.resolve(selector, [])
        with self.assertRaises(ValueError):
            resolver.resolve("stable", releases("1.28rc1"))
        with self.assertRaises(ValueError):
            resolver.resolve("1.22.x", releases("1.23.0", "1.22rc1"))

    def test_invalid_selector_fails(self):
        for selector in ("", "1.22", "1.22rc1", "1.x", "tip"):
            with self.subTest(selector=selector), self.assertRaises(ValueError):
                resolver.resolve(selector, releases("1.22.0"))

    def test_toolchain_cache_uses_setup_go_semver(self):
        for native, normalized in (
            ("1.28beta10", "1.28.0-beta.10"),
            ("1.28rc1", "1.28.0-rc.1"),
            ("1.28.0", "1.28.0"),
            ("1.27.5", "1.27.5"),
            ("1.20", "1.20.0"),
        ):
            with self.subTest(version=native):
                self.assertEqual(resolver.cache_version(native), normalized)


if __name__ == "__main__":
    unittest.main()
