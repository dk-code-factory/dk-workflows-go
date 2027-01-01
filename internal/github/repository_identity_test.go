package github

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestPullRepositoryConsistency(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"name", "owner", "id", "node_id", "same", "missing", ""} {
		m := lifecyclePull()
		base := value.Obj(value.Obj(m["base"])["repo"])
		base["id"], base["node_id"] = 1, "base"
		head := value.Map{"id": 2, "node_id": "fork", "owner": value.Map{"login": "User"}, "name": "r", "full_name": "user/R"}
		value.Obj(m["head"])["repo"] = head
		switch bad {
		case "name":
			head["name"] = "another"
		case "owner":
			head["owner"] = value.Map{"login": "different"}
		case "id", "node_id":
			head[bad] = base[bad]
		case "same":
			head["full_name"] = "o/r"
			delete(head, "owner")
		case "missing":
			value.Obj(m["head"])["repo"] = nil
		}
		_, err := ObservePullMetadata("github.com/o/r", "https://github.com/o/r/pull/1", m)
		if (err == nil) != (bad == "") {
			t.Fatal(bad, err)
		}
	}
}
