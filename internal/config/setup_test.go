package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func setupFile(t *testing.T, root, path, text string) {
	t.Helper()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestSetupCleanAndFreshSessionInspectionDoesNotWrite(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Run targeted tests. Broad validation belongs in CI.")
	setupFile(t, root, "docs/development.md", "Use Go 1.22 and git.\nRun go test ./pkg -run TestParser.")
	setupFile(t, root, "go.mod", "module fixture\n\ngo 1.22\n")
	first, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || !first.Complete || len(first.Sources) != 2 || first.Validation.BroadLocation != "ci" || len(first.Recipes) == 0 {
		t.Fatal(first, err)
	}
	second, err := (Loader{Locations: l.Locations}).InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || !value.Equal(first, second) {
		t.Fatal("fresh inspection changed", first, second, err)
	}
	if _, err = os.Stat(l.Locations.Home); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(l.Locations.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal("inspection initialized private state", entries, err)
	}
}
func TestSetupPrivateSourceSelectionAndSelectiveBlockers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Automation rule")
	setupFile(t, root, "CONTRIBUTING.md", "Human instruction")
	setupFile(t, root, ".gitignore", "AGENTS.md\n")
	policy := value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{"AGENTS.md"}}}
	path, _ := l.admissionPath(repo, "instruction-sources")
	if err := storage.Write(path, policy); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	scope, _ := l.ScopePath(repo)
	if err := storage.Write(scope, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "environment": []any{value.Map{"name": "DK_E9_MISSING_ENVIRONMENT_4691", "kind": "environment", "required": true, "skills": []any{"test:integration"}}}, "integrations": []any{value.Map{"name": "future-connector", "kind": "capability", "required": true, "skills": []any{"test:integration"}}}}}}); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || inventory.Complete || len(inventory.Sources) != 2 {
		t.Fatal(inventory, err)
	}
	if inventory.Sources[0].Selected || !inventory.Sources[1].Selected {
		t.Fatal("saved source override ignored", inventory.Sources)
	}
	selected, err := inventory.Governing("test:unrelated")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.Governing("test:integration"); err == nil {
		t.Fatal("required unavailable integration admitted")
	}
	setupFile(t, root, "AGENTS.md", "Excluded changed content")
	fresh, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	same, err := fresh.Governing("test:unrelated")
	if err != nil || !value.Equal(selected, same) {
		t.Fatal("excluded source invalidated unrelated work", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(original) {
		t.Fatal("inspection migrated source policy")
	}
	policy["policy"] = nil
	if err = storage.Write(path, policy); err != nil {
		t.Fatal(err)
	}
	reset, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || reset.Policy.Mode != "all" || !reset.Sources[0].Selected {
		t.Fatal("legacy reset marker not preserved", reset, err)
	}
}
func TestSetupPartialInventoryBlocksMalformedAndRefreshFailures(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := context.Background()
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "CONTRIBUTING.md", "Valid guidance remains inspectable")
	userPath, _ := l.ScopePath("")
	if err := storage.Write(userPath, value.Map{"schema_version": 2}); err != nil {
		t.Fatal(err)
	}
	repoPath, _ := l.ScopePath(repo)
	if err := storage.Write(repoPath, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "private-rule-index", "error": "refresh unavailable"}}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(userPath)
	inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || inventory.Complete || len(inventory.Sources) != 1 || inventory.Validation != nil || len(inventory.Unresolved) < 2 || inventory.Scopes[1]["status"] != "available" {
		t.Fatal(inventory, err)
	}
	if _, err = inventory.Governing("test:review"); err == nil {
		t.Fatal("failed refresh or malformed settings became defaults")
	}
	after, _ := os.ReadFile(userPath)
	if string(after) != string(before) {
		t.Fatal("inspection rewrote newer scope")
	}
}
func TestSetupUnsafeAndMissingSelectedGuidance(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	outside := t.TempDir()
	setupFile(t, outside, "secret.md", "host text must not be adopted")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "custom", "include": []any{"AGENTS.md", "missing.md"}, "exclude": []any{}}}
	a := testAdmission("sources", repo, value.Map{}, policy)
	a.Domain = "instruction-sources"
	if _, err := l.Admit(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || inventory.Complete {
		t.Fatal(inventory, err)
	}
	for _, s := range inventory.Sources {
		if s.Text != "" || s.Status == "inspected" {
			t.Fatal("unsafe or missing source read", s)
		}
	}
	if _, err = inventory.Governing("test:review"); err == nil {
		t.Fatal("unsafe selected source admitted")
	}
}

