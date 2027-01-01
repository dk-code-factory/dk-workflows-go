package github

import (
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The native client reads REST directly. Reject inconsistent repository
// metadata before using a branch, including aliases of the same numeric ID.
func consistentRepositories(head, base value.Map) bool {
	for _, m := range []value.Map{head, base} {
		if m == nil {
			continue
		}
		owner, name, ok := strings.Cut(value.String(m["full_name"]), "/")
		if !ok || !remotePart.MatchString(owner) || !remotePart.MatchString(name) || name == "." || name == ".." || owner == "." || owner == ".." {
			return false
		}
		if m["name"] != nil && !strings.EqualFold(name, value.String(m["name"])) {
			return false
		}
		if m["owner"] != nil && !strings.EqualFold(owner, value.String(value.Obj(m["owner"])["login"])) {
			return false
		}
		if m["id"] != nil && (value.Int(m["id"]) <= 0 || !value.Equal(m["id"], value.Int(m["id"]))) {
			return false
		}
		if m["node_id"] != nil && !value.Text(m["node_id"]) {
			return false
		}
	}
	same := strings.EqualFold(value.String(head["full_name"]), value.String(base["full_name"]))
	for _, k := range []string{"node_id", "id"} {
		if head[k] != nil && base[k] != nil && value.Equal(head[k], base[k]) != same {
			return false
		}
	}
	return true
}
