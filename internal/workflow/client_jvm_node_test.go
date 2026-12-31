package workflow

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func checkClientRecipes(t *testing.T, p clientProfile, files map[string]string, suites []string, checks map[string]string) {
	t.Helper()
	ctx, dir := clientFixture(t, p, files)
	ids, err := defaultSuites(ctx, dir)
	if err != nil || !slices.Equal(ids, suites) {
		t.Fatal(ids, err)
	}
	ops, err := projectOperations(ctx, dir, storage.Locations{})
	if err != nil || len(ops) != len(p.recipes) {
		t.Fatal(len(ops), err)
	}
	seen := map[string]bool{}
	for _, op := range ops {
		kind, ok := projectOperationKind(op.ID)
		if !ok || kind != op.Kind || seen[op.ID] {
			t.Fatal(op.ID, kind)
		}
		seen[op.ID] = true
		name, args, err := op.command.arguments()
		if err != nil || op.command.client == nil || op.tool["runtime"] != op.command.client.runtime {
			t.Fatal(op, err)
		}
		if _, err = projectProcessCommand(t.Context(), *op.command); err == nil {
			t.Fatal("host execution allowed", name)
		}
		if op.Kind == TargetedTest && (len(op.Tests) != 1 || op.Tests[0].Path != op.command.client.target || op.Effect != ValidationTestEffect) {
			t.Fatal(op)
		}
		if want, ok := checks[op.ID]; ok {
			if !strings.Contains(name+" "+strings.Join(args, " "), want) {
				t.Fatal(op.ID, name, args, want)
			}
			delete(checks, op.ID)
		}
	}
	if len(checks) > 0 {
		t.Fatal("missing recipes", checks)
	}
	if err = os.Remove(dir + "/" + p.required[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = projectRecipeIDs(ctx, dir); err == nil {
		t.Fatal("accepted incomplete client")
	}
}

func TestJavaValidationProfile(t *testing.T) {
	t.Parallel()
	checkClientRecipes(t, javaProfile(), map[string]string{
		"pom.xml": "<project/>",
		"src/test/java/com/scylladb/alternator/LazyQueryPlanTest.java": "package com.scylladb.alternator; class LazyQueryPlanTest {}",
	}, []string{"java-11-unit", "java-17-unit"}, map[string]string{
		"java-25-lint":       "license:check fmt:check checkstyle:check",
		"java-11-compile":    "compile test-compile",
		"java-17-query-plan": "-Dtest=com.scylladb.alternator.LazyQueryPlanTest",
		"java-17-package":    "-DskipTests package",
	})
}

func TestJavaScriptValidationProfile(t *testing.T) {
	t.Parallel()
	checkClientRecipes(t, javascriptProfile(), map[string]string{
		"package.json":            `{"scripts":{"test":"vitest run"}}`,
		"test/query-plan.test.ts": "import { test } from 'vitest'",
	}, []string{"node-22-unit", "node-24-unit"}, map[string]string{
		"node-22-typecheck":  "npm --offline run typecheck",
		"node-24-build":      "run build",
		"node-24-query-plan": "test -- test/query-plan.test.ts",
		"node-22-package":    "pack --dry-run",
		"node-24-lint":       "run lint",
	})
}