func TestSetupReplyBoundaryKeepsIntegrationRequirements(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Repository rules do not govern feedback reply wording")
	path, _ := l.ScopePath(repo)
	raw := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "repo rules", "error": "unavailable"}}}}
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := inventory.Governing("dk-workflows:dk-pr-feedback-reply")
	if err != nil || selected != nil {
		t.Fatal("repository guidance crossed reply boundary", selected, err)
	}
	value.Obj(value.Obj(raw["extensions"])["repository_setup"])["integrations"] = []any{value.Map{"name": "reply-connector", "kind": "capability", "required": true, "skills": []any{"dk-workflows:dk-pr-feedback-reply"}}}
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	inventory, err = l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.Governing("dk-workflows:dk-pr-feedback-reply"); err == nil {
		t.Fatal("reply bypassed required unavailable integration")
	}
}

func TestSetupProjectionWorkBoundAndScopeSemantics(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	setupFile(t, root, "src/one/file.go", "source")
	setupFile(t, root, "other/file.go", "sibling")
	if err := os.Symlink("src", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, packages := range []int{100, 1000} {
		t.Run(fmt.Sprint(packages), func(t *testing.T) {
			t.Parallel()
			inventory := SetupInventory{Directory: root, Sources: []SetupSource{{Path: "AGENTS.md", Scope: ".", Selected: true, Text: "root"}}}
			expanded := []string{"src"}
			for n := 0; n < packages; n++ {
				scope := fmt.Sprintf("src/pkg%d", n)
				inventory.Sources = append(inventory.Sources, SetupSource{Path: scope + "/AGENTS.md", Scope: scope, Selected: true, Text: "selected"})
				expanded = append(expanded, scope, scope+"/AGENTS.md")
				for file := 0; file < 40; file++ {
					expanded = append(expanded, fmt.Sprintf("%s/file%d.go", scope, file))
				}
			}
			inventory.Sources = append(inventory.Sources, SetupSource{Path: "src/excluded/AGENTS.md", Scope: "src/excluded", Selected: false, Status: "unavailable"})
			inventory.Unresolved = []value.Map{{"kind": "guidance", "source": "src/excluded/AGENTS.md", "reason": "excluded"}}
			for _, paths := range [][]string{expanded, {"src"}} {
				work := SetupWork{}
				ctx := WithSetupWorkObserver(context.Background(), func(w SetupWork) {
					work.Projections += w.Projections
					work.ProjectionPaths += w.ProjectionPaths
					work.ProjectionSteps += w.ProjectionSteps
					work.ProjectionDirectoryReads += w.ProjectionDirectoryReads
				})
				// Model the initial, delivery and acceptance projections without any cache.
				for projection := 0; projection < 3; projection++ {
					got, err := inventory.GoverningForContext(ctx, "example:verify", &paths, projection == 1)
					if err != nil || len(value.List(got["sources"])) != packages+1 {
						t.Fatal("scaled projection dropped selected/root guidance or adopted exclusion", err)
					}
				}
				if work.Projections != 3 || work.ProjectionPaths != 3*len(paths) || work.ProjectionSteps > 3*(4*len(paths)+4*len(inventory.Sources)) || work.ProjectionDirectoryReads > 3 {
					t.Fatalf("projection multiplied sources by expanded paths: %+v, paths=%d sources=%d", work, len(paths), len(inventory.Sources))
				}
				t.Logf("packages=%d paths=%d sources=%d work=%+v cartesian_baseline_per_projection=%d", packages, len(paths), len(inventory.Sources), work, len(paths)*(packages+1))
			}
		})
	}
	inventory := SetupInventory{Directory: root, Sources: []SetupSource{
		{Path: "AGENTS.md", Scope: ".", Selected: true},
		{Path: "src/AGENTS.md", Scope: "src", Selected: true},
		{Path: "src/one/AGENTS.md", Scope: "src/one", Selected: true},
		{Path: "src/one/file.go/AGENTS.md", Scope: "src/one/file.go", Selected: true},
		{Path: "src/one/file.go/deeper/AGENTS.md", Scope: "src/one/file.go/deeper", Selected: true},
		{Path: "alias/one/AGENTS.md", Scope: "alias/one", Selected: true},
		{Path: "other/AGENTS.md", Scope: "other", Selected: true},
	}}
	empty := []string{}
	for _, paths := range []*[]string{nil, &empty, &[]string{"src"}, &[]string{"src/one/file.go"}, &[]string{"src/one/missing.go"}, &[]string{"alias"}, &[]string{"other/file.go"}} {
		// Preserve the existing exact file, directory, nil and explicit-empty rules.
		expected := []string{}
		for _, s := range inventory.Sources {
			applies := paths == nil || s.Scope == "."
			if paths != nil {
				for _, p := range *paths {
					if p == s.Scope || strings.HasPrefix(p, s.Scope+"/") {
						applies = true
					}
					if strings.HasPrefix(s.Scope, p+"/") {
						info, err := os.Stat(filepath.Join(root, p))
						applies = applies || (err == nil && info.IsDir())
					}
				}
			}
			if applies {
				expected = append(expected, s.Path)
			}
		}
		got, err := inventory.GoverningFor("example:verify", paths)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, source := range value.List(got["sources"]) {
			names = append(names, value.String(value.Obj(source)["path"]))
		}
		if !value.Equal(names, expected) {
			t.Fatal("scope projection semantics changed", paths, names, expected)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := inventory.GoverningForContext(ctx, "example:verify", &empty, false); err != context.Canceled {
		t.Fatal("projection ignored cancellation", err)
	}
}

func TestSetupGuidanceClassifierKeepsDocumentsAndRejectsArtifacts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ path, kind string }{
		{"CONTRIBUTING", "human"}, {".github/CONTRIBUTING.md", "human"}, {"Contributing-guide.markdown", "human"},
		{"DEVELOPMENT.en.rst", "human"}, {"developing-local.txt", "human"}, {"HACKING.adoc", "human"},
		{"docs/development/README", "human"}, {"docs/development/build.md", "human"}, {"docs/developer/setup.rst", "human"}, {"docs/developers/guide.asciidoc", "human"},
		{"docs/contributing/guide.mdx", "human"}, {"docs/development/guide.html", "human"},
		{"AGENTS.md", "automation"}, {"nested/CLAUDE.local.md", "automation"}, {".cursorrules", "automation"},
		{".github/instructions/go.instructions.md", "automation"}, {".cursor/rules/build.mdc", "automation"}, {".claude/rules/tests.md", "automation"},
		{"docs/development/architecture.png", ""}, {"docs/development/diagram.svg", ""}, {"docs/development/sample.go", ""},
		{"docs/developer/example.py", ""}, {"docs/contributing/archive.zip", ""}, {"contributing-logo.png", ""},
		{"developmentHelper.go", ""}, {"development.config.json", ""}, {"HACKING.exe", ""}, {"contributingFactors.md", ""},
		{".cursor/rules/logo.png", ""}, {".claude/rules/helper.py", ""},
	} {
		if got := sourceKind(test.path); got != test.kind {
			t.Errorf("%s: got %q want %q", test.path, got, test.kind)
		}
	}
}

func TestSetupDiscoverySeparatesGuidanceFromDocumentationAssets(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"all", "human"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			l := loader(t)
			root := t.TempDir()
			repo := "github.com/o/r"
			documents := []string{"CONTRIBUTING", "docs/development/README", "DEVELOPMENT.en.rst", "docs/development/build.adoc", "docs/developer/setup.txt"}
			for _, path := range documents {
				setupFile(t, root, path, "Contributor instructions "+path)
			}
			setupFile(t, root, ".cursor/rules/build.mdc", "Automation instructions")
			artifacts := []string{"docs/development/architecture.png", "docs/development/diagram.svg", "docs/development/sample.go", "contributing-logo.png", "developmentHelper.go", ".cursor/rules/logo.png"}
			for _, path := range artifacts {
				setupFile(t, root, path, "\x89PNG\x00ordinary binary artifact")
			}
			if mode == "human" {
				path, err := l.admissionPath(repo, "instruction-sources")
				if err != nil {
					t.Fatal(err)
				}
				if err := storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": mode, "include": []any{}, "exclude": []any{}}}); err != nil {
					t.Fatal(err)
				}
			}
			inventory, err := l.InspectSetup(context.Background(), root, repo, "", nil)
			if err != nil || !inventory.Complete || len(inventory.Sources) != len(documents)+1 {
				t.Fatal("ordinary assets became guidance or legitimate text disappeared", inventory, err)
			}
			projected, err := inventory.GoverningDeliveryFor("example:verify", nil)
			if err != nil {
				t.Fatal(err)
			}
			expected := len(documents)
			if mode == "all" {
				expected++
			}
			if len(value.List(projected["sources"])) != expected {
				t.Fatal("source choice changed", projected)
			}
			// Automatic filtering cannot waive an exact user-selected artifact.
			path, err := l.admissionPath(repo, "instruction-sources")
			if err != nil {
				t.Fatal(err)
			}
			if err := storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": mode, "include": []any{artifacts[0]}, "exclude": []any{}}}); err != nil {
				t.Fatal(err)
			}
			inventory, err = l.InspectSetup(context.Background(), root, repo, "", nil)
			if err != nil || inventory.Complete {
				t.Fatal("explicit binary source was ignored", inventory, err)
			}
			if _, err := inventory.Governing("example:verify"); err == nil {
				t.Fatal("explicit binary guidance was admitted")
			}
		})
	}
}

