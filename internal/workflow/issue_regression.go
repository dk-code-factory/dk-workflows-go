package workflow

import (
	"context"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
)

// These checks screen candidate source files. The independent reviewer
// determines relevance and the selected validation stages establish execution.
var regressionMarkers = map[string]*regexp.Regexp{
	"golang":     regexp.MustCompile(`(?m)^\s*func\s+(?:Test|Fuzz|Example)[A-Za-z0-9_]*\s*\(`),
	"java":       regexp.MustCompile(`(?m)^\s*@(?:[\w.]+\.)?(?:Test|ParameterizedTest|RepeatedTest|TestFactory|TestTemplate)\b`),
	"javascript": regexp.MustCompile(`(?m)^\s*(?:it|test)(?:\.\w+)*\s*[(\x60]`),
	"python":     regexp.MustCompile(`(?m)^\s*(?:async\s+)?def\s+test\w*\s*\(`),
	"rust":       regexp.MustCompile(`(?m)^\s*#\[\s*(?:\w+::)*(?:test|rstest|test_case)\b`),
	"cpp":        regexp.MustCompile(`(?m)^\s*(?:TEST|TEST_F|TEST_P|TYPED_TEST|TYPED_TEST_P)\s*\(`),
	"csharp":     regexp.MustCompile(`(?m)^\s*\[\s*(?:[\w.]+\.)?(?:Test|TestCase|TestCaseSource|Theory|Fact)\b`),
}

func regressionLanguage(client, name string) string {
	file := path.Base(name)
	if strings.HasPrefix(name, "scripts/") && strings.HasPrefix(file, "test_") && strings.HasSuffix(file, ".py") {
		return "python"
	}
	switch client {
	case "golang":
		if strings.HasSuffix(name, "_test.go") {
			return client
		}
	case "java":
		if (strings.HasPrefix(name, "src/test/java/") || strings.HasPrefix(name, "src/integration-test/java/")) && strings.HasSuffix(name, ".java") {
			return client
		}
	case "javascript":
		if strings.HasPrefix(name, "test/") && (strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".spec.ts")) {
			return client
		}
	case "python":
		if strings.HasPrefix(name, "native/") && strings.HasSuffix(name, ".rs") {
			return "rust"
		}
		if strings.HasPrefix(name, "tests/") && strings.HasSuffix(name, ".py") && (strings.HasPrefix(file, "test_") || strings.HasSuffix(file, "_test.py")) {
			return client
		}
	case "rust":
		if strings.HasSuffix(name, ".rs") && (strings.HasPrefix(name, "tests/") || strings.HasPrefix(name, "src/")) {
			return client
		}
	case "cpp":
		if strings.HasPrefix(name, "tests/") && (strings.HasSuffix(name, ".cpp") || strings.HasSuffix(name, ".cc")) {
			return client
		}
	case "csharp":
		if (strings.HasPrefix(name, "UnitTests/") || strings.HasPrefix(name, "IntegrationTests/")) && strings.HasSuffix(name, ".cs") {
			return client
		}
	}
	return ""
}

func (r *Runtime) regressionCandidates(ctx context.Context, before gitstate.WorkspaceSnapshot, owned []string) ([]string, error) {
	client, known := strings.CutPrefix(r.Repository, clients)
	candidates := []string{}
	if !known || regressionMarkers[client] == nil {
		for _, name := range owned {
			if before.Files[name].Kind == "file" {
				candidates = append(candidates, name)
			}
		}
		return candidates, nil
	}
	sources := []string{}
	for _, name := range owned {
		if regressionLanguage(client, name) != "" {
			sources = append(sources, name)
		}
	}
	if len(sources) == 0 {
		return candidates, nil
	}
	err := gitstate.ChangedSources(ctx, r.Directory, before, sources, func(name string, data []byte) {
		if utf8.Valid(data) && regressionMarkers[regressionLanguage(client, name)].Match(data) {
			candidates = append(candidates, name)
		}
	})
	return candidates, err
}
