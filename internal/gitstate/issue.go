package gitstate

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IssueTemplate reads a regular file at one immutable checkout revision.
// Never infer the user's intended issue type from template order.
func IssueTemplate(ctx context.Context, dir, configured string) (value.Map, error) {
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	head, err := g.resolve("HEAD", "commit")
	if err != nil {
		return nil, err
	}
	if configured != "" && (!fs.ValidPath(configured) || configured == "." || strings.ContainsAny(configured, "\\\x00")) {
		return nil, errors.New("repository-relative issue template required")
	}
	args := []string{"--literal-pathspecs", "ls-tree", "-rz", "--full-tree", head, "--"}
	if configured != "" {
		args = append(args, configured)
	}
	tree, err := g.run(args...)
	if err != nil {
		return nil, err
	}
	result := value.Map{"head": head, "template": nil}
	for _, line := range nulFields(tree) {
		meta, file, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, errors.New("malformed Git tree")
		}
		if configured == "" {
			name := strings.ToLower(file)
			ext := path.Ext(name)
			if ext != ".md" && ext != ".yml" && ext != ".yaml" && ext != "" {
				continue
			}
			base := strings.TrimSuffix(name, ext)
			if base != "issue_template" && base != "docs/issue_template" && base != ".github/issue_template" && (path.Dir(name) != ".github/issue_template" || path.Base(base) == "config" || ext == "") {
				continue
			}
		} else if file != configured {
			continue
		}
		if result["template"] != nil {
			return nil, errors.New("multiple issue templates found, select template in dk-issue options")
		}
		if !strings.HasPrefix(meta, "100") {
			return nil, errors.New("regular issue template required")
		}
		body, err := g.run("cat-file", "blob", head+":"+file)
		if err != nil || !value.Text(body) || len(body) > 128<<10 || strings.ContainsRune(body, 0) {
			return nil, errors.Join(err, errors.New("invalid or oversized issue template"))
		}
		result["template"] = value.Map{"path": file, "body": body}
	}
	if configured != "" && result["template"] == nil {
		return nil, errors.New("configured issue template missing at HEAD")
	}
	return result, nil
}
