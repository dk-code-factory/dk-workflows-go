package alternatives

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestGoverningBody(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	for _, mode := range []string{"chain", "external", "unrelated", "title", "receipt", "ambiguous", "cycle", "wrong PR", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			journal := publication.Journal{Root: t.TempDir()}
			save := func(before, after string, final bool) string {
				t.Helper()
				fields := value.Map{"body": after}
				if final && mode == "title" {
					fields["title"] = "changed"
				}
				prepared, err := journal.Prepare(t.Context(), "edit-pr", pr, value.Map{"url": pr, "body": before, "title": "title"}, value.Map{"kind": "edit-pr", "pr": pr, "fields": fields})
				if err != nil {
					t.Fatal(err)
				}
				path := value.String(prepared["operation"])
				op, err := journal.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				op["status"] = "verified"
				op["intent"] = value.Map{"operation_id": op["operation_id"], "request_hash": op["request_hash"]}
				op["receipt"] = value.Map{"url": pr, "body": after, "title": "title"}
				if mode == "receipt" && final {
					value.Obj(op["receipt"])["body"] = "different"
				}
				if err := storage.Write(path, op); err != nil {
					t.Fatal(err)
				}
				return path
			}
			render := func(body, content string) string {
				name := "Alternatives decisions"
				if mode == "legacy" {
					name = "Architecture decisions"
				}
				result, err := replaceNamedDecision(body, "Decisions", content, name)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			initial := "Original\r\n"
			first := render(initial, "first")
			second := render(first, "second")
			want := initial
			if mode == "cycle" {
				initial = render(initial, "previous")
				save(first, initial, false)
			}
			save(initial, first, false)
			if mode == "ambiguous" {
				save(render(first, "other"), first, false)
			}
			if mode == "unrelated" {
				second = "external\n" + second
			}
			path := save(first, second, true)
			target := pr
			if mode == "wrong PR" {
				target = pr + "0"
			}
			if mode == "external" {
				second += "external"
				want = second
			}
			got, err := GoverningBody(journal, target, path, second, "Decisions")
			if mode == "chain" || mode == "external" || mode == "legacy" {
				if err != nil || got != want {
					t.Fatal(got, err)
				}
			} else if err == nil {
				t.Fatal("accepted", mode, got)
			}
		})
	}
}
