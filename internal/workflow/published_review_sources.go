package workflow

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const publishedReviewSourceVersion = "published-review-git-tree-v1"

var publishedReviewObjectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

type publishedReviewFile struct {
	blob string
	mode uint32
}

func publishedReviewPath(name string) (string, error) {
	if name == "" || path.IsAbs(name) || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		return "", errors.New("repository-relative path required")
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains("/"+name+"/", "/.git/") {
		return "", errors.New("path is outside the published source tree")
	}
	return clean, nil
}

func publishedReviewGit(ctx context.Context, directory string, args ...string) ([]byte, error) {
	if err := gitstate.ValidateWorkspaceEnvironment(); err != nil {
		return nil, err
	}
	// This view can read only objects already available in the managed repository.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", directory, "--no-optional-locks", "--no-replace-objects",
		"--literal-pathspecs", "-c", "protocol.allow=never"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1")
	return cmd.Output()
}

func publishedReviewSources(ctx context.Context, directory string, request Request) (string, map[string]publishedReviewFile, error) {
	head := value.String(value.Obj(request.Inputs[publishedDevelopmentReviewInput])["head"])
	if !publishedDevelopmentReviewer(request) || !publishedReviewObjectID.MatchString(head) {
		return "", nil, errors.New("published review requires an exact admitted Git head")
	}
	files, err := committedReviewSources(ctx, directory, head, sourcePaths(request), request.sourceFiles)
	return head, files, err
}

func committedReviewSources(ctx context.Context, directory, head string, paths *[]string, admitted map[string]bool) (map[string]publishedReviewFile, error) {
	files := map[string]publishedReviewFile{}
	args := []string{"ls-tree", "--full-tree", "-r", "-z", head + "^{commit}", "--"}
	if paths != nil {
		if len(*paths) == 0 {
			return files, ctx.Err()
		}
		args = append(args, (*paths)...)
	}
	raw, err := publishedReviewGit(ctx, directory, args...)
	if err != nil {
		return nil, errors.Join(errors.New("published review source tree unavailable"), err, ctx.Err())
	}
	if bytes.Count(raw, []byte{0}) > 100000 {
		return nil, errors.New("published review source tree exceeds bound")
	}
	for _, record := range bytes.Split(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, rawName, ok := bytes.Cut(record, []byte{'\t'})
		fields := strings.Fields(string(header))
		name, pathErr := publishedReviewPath(string(rawName))
		if !ok || len(fields) != 3 || !publishedReviewObjectID.MatchString(fields[2]) || pathErr != nil || name != string(rawName) {
			return nil, errors.New("invalid published review source tree entry")
		}
		// Neither a committed symlink nor a gitlink grants access to its target.
		if fields[1] != "blob" || fields[0] != "100644" && fields[0] != "100755" || !sourceSelected(name, paths) ||
			admitted != nil && !admitted[name] {
			continue
		}
		mode := uint32(0644)
		if fields[0] == "100755" {
			mode = 0755
		}
		files[name] = publishedReviewFile{blob: fields[2], mode: mode}
	}
	return files, ctx.Err()
}

func publishedReviewBlob(ctx context.Context, directory string, file publishedReviewFile) ([]byte, error) {
	raw, err := publishedReviewGit(ctx, directory, "cat-file", "-s", file.blob)
	if err != nil {
		return nil, errors.Join(errors.New("published review source blob unavailable"), err, ctx.Err())
	}
	size, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || size < 0 || size > 8<<20 {
		return nil, errors.New("published review source blob exceeds bound")
	}
	body, err := publishedReviewGit(ctx, directory, "cat-file", "blob", file.blob)
	if err != nil || len(body) != size {
		return nil, errors.Join(errors.New("published review source blob unavailable"), err, ctx.Err())
	}
	return body, ctx.Err()
}

func capturePublishedReviewSources(ctx context.Context, directory string, request Request) (value.Map, error) {
	_, files, err := publishedReviewSources(ctx, directory, request)
	if err != nil {
		return nil, err
	}
	resources := value.Map{}
	for path, file := range files {
		resources[path] = value.Map{"kind": "git_blob", "blob": file.blob, "mode": file.mode}
	}
	return resources, nil
}

func readPublishedReviewFile(ctx context.Context, directory string, request Request, name string, offset, limit int) (value.Map, error) {
	logical, err := publishedReviewPath(name)
	if err != nil || offset < 0 || limit < 0 || limit > 1000 {
		return nil, errors.Join(err, errors.New("invalid published source read"))
	}
	head, files, err := publishedReviewSources(ctx, directory, request)
	if err != nil {
		return nil, err
	}
	result, err := committedReviewFileLines(ctx, directory, files, logical, name, offset, limit)
	if err != nil {
		return nil, err
	}
	result["head"] = head
	return result, nil
}

func committedReviewFileLines(ctx context.Context, directory string, files map[string]publishedReviewFile, logical, name string, offset, limit int) (value.Map, error) {
	file, ok := files[logical]
	if !ok {
		return nil, errors.New("file is not a regular blob in the assigned published source scope")
	}
	data, err := publishedReviewBlob(ctx, directory, file)
	if err != nil {
		return nil, err
	}
	return repositoryFileLines(name, file.mode, data, offset, limit), ctx.Err()
}

func listPublishedReviewFiles(ctx context.Context, directory string, request Request, name string, limit int) (value.Map, error) {
	logical, err := publishedReviewPath(name)
	if err != nil || limit < 1 || limit > 10000 {
		return nil, errors.Join(err, errors.New("invalid published source listing"))
	}
	head, files, err := publishedReviewSources(ctx, directory, request)
	if err != nil {
		return nil, err
	}
	listed := []any{}
	truncated := false
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if logical != "." && file != logical && !strings.HasPrefix(file, logical+"/") {
			continue
		}
		if len(listed) == limit {
			truncated = true
			break
		}
		listed = append(listed, file)
	}
	return value.Map{"head": head, "files": listed, "truncated": truncated}, ctx.Err()
}
