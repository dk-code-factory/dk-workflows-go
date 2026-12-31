package workflow

// Each version has a distinct operation identity and execution receipt.
// A targeted operation names a specific unit class or Vitest source file.
func javaProfile() clientProfile {
	p := clientProfile{
		repository: clients + "java",
		required:   []string{"pom.xml", "Makefile", "checkstyle.xml", ".github/workflows/continuous-integration.yml"},
		ci:         []string{"JDK 25: make lint", "JDK 11, 17: make compile, compile-test, compile-demo, test-unit, test-integration"},
	}
	add := func(version, id string, kind ValidationKind, args ...string) {
		recipe := clientRecipe{id: "java-" + version + "-" + id, kind: kind, tool: "mvn", args: append([]string{"--offline", "--batch-mode", "--no-transfer-progress"}, args...), runtime: "jdk-" + version}
		if kind == TargetedTest {
			recipe.target = "src/test/java/com/scylladb/alternator/LazyQueryPlanTest.java"
		}
		p.recipes = append(p.recipes, recipe)
	}
	add("25", "lint", BroadLinter, "license:check", "fmt:check", "checkstyle:check", "compile", "test-compile")
	add("25", "format", BroadFormatter, "fmt:check")
	for _, version := range []string{"11", "17"} {
		add(version, "compile", BroadBuild, "compile", "test-compile")
		add(version, "unit", BroadSuite, "test")
		add(version, "query-plan", TargetedTest, "-Dtest=com.scylladb.alternator.LazyQueryPlanTest", "-Dsurefire.failIfNoSpecifiedTests=true", "test")
		add(version, "package", BroadBuild, "-DskipTests", "package")
	}
	return p
}

func javascriptProfile() clientProfile {
	p := clientProfile{
		repository: clients + "javascript",
		required:   []string{"package.json", "package-lock.json", "tsconfig.json", "vitest.config.ts", "Makefile", ".github/workflows/ci.yml"},
		ci:         []string{"Node 22, 24 with npm 11.19.1: npm ci, npm run verify, make test-all", "Release tooling: Python unittest and Node 24 policy tests"},
	}
	for _, version := range []string{"22", "24"} {
		add := func(id string, kind ValidationKind, args ...string) {
			recipe := clientRecipe{id: "node-" + version + "-" + id, kind: kind, tool: "npm", args: append([]string{"--offline"}, args...), runtime: "node-" + version}
			if kind == TargetedTest {
				recipe.target = "test/query-plan.test.ts"
			}
			p.recipes = append(p.recipes, recipe)
		}
		add("typecheck", BroadBuild, "run", "typecheck")
		add("build", BroadBuild, "run", "build")
		add("lint", BroadLinter, "run", "lint")
		add("unit", BroadSuite, "test")
		add("query-plan", TargetedTest, "test", "--", "test/query-plan.test.ts")
		add("package", BroadBuild, "pack", "--dry-run")
	}
	return p
}
