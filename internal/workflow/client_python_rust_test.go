package workflow

import (
	"os"
	"testing"
)

func TestPythonValidationProfile(t *testing.T) {
	t.Parallel()
	checkClientRecipes(t, pythonProfile(), map[string]string{
		"pyproject.toml":                "[project]\nname = 'alternator-client'\n",
		"tests/unit/test_query_plan.py": "def test_plan():\n    assert True\n",
		"native/Cargo.toml":             "[features]\nextension = []\nconversion-tests = []\n",
	}, []string{"python-3.10-unit", "python-3.11-unit", "python-3.12-unit", "python-3.13-unit", "python-3.14-unit", "native-unit", "native-conversion"}, map[string]string{
		"python-3.10-query-plan": "pytest tests/unit/test_query_plan.py",
		"python-3.11-types":      "mypy alternator/ examples/ tests/unit/ --strict",
		"python-3.14-unit":       "--cov-fail-under=70",
		"native-lint":            "--features extension -- -D warnings",
		"native-extension":       "build --locked --features extension",
		"native-conversion":      "--features conversion-tests --test conversion --test lifecycle",
	})
}

func TestRustValidationProfile(t *testing.T) {
	t.Parallel()
	checkClientRecipes(t, rustProfile(), map[string]string{
		"Cargo.toml":                  "[package]\nname='alternator-client'\n",
		"tests/discovery_shutdown.rs": "#[test] fn shutdown() {}",
	}, []string{"rust-unit", "rust-docs", "rust-hermetic", "rust-compatibility", "rust-certificates"}, map[string]string{
		"rust-format":        "cargo fmt --all -- --check",
		"rust-clippy":        "clippy --locked --all-targets -- -D warnings",
		"rust-compile-tests": "test --locked --no-run --all-targets",
		"rust-discovery":     "test --locked --test discovery_shutdown",
		"rust-compatibility": "test --locked --test dynamodb_compatibility",
		"rust-package":       "cargo package --locked",
	})
}

func TestDockerRustCargo(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_RUST") != "1" {
		t.Skip("requires pinned Rust 1.94.1 image")
	}
	files := map[string]string{
		"Cargo.toml": "[package]\nname = \"alternator-client\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"Cargo.lock": "version = 4\n\n[[package]]\nname = \"alternator-client\"\nversion = \"0.1.0\"\n",
		"src/lib.rs": `pub fn active(stopped: bool) -> bool { !stopped }
#[test] fn active_before_shutdown() { assert!(active(false)); }
`,
		"tests/discovery_shutdown.rs": `#[test] fn stopped_after_shutdown() { assert!(!alternator_client::active(true)); }
`,
	}
	ctx, dir := profileFixture(t, rustProfile(), files, "docker.io/library/rust@sha256:cf9dd0ec73e75f827fe59123fff9dc65af1a1c8363c3c31ee8d7f8ad0b6a5fb2", false)
	runFixtureRecipe(t, ctx, dir, "rust-unit", "active_before_shutdown ... ok")
	runFixtureRecipe(t, ctx, dir, "rust-discovery", "stopped_after_shutdown ... ok")
}
