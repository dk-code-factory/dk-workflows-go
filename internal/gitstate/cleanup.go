package gitstate

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AttachCleanupPatches augments validated metadata with immutable diffs.
// A merge needs one comparison per parent, including empty patches.
func AttachCleanupPatches(ctx context.Context, dir string, series value.Map) error {
	g, err := inspection(ctx, dir)
	if err != nil {
		return err
	}
	diff := func(from, to string) (string, error) {
		if !oid.MatchString(from) || !oid.MatchString(to) {
			return "", errors.New("cleanup requires immutable commit IDs")
		}
		return g.run("diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--submodule=short", "--ignore-submodules=none", "--no-relative", "--binary", "--full-index", from, to, "--")
	}
	for _, raw := range value.List(series["commits"]) {
		c := value.Obj(raw)
		patches := []any{}
		for _, parent := range value.List(c["parents"]) {
			patch, err := diff(value.String(parent), value.String(c["commit"]))
			if err != nil {
				return err
			}
			patches = append(patches, value.Map{"parent": parent, "patch": patch})
		}
		c["parent_patches"] = patches
	}
	final, err := diff(value.String(series["base"]), value.String(series["head"]))
	if err != nil {
		return err
	}
	series["final_patch"] = final
	series["fingerprint"] = value.MustDigest(series["commits"])
	return nil
}
