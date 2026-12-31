package workflow

import "testing"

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
