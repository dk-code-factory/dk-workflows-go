package workflow

import (
	"bytes"
	"encoding/xml"
	"errors"
	"slices"
	"strings"
)

func cppProfile() clientProfile {
	return clientProfile{
		repository: clients + "cpp",
		required:   []string{"CMakeLists.txt", "Makefile", "VERSION", ".github/workflows/tests.yml"},
		recipes: []clientRecipe{
			{"cpp-build", BroadBuild, "cmake", []string{"--build", "build", "--parallel", "2"}, "cpp", ""},
			{"cpp-check", BroadLinter, "cmake", []string{"--build", "build", "--parallel", "2"}, "cpp-warnings", ""},
			{"cpp-unit", BroadSuite, "ctest", []string{"--test-dir", "build", "--output-on-failure", "--no-tests=error", "-E", "Integration"}, "cpp-tests", ""},
			{"cpp-query-plan", TargetedTest, "ctest", []string{"--test-dir", "build", "--output-on-failure", "--no-tests=error", "-R", "^QueryPlan[.]"}, "cpp-tests", "tests/query_plan_test.cpp"},
			{"cpp-integration", BroadSuite, "ctest", []string{"--test-dir", "build", "--output-on-failure", "--no-tests=error", "-R", "^AwsDynamoDBIntegration[.]DynamoDBOperationsHttp$"}, "cpp-integration", ""},
			{"cpp-install", BroadBuild, "cmake", []string{"--install", "build", "--prefix", "/work/package"}, "cpp-tests", ""},
		},
		ci: []string{"tests.yml: make build, check, test-unit, test-integration, scylla-stop", "AWS adapter required for integration including TLS and authorization"},
	}
}

const libraryProject = "ScyllaDB.Alternator.csproj"
const unitProject = "UnitTests/ScyllaDB.Alternator.Test.csproj"
const integrationProject = "IntegrationTests/ScyllaDB.Alternator.Test.csproj"

func dotnetProfile() clientProfile {
	p := clientProfile{
		repository: clients + "csharp",
		required:   []string{libraryProject, unitProject, integrationProject, "ScyllaDB.Alternator.sln", "Makefile", ".github/workflows/continuous-integration.yml"},
		ci:         []string{".NET SDK 10.0.x: make check, build, try-get, test-unit, test-infrastructure and CCM test-integration"},
	}
	for _, framework := range []string{"net8.0", "net9.0", "net10.0"} {
		add := func(id string, kind ValidationKind, args ...string) {
			r := clientRecipe{id: "dotnet-" + framework + "-" + id, kind: kind, tool: "dotnet", runtime: "dotnet", args: append(args, "--framework", framework, "--configuration", "Release", "--no-restore")}
			if kind == TargetedTest {
				r.target = "UnitTests/KeyRoutingUnitTests.cs"
			}
			p.recipes = append(p.recipes, r)
		}
		add("build", BroadBuild, "build", libraryProject)
		add("unit", BroadSuite, "test", unitProject, "--filter", "Category=Unit")
		add("infrastructure", BroadSuite, "test", integrationProject, "--filter", "Category=InfrastructureUnit")
		add("routing", TargetedTest, "test", unitProject, "--filter", "FullyQualifiedName~ScyllaDB.Alternator.KeyRoutingUnitTests&Category=Unit")
	}
	p.recipes = append(p.recipes,
		clientRecipe{id: "dotnet-format", kind: BroadFormatter, tool: "dotnet", runtime: "dotnet", args: []string{"format", libraryProject, "--no-restore", "--verify-no-changes", "--severity", "warn"}},
		clientRecipe{id: "dotnet-pack", kind: BroadBuild, tool: "dotnet", runtime: "dotnet", args: []string{"pack", libraryProject, "--no-restore", "--configuration", "Release", "--output", "/work/package"}})
	return p
}

// Only unconditional, common target frameworks from the closed catalog are
// supported. Never evaluate MSBuild code during discovery.
func selectFrameworks(dir string, p *clientProfile) error {
	var targets []string
	for _, name := range []string{libraryProject, unitProject, integrationProject} {
		data, err := regularGoInput(dir, name)
		if err != nil {
			return err
		}
		var project struct {
			XMLName xml.Name `xml:"Project"`
			Groups  []struct {
				Condition string `xml:"Condition,attr"`
				Fields    []struct {
					XMLName   xml.Name
					Condition string `xml:"Condition,attr"`
					Text      string `xml:",chardata"`
				} `xml:",any"`
			} `xml:"PropertyGroup"`
		}
		if xml.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &project) != nil {
			return errors.New("invalid .NET project")
		}
		var selected []string
		for _, group := range project.Groups {
			for _, field := range group.Fields {
				if field.XMLName.Local != "TargetFramework" && field.XMLName.Local != "TargetFrameworks" {
					continue
				}
				if group.Condition != "" || field.Condition != "" || selected != nil {
					return errors.New("ambiguous .NET target")
				}
				for _, target := range strings.Split(field.Text, ";") {
					target = strings.TrimSpace(target)
					if !slices.Contains([]string{"net8.0", "net9.0", "net10.0"}, target) || slices.Contains(selected, target) {
						return errors.New("unsupported .NET target")
					}
					selected = append(selected, target)
				}
			}
		}
		slices.Sort(selected)
		if len(selected) == 0 || targets != nil && !slices.Equal(selected, targets) {
			return errors.New("inconsistent .NET targets")
		}
		targets = selected
	}
	p.recipes = slices.DeleteFunc(p.recipes, func(r clientRecipe) bool {
		i := slices.Index(r.args, "--framework")
		return i >= 0 && !slices.Contains(targets, r.args[i+1])
	})
	return nil
}
