package workflow

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestCppValidationProfile(t *testing.T) {
	t.Parallel()
	p := cppProfile()
	files := map[string]string{"tests/query_plan_test.cpp": "// fixture"}
	ctx, dir := clientFixture(t, p, files)
	if ids, err := projectRecipeIDs(ctx, dir); err != nil || slices.Contains(ids, "cpp-integration") {
		t.Fatal(ids, err)
	}
	ctx, dir = profileFixture(t, p, files, isolationFixtureImage, true)
	ops, err := projectOperations(ctx, dir, storage.Locations{}, "cpp-integration")
	if err != nil || len(ops) != 1 || ops[0].tool["fixture"] != scyllaImage {
		t.Fatal(ops, err)
	}
	_, args, err := ops[0].command.arguments()
	if err != nil || !slices.Contains(args, "--no-tests=error") || !slices.Contains(args, "^AwsDynamoDBIntegration[.]DynamoDBOperationsHttp$") {
		t.Fatal(args, err)
	}
}

func dotnetFiles(target string) map[string]string {
	body := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup>` + target + `</PropertyGroup></Project>`
	return map[string]string{libraryProject: body, unitProject: body, integrationProject: body, "UnitTests/KeyRoutingUnitTests.cs": "// fixture", "Library.cs": "public class Library {}"}
}
func TestDotnetValidationProfile(t *testing.T) {
	t.Parallel()
	ctx, dir := clientFixture(t, dotnetProfile(), dotnetFiles("<TargetFramework>net10.0</TargetFramework>"))
	ids, err := defaultSuites(ctx, dir)
	if err != nil || !slices.Equal(ids, []string{"dotnet-net10.0-unit", "dotnet-net10.0-infrastructure"}) {
		t.Fatal(ids, err)
	}
	var expected []string
	for _, framework := range []string{"net8.0", "net9.0", "net10.0"} {
		expected = append(expected, "dotnet-"+framework+"-unit", "dotnet-"+framework+"-infrastructure")
	}
	checkClientRecipes(t, dotnetProfile(), dotnetFiles("<TargetFrameworks>net8.0;net9.0;net10.0</TargetFrameworks>"), expected, map[string]string{
		"dotnet-net8.0-unit":           "--filter Category=Unit --framework net8.0",
		"dotnet-net9.0-infrastructure": "--filter Category=InfrastructureUnit --framework net9.0",
		"dotnet-net10.0-build":         "--framework net10.0",
		"dotnet-pack":                  "pack ScyllaDB.Alternator.csproj --no-restore",
	})
	if err = os.WriteFile(dir+"/"+unitProject, []byte("<Project><PropertyGroup><TargetFramework>$(Injected)</TargetFramework></PropertyGroup></Project>"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = projectRecipeIDs(ctx, dir); err == nil {
		t.Fatal("dynamic target")
	}
}

func runFixtureRecipe(t *testing.T, ctx context.Context, dir, id, want string) {
	t.Helper()
	ops, err := projectOperations(ctx, dir, storage.Locations{}, id)
	if err != nil || len(ops) != 1 {
		t.Fatal(ops, err)
	}
	result, err := ops[0].Execute(ctx)
	if err != nil || !strings.Contains(fmt.Sprint(result["output"]), want) {
		t.Fatal(err, result["output"], result["stderr"])
	}
}

func TestDockerCMakeAlternator(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_CPP") != "1" {
		t.Skip("requires CMake and ScyllaDB images")
	}
	files := map[string]string{
		"CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(dkw LANGUAGES CXX)
enable_testing()
if(NOT ALTERNATOR_CLIENT_CPP_REQUIRE_AWS)
 message(FATAL_ERROR "must require AWS")
endif()
add_executable(check main.cpp)
add_test(NAME AwsDynamoDBIntegration.DynamoDBOperationsHttp COMMAND curl -fsS http://127.0.0.1:8000/)
set_tests_properties(AwsDynamoDBIntegration.DynamoDBOperationsHttp PROPERTIES PASS_REGULAR_EXPRESSION "healthy:")
add_test(NAME Unselected COMMAND check)
`, "main.cpp": "int main(){return 1;}"}
	ctx, dir := profileFixture(t, cppProfile(), files, "scylladb/scylla-toolchain@sha256:14a537cf3815cfa5147ee780356d31b2dc0c3298a3a20089b88d746d4b66d299", true)
	runFixtureRecipe(t, ctx, dir, "cpp-integration", "100% tests passed")
}

func TestDockerDotnetPack(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_DOTNET") != "1" {
		t.Skip("requires pinned .NET SDK")
	}
	ctx, dir := profileFixture(t, dotnetProfile(), dotnetFiles("<TargetFramework>net10.0</TargetFramework>"), "mcr.microsoft.com/dotnet/sdk@sha256:20ea3ff66cb468380b277c332b64cf816a385e44179a11f43fbd9385de4b0f60", false)
	runFixtureRecipe(t, ctx, dir, "dotnet-pack", ".nupkg")
}
