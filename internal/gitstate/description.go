package gitstate

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ReviewChanges reads the complete PR delta from immutable Git objects.
func ReviewChanges(ctx context.Context, dir, target, head string) (value.Map, error) {
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	series, err := InspectSeries(ctx, dir, target, head)
	if err != nil {
		return nil, err
	}
	target = value.String(series["target"])
	head = value.String(series["head"])
	patch, err := g.run("diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-relative", "--full-index", value.String(series["merge_base"]), head, "--")
	if err != nil {
		return nil, err
	}
	return value.Map{"series": series, "diff": patch}, nil
}

// DescriptionEvidence also reads the template from the target commit.
func DescriptionEvidence(ctx context.Context, dir, target, head, configured string) (value.Map, error) {
	result, err := ReviewChanges(ctx, dir, target, head)
	if err != nil {
		return nil, err
	}
	g, err := inspection(ctx, dir)
	if err != nil {
		return nil, err
	}
	target = value.String(value.Obj(result["series"])["target"])
	result["template"] = nil
	paths := []string{configured}
	if configured == "" {
		paths = []string{}
		for _, prefix := range []string{".github/", "", "docs/"} {
			for _, file := range []string{"pull_request_template.md", "PULL_REQUEST_TEMPLATE.md", "PULL_REQUEST_TEMPLATE.MD", "PULL_REQUEST_TEMPLATE", "pull_request_template"} {
				paths = append(paths, prefix+file)
			}
		}
	} else if !fs.ValidPath(configured) || configured == "." || strings.ContainsAny(configured, "\\\x00") {
		return nil, errors.New("invalid repository template path")
	}
	for _, path := range paths {
		entry, err := g.run("--literal-pathspecs", "ls-tree", "--full-tree", target, "--", path)
		if err != nil {
			return nil, err
		}
		if entry == "" {
			continue
		}
		if !strings.HasPrefix(entry, "100") {
			return nil, errors.New("PR template must be a regular file")
		}
		body, err := g.run("cat-file", "blob", target+":"+path)
		if err != nil {
			return nil, err
		}
		result["template"] = value.Map{"path": path, "body": body}
		return result, nil
	}
	if configured != "" {
		return nil, errors.New("configured PR template missing at target")
	}
	return result, nil
}
