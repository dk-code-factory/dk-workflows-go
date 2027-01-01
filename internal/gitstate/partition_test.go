package gitstate

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPartitionTree(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	commit := func(name string) string {
		git("add", ".")
		git("commit", "-qm", name)
		return git("rev-parse", "HEAD")
	}
	write("removed", "old")
	target := commit("target")
	git("switch", "-qc", "source")
	git("rm", "removed")
	write("one", "first")
	write("two", "second")
	write("keep", "kept")
	head := commit("source")
	git("rm", "one", "two")
	git("restore", "--source="+target, "--staged", "--worktree", "removed")
	cleanup := commit("cleanup")
	git("switch", "-qc", "part1", target)
	git("rm", "removed")
	write("one", "first")
	first := commit("first")
	git("switch", "-qc", "part2", first)
	write("two", "second")
	second := commit("second")
	parts := []any{value.Map{"branch": "part1", "base": "main", "head": first}, value.Map{"branch": "part2", "base": "part1", "head": second}, value.Map{"branch": "source", "base": "main", "head": cleanup}}
	verify := func(rows []any) error {
		_, err := VerifyPartition(t.Context(), dir, target, head, "source", "main", rows)
		return err
	}
	proof, err := VerifyPartition(t.Context(), dir, target, head, "source", "main", parts)
	if err != nil {
		t.Fatal(err)
	}
	if err = CheckPartitionTrees(t.Context(), dir, proof); err != nil {
		t.Fatal(err)
	}
	value.Obj(value.List(proof["boundaries"])[1])["tree"] = git("rev-parse", "HEAD~1^{tree}")
	if err = CheckPartitionTrees(t.Context(), dir, proof); err == nil {
		t.Fatal("accepted wrong intermediate tree")
	}
	for _, rows := range [][]any{{parts[0], parts[2]}, {parts[1], parts[0], parts[2]}, {parts[0], parts[0], parts[2]}} {
		if err := verify(rows); err == nil {
			t.Fatal(rows)
		}
	}
	git("update-index", "--chmod=+x", "two")
	git("commit", "--amend", "--no-edit")
	value.Obj(parts[1])["head"] = git("rev-parse", "HEAD")
	if err := verify(parts); err == nil {
		t.Fatal("lost mode change")
	}
}
