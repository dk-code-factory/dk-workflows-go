package main

import (
	"bytes"
	"io"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestStructuredDiagnostics(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	file := filepath.Join(t.TempDir(), "missing.json")
	for _, sub := range []string{"prepare", "reconcile"} {
		var stderr bytes.Buffer
		args := []string{"publication", sub, "--input", file, "--operation", file, "--directory", t.TempDir()}
		if err := runCLI(t.Context(), args, io.Discard, &stderr, loc, true); err == nil {
			t.Fatal("missing file accepted")
		}
		report, err := value.Object(stderr.Bytes())
		d := value.Obj(report["diagnostic"])
		if err != nil || !value.Equal(value.Obj(d["action"])["artifacts"], []any{file}) {
			t.Fatal(stderr.String(), err)
		}
		if sub == "prepare" && (report["status"] != "error" || d["code"] != "evidence_unavailable" || d["dispatched"] != false) {
			t.Fatal(report)
		}
		if sub == "reconcile" && (report["status"] != "blocked" || d["outcome"] != "unknown" || d["dispatched"] != nil) {
			t.Fatal(report)
		}
	}
}
