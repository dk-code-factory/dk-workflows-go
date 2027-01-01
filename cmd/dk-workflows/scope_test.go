package main

import (
	"bytes"
	"io"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConfigScopeCommand(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	const parent = "github.com/base/r"
	const child = "github.com/child/r"
	path, err := loader.ScopePath(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 456}}}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = command(t.Context(), []string{"config", "scope", "--repository", child, "--upstream", parent, "--offline", "--skill", "dk-workflows:dk-ci"}, &out, io.Discard, loc)
	if err != nil {
		t.Fatal(err)
	}
	report, err := value.Object(out.Bytes())
	if err != nil || !value.Equal(report["keys"], []string{child, parent, "user"}) || value.Int(value.Obj(value.Obj(report["configuration"])["options"])["timeout_seconds"]) != 456 {
		t.Fatal(report, err)
	}
}
