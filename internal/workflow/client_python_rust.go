package workflow

func pythonProfile() clientProfile {
	p := clientProfile{
		repository: clients + "python",
		required:   []string{"Makefile", "pyproject.toml", "native/Cargo.toml", "native/Cargo.lock", "native/rust-toolchain.toml", ".github/workflows/ci.yml", ".github/workflows/native.yml"},
		ci:         []string{"Python 3.10–3.14: make install, test-unit", "Python 3.11: make lint, test-integration", "Rust 1.94.1: native extension, Clippy, conversion and lifecycle", "Native wheels: manylinux x86_64, macOS x86_64/arm64, Windows amd64"},
	}
	for _, v := range []string{"3.10", "3.11", "3.12", "3.13", "3.14"} {
		add := func(id string, kind ValidationKind, args ...string) {
			r := clientRecipe{id: "python-" + v + "-" + id, kind: kind, tool: "uv", args: append([]string{"run", "--offline", "--no-sync"}, args...), runtime: "python-" + v}
			if kind == TargetedTest {
				r.target = "tests/unit/test_query_plan.py"
			}
			p.recipes = append(p.recipes, r)
		}
		add("compile", BroadBuild, "python", "-m", "compileall", "-q", "alternator/", "tests/", "examples/")
		add("unit", BroadSuite, "pytest", "tests/unit/", "-v", "--tb=short", "--timeout=60", "--cov=alternator", "--cov-report=xml", "--cov-report=term-missing", "--cov-fail-under=70")
		add("query-plan", TargetedTest, "pytest", "tests/unit/test_query_plan.py", "--timeout=60")
		if v == "3.11" {
			add("lint", BroadLinter, "ruff", "check", "alternator/", "tests/", "examples/")
			add("format", BroadFormatter, "ruff", "format", "--check", "alternator/", "tests/", "examples/")
			add("types", BroadLinter, "mypy", "alternator/", "examples/", "tests/unit/", "--strict")
			p.recipes = append(p.recipes, clientRecipe{id: "python-package", kind: BroadBuild, tool: "uv", args: []string{"build", "--offline"}, runtime: "python-3.11"})
		}
	}
	native := func(id string, kind ValidationKind, args ...string) {
		p.recipes = append(p.recipes, clientRecipe{id: "native-" + id, kind: kind, tool: "cargo", args: args, runtime: "rust-native"})
	}
	native("format", BroadFormatter, "fmt", "--all", "--check")
	native("extension", BroadBuild, "build", "--locked", "--features", "extension")
	native("lint", BroadLinter, "clippy", "--locked", "--all-targets", "--features", "extension", "--", "-D", "warnings")
	native("unit", BroadSuite, "test", "--locked")
	native("conversion-lint", BroadLinter, "clippy", "--locked", "--all-targets", "--features", "conversion-tests", "--", "-D", "warnings")
	native("conversion", BroadSuite, "test", "--locked", "--features", "conversion-tests", "--test", "conversion", "--test", "lifecycle")
	return p
}

func rustProfile() clientProfile {
	p := clientProfile{
		repository: clients + "rust",
		required:   []string{"Makefile", "Cargo.toml", "Cargo.lock", "deny.toml", ".github/workflows/ci.yml"},
		ci:         []string{"Rust 1.94.1: make static-checks, security-checks, package-check", "Rustdoc nightly-2026-06-23: DynamoDB compatibility", "make test-all: portable, server and CCM tests"},
	}
	add := func(id string, kind ValidationKind, args ...string) {
		r := clientRecipe{id: "rust-" + id, kind: kind, tool: "cargo", args: args, runtime: "rust-1.94.1"}
		if kind == TargetedTest {
			r.target = "tests/discovery_shutdown.rs"
		}
		p.recipes = append(p.recipes, r)
	}
	add("format", BroadFormatter, "fmt", "--all", "--", "--check")
	add("check", BroadBuild, "check", "--locked", "--all-targets")
	add("clippy", BroadLinter, "clippy", "--locked", "--all-targets", "--", "-D", "warnings")
	add("compile-tests", BroadBuild, "test", "--locked", "--no-run", "--all-targets")
	add("release-build", BroadBuild, "build", "--release", "--locked")
	add("unit", BroadSuite, "test", "--locked", "--lib")
	add("docs", BroadSuite, "test", "--locked", "--doc")
	add("hermetic", BroadSuite, "test", "--locked", "--test", "non_success_connection_reuse_tests", "--test", "discovery_shutdown")
	add("discovery", TargetedTest, "test", "--locked", "--test", "discovery_shutdown")
	add("compatibility", BroadSuite, "test", "--locked", "--test", "dynamodb_compatibility")
	add("certificates", BroadSuite, "test", "--locked", "--test", "native_ca_discovery")
	add("package", BroadBuild, "package", "--locked", "--allow-dirty")
	return p
}
