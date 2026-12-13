package plugin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCheckedInPluginIsCompleteAndMatchesGeneratedCatalog(t *testing.T) {
	t.Parallel()
	files, err := Bundle()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..")
	for name, want := range files {
		actual, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || !bytes.Equal(want, actual) {
			t.Fatalf("plugin asset %s is stale; regenerate using go run ./cmd/plugin-assets: %v", name, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(config.Catalog()) {
		t.Fatal("plugin skills do not match Go catalog")
	}
	for _, entry := range entries {
		name := entry.Name()
		body, err := os.ReadFile(filepath.Join(root, "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(body), "\n")
		if len(lines) > 20 || len(lines) < 5 || lines[0] != "---" || lines[1] != "name: "+name || !strings.HasPrefix(lines[2], "description: ") {
			t.Fatal("invalid or non-thin skill", name)
		}
		var description string
		if json.Unmarshal([]byte(strings.TrimPrefix(lines[2], "description: ")), &description) != nil || description == "" {
			t.Fatal("invalid skill description", name)
		}
	}
	for _, host := range []string{"codex", "claude"} {
		manifest, err := value.Object(files["."+host+"-plugin/plugin.json"])
		if err != nil {
			t.Fatal(err)
		}
		if manifest["version"] != Version || manifest["skills"] != "./skills/" {
			t.Fatal(manifest)
		}
		mcpPath := strings.TrimPrefix(value.String(manifest["mcpServers"]), "./")
		mcp, err := value.Object(files[mcpPath])
		if err != nil {
			t.Fatal(err)
		}
		server := value.Obj(value.Obj(mcp["mcpServers"])["dk_workflows_go"])
		if server["command"] != "dk-workflows" || server["type"] != "stdio" {
			t.Fatal(server)
		}
		args := value.List(server["args"])
		if len(args) != 4 || args[0] != "plugin" || args[1] != "serve" || args[2] != "--provider" || args[3] != host {
			t.Fatal("plugin does not start Go directly", server)
		}
	}
}
