package clients

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestImprovementApplicability(t *testing.T) {
	t.Parallel()
	first, peer := Catalog()[0], Catalog()[1]
	evidence := value.Map{"source": "match", "docs": "match"}
	input := value.Map{first.Repository(): value.Map{"revision": first.Revision, "evidence": value.Map{"routing": evidence, "compression": evidence}}}
	if len(Candidates(Compare(input), first.Repository())) != 0 {
		t.Fatal("no comparison")
	}
	other := value.Map{"source": "match", "tests": "match"}
	input[peer.Repository()] = value.Map{"revision": peer.Revision, "evidence": value.Map{"routing": other, "compression": other}}
	rows := Candidates(Compare(input), first.Repository())
	if len(rows) != 2 || value.Obj(rows["routing"])["intentional_difference"] != true || value.Obj(rows["compression"])["intentional_difference"] != false {
		t.Fatal(rows)
	}
	evidence["tests"] = "covered"
	if len(Candidates(Compare(input), first.Repository())) != 0 {
		t.Fatal("proposed covered feature")
	}
	matches, err := Related("compression", []any{value.Map{"title": "[coverage/compression] verify", "state": "closed", "html_url": "issue"}, value.Map{"title": "support gzip", "state": "open", "pull_request": value.Map{}, "html_url": "pull"}}, []any{value.Map{"name": "work/zstd"}})
	if err != nil || len(matches) != 3 {
		t.Fatal(matches, err)
	}
}
