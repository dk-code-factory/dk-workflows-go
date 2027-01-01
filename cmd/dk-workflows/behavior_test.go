package main

import (
	"bytes"
	"io"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBehaviorCommand(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	for _, arg := range []string{"--roles", "--section=sources"} {
		var out bytes.Buffer
		err := command(t.Context(), []string{"config", "behavior-show", "--skill", "dk-workflows:dk-ci", "--directory", t.TempDir(), arg}, &out, io.Discard, loc)
		if err != nil {
			t.Fatal(err)
		}
		report, err := value.Object(out.Bytes())
		if err != nil || report["effective"] != nil || report["default"] != nil || arg == "--roles" && len(value.List(report["roles"])) < 2 || arg != "--roles" && report["sources"] == nil {
			t.Fatal(report, err)
		}
	}
}
