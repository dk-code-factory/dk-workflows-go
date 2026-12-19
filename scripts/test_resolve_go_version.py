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
    def test_stable_orders_minor_and_patch_numbers(self):
        candidates = releases("1.9.12", "1.27.2", "1.27.10", "1.26.99", "1.27.5")
        self.assertEqual(resolver.resolve("stable", candidates), "1.27.10")

    def test_stable_and_minor_selectors_exclude_prereleases(self):
        candidates = releases("1.22rc10", "1.22.2", "1.23rc1", "1.22.10", "1.23.0")
        self.assertEqual(resolver.resolve("stable", candidates), "1.23.0")
        self.assertEqual(resolver.resolve("1.22.x", candidates), "1.22.10")

    def test_stable_ignores_newer_beta_and_release_candidates(self):
        candidates = releases("1.28rc1", "1.28beta10", "1.27.5", "1.27rc3")
        self.assertEqual(resolver.resolve("stable", candidates), "1.27.5")

    def test_unstable_final_version_is_excluded(self):
        candidates = releases("1.27.5")
        candidates.append({"version": "go1.28.0", "stable": False})
        self.assertEqual(resolver.resolve("stable", candidates), "1.27.5")

    def test_missing_release_fails(self):
        for selector in ("stable", "1.22.x"):
            with self.subTest(selector=selector), self.assertRaises(ValueError):
                resolver.resolve(selector, [])
        with self.assertRaises(ValueError):
            resolver.resolve("stable", releases("1.28rc1"))
        with self.assertRaises(ValueError):
            resolver.resolve("1.22.x", releases("1.23.0", "1.22rc1"))

    def test_invalid_selector_fails(self):
        for selector in ("", "latest", "1.22", "1.22rc1", "1.x", "tip"):
            with self.subTest(selector=selector), self.assertRaises(ValueError):
                resolver.resolve(selector, releases("1.22.0"))



if __name__ == "__main__":
    unittest.main()
