package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPublicationContext(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	j, err := publication.New(loc, dir)
	if err != nil {
		t.Fatal(err)
	}
	const target = "https://github.com/o/r/pull/1"
	op, err := j.Prepare(t.Context(), "edit-pr", target, value.Map{}, value.Map{"title": "private title"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"show", "reconcile", "inspect-reply"} {
		args := []string{"publication", sub, "--directory", dir, "--operation", value.String(op["operation"])}
		for _, flag := range []string{"--kind=request-review", "--pr=" + target + "0"} {
			var out bytes.Buffer
			if err = command(t.Context(), append(args, flag), &out, io.Discard, loc); err == nil || !strings.Contains(err.Error(), "conflicts") || out.Len() != 0 {
				t.Fatal(err, out.String())
			}
		}
		if sub == "show" {
			var out bytes.Buffer
			if err = command(t.Context(), append(args, "--pr", target), &out, io.Discard, loc); err != nil || !strings.Contains(out.String(), "private title") {
				t.Fatal(err, out.String())
			}
		}
	}
}
