package gitstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CheckPartitionTrees rebuilds each proposed tree from the original changes
// and the verified dependency tip, including the retained source branch.
func CheckPartitionTrees(ctx context.Context, dir string, proof value.Map) error {
	g, err := inspection(ctx, dir)
	if err != nil {
		return err
	}
	target, head := value.String(proof["target"]), value.String(proof["head"])
	if !oid.MatchString(target) || !oid.MatchString(head) || len(value.List(proof["boundaries"])) < 2 {
		return errors.New("missing partition pins")
	}
	delta, err := g.pathDelta(target, head)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "partition-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for i, raw := range value.List(proof["boundaries"]) {
		boundary := value.Obj(raw)
		selected := map[string]IntegrationFile{}
		for _, name := range value.List(value.Clone(boundary["paths"])) {
			path := value.String(name)
			fields := strings.Fields(delta[path])
			if len(fields) != 5 || !oid.MatchString(fields[3]) {
				return errors.New("missing original partition path")
			}
			file := IntegrationFile{Mode: fields[1], Blob: fields[3]}
			if fields[1] == "000000" {
				file = IntegrationFile{}
			}
			selected[path] = file
			delete(delta, path)
		}
		if len(selected) == 0 {
			return errors.New("no paths to replay")
		}
		tree, err := integrationIndexTree(ctx, g.dir, filepath.Join(tmp, fmt.Sprintf("index-%d", i)), value.String(boundary["target"]), selected)
		if err != nil || tree != boundary["tree"] {
			return errors.Join(err, errors.New("partition replay differs from proposed tree"))
		}
	}
	if len(delta) != 0 {
		return errors.New("partition replay omitted paths")
	}
	return nil
}