func TestSetupSourceEnvelopeRequiresExplicitPolicyField(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := "github.com/o/r"
	for _, raw := range []string{
		`{"version":1,"repository":"github.com/o/r","polciy":{}}`,
		`{"version":1,"repository":"github.com/o/r","polciy":null}`,
		`{"version":1,"repository":"github.com/o/r","policy":null,"extra":true}`,
		`{"version":1,"repository":"github.com/o/r"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			l := loader(t)
			root := t.TempDir()
			setupFile(t, root, "CONTRIBUTING.md", "Keep actual contributor instructions")
			input := fmt.Sprintf(`{"id":"source-envelope","scope":"%s","domain":"instruction-sources","expected":"%s","patch":%s,"request":"Retain the selected instruction sources","source":"user:original","quote":"selected instruction sources"}`, repo, value.MustDigest(value.Map{}), raw)
			decoded, err := value.Object([]byte(input))
			if err != nil {
				t.Fatal(err)
			}
			admission, err := DecodeAdmission(decoded)
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			if _, err := l.admit(ctx, admission, func(string, any) error { writes++; return nil }); err == nil || writes != 0 {
				t.Fatal("malformed JSON source envelope admitted or wrote history", err, writes)
			}
			entries, err := os.ReadDir(l.Locations.Home)
			if err != nil || len(entries) != 0 {
				t.Fatal("invalid proposal initialized configuration", entries, err)
			}
			path, err := l.admissionPath(repo, "instruction-sources")
			if err != nil {
				t.Fatal(err)
			}
			if err := storage.Atomic(path, []byte(raw)); err != nil {
				t.Fatal(err)
			}
			inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
			if err != nil || inventory.Complete {
				t.Fatal("malformed persisted selection became all/default", inventory, err)
			}
			if _, err := inventory.Governing("example:verify"); err == nil || !strings.Contains(err.Error(), "source-policy") {
				t.Fatal("malformed source selection did not block consumption", err)
			}
			saved, err := os.ReadFile(path)
			if err != nil || string(saved) != raw {
				t.Fatal("inspection rewrote malformed selection", string(saved), err)
			}
		})
	}
	// An explicit JSON null remains a valid legacy reset and is retained as such.
	l := loader(t)
	root := t.TempDir()
	setupFile(t, root, "AGENTS.md", "Automation instructions")
	setupFile(t, root, "CONTRIBUTING.md", "Contributor instructions")
	path, err := l.admissionPath(repo, "instruction-sources")
	if err != nil {
		t.Fatal(err)
	}
	initial := value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{}}}
	if err := storage.Write(path, initial); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"id":"explicit-null-reset","scope":"%s","domain":"instruction-sources","expected":"%s","patch":{"version":1,"repository":"%s","policy":null},"request":"Reset source choice","source":"user:original","quote":"Reset source choice"}`, repo, value.MustDigest(initial), repo)
	decoded, err := value.Object([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	admission, err := DecodeAdmission(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Admit(ctx, admission); err != nil {
		t.Fatal(err)
	}
	saved, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	policy, present := saved["policy"]
	if !present || policy != nil {
		t.Fatal("explicit null reset was reinterpreted", saved)
	}
	inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || !inventory.Complete || inventory.PolicySaved || inventory.Policy.Mode != "all" {
		t.Fatal("valid reset no longer works", inventory, err)
	}
	selected, err := inventory.GoverningDeliveryFor("example:verify", nil)
	if err != nil || len(value.List(selected["sources"])) != 2 {
		t.Fatal("reset did not restore actual all-source consumption", selected, err)
	}
	history, err := l.AdmissionHistory(repo, "instruction-sources", admission.ID)
	if err != nil || !value.Equal(value.Obj(history["request"])["patch"], admission.Patch) {
		t.Fatal("reset history lost exact explicit null request", history, err)
	}
}

func TestSetupRejectsParentDirectory(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"include", "exclude"} {
		policy := value.Map{"mode": "all", "include": []any{}, "exclude": []any{}}
		policy[key] = []any{".."}
		if _, err := decodeSourcePolicy("repo", value.Map{"version": 1, "repository": "repo", "policy": policy}); err == nil {
			t.Fatalf("accepted parent directory in %s", key)
		}
	}
}

func TestMalformedSourcePolicyDoesNotPartiallySelectGuidance(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	setupFile(t, root, "AGENTS.md", "Valid guidance")
	const repo = "github.com/o/r"
	path, err := l.admissionPath(repo, "instruction-sources")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"unknown", "custom"} {
		policy := value.Map{"mode": mode, "include": []any{"other.md"}, "exclude": []any{".."}}
		if err = storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": policy}); err != nil {
			t.Fatal(err)
		}
		inventory, err := l.InspectGoverningSetup(t.Context(), root, repo, "", nil)
		if err != nil || inventory.Complete || inventory.PolicySaved || inventory.Policy.Mode != "all" || len(inventory.Policy.Include) != 0 || len(inventory.Sources) != 1 || !inventory.Sources[0].Selected {
			t.Fatal(inventory, err)
		}
		if _, err = inventory.Governing("test:work"); err == nil {
			t.Fatal("invalid source policy lost its blocker")
		}
	}
}
