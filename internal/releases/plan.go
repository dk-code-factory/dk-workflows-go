// Package releases binds existing client workflows to reviewed versions,
// exact repository revisions and immutable dispatch receipts.
package releases

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Adapter struct {
	Preview, Publish, Artifact string
}

var adapters = map[string]Adapter{
	"golang":     {"217e3be9c268b7946074134abb7bf51439a4ad06", "123b628c8a5e5677f8004515aae6fb95a9b7ef9e", "preview-logs"},
	"java":       {"04015dfa51a649fc5ba34961a148d043a0315fa7", "e9df26533c5e0ba842f51aff41e0477915165a43", "validation-maven-stdout-"},
	"javascript": {"b5c7aea60f52b17809cf627f37a45281d5acc957", "a4793c3943a64f35d0d549e7f7d0ea636a4e97d7", "preview-logs"},
	"python":     {"d1d1266500b3a072488d6f2db3c6792e138c6567", "77bf05a2a92ecdc416adca4accaf10151e4ef8f6", "release-preview"},
	"rust":       {"674abb92b68e47b646ce4cf32986ea708f8be298", "6e782d8042c87ba23f24fa436619198d9bf5d7d9", "preview-logs"},
}

type Request struct {
	Pull          int    `json:"pull"`
	Method        string `json:"method"`
	Repository    string `json:"repository"`
	Action        string `json:"action"`
	Version       string `json:"version"`
	Notes         string `json:"notes"`
	Changelog     string `json:"changelog"`
	Compatibility string `json:"compatibility"`
	Approval      string `json:"approval"`
	Source        string `json:"source"`
}
type Controller struct {
	Directory string
	API       github.API
	Journal   publication.Journal
	Gate      servicepolicy.Gate
}

func (c Controller) root() string {
	return "repos/" + strings.TrimPrefix(c.Gate.Repository(), "github.com/")
}
func (c Controller) language() string { return strings.TrimPrefix(c.Gate.Repository(), clients.Prefix) }
func (c Controller) get(ctx context.Context, path string) (value.Map, error) {
	raw, err := c.API.Call(ctx, "GET", c.root()+"/"+path, nil)
	if err != nil {
		return nil, err
	}
	m := value.Obj(raw)
	if m == nil {
		return nil, errors.New("incomplete GitHub release evidence")
	}
	return m, nil
}

var stable = regexp.MustCompile(`^v(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
var sha = regexp.MustCompile("^[0-9a-f]{40}$")

func version(s string) int64 {
	m := stable.FindStringSubmatch(s)
	if m == nil {
		return -1
	}
	var n int64
	for _, part := range m[1:] {
		v, _ := strconv.Atoi(part)
		n = n*1000000 + int64(v)
	}
	return n
}
func selectVersion(requested string, versions []string) (string, string, error) {
	previous := ""
	for _, name := range versions {
		if version(name) > version(previous) {
			previous = name
		}
	}
	if requested == "" {
		if previous == "" {
			return "", "", errors.New("first stable release needs an explicit version")
		}
		i := strings.LastIndex(previous, ".") + 1
		patch, _ := strconv.Atoi(previous[i:])
		requested = previous[:i] + strconv.Itoa(patch+1)
	}
	if version(requested) < 0 || version(requested) <= version(previous) {
		return "", "", errors.New("expected a new stable vMAJOR.MINOR.PATCH above existing tags and releases")
	}
	return requested, previous, nil
}
func (c Controller) versions(ctx context.Context) ([]string, error) {
	var names []string
	for _, kind := range []string{"tags", "releases"} {
		rows, err := github.Pages(ctx, c.API, c.root()+"/"+kind, "")
		if err != nil {
			return nil, err
		}
		for _, raw := range rows {
			field := "name"
			if kind == "releases" {
				field = "tag_name"
			}
			tag := value.String(value.Obj(raw)[field])
			if tag == "" {
				return nil, errors.New("incomplete version inventory")
			}
			if c.language() == "golang" {
				for _, module := range []string{"shared/", "sdkv1/", "sdkv2/"} {
					tag = strings.TrimPrefix(tag, module)
				}
			}
			if (c.language() == "csharp" || c.language() == "java") && !strings.HasPrefix(tag, "v") {
				tag = "v" + tag
			}
			names = append(names, tag)
		}
	}
	return names, nil
}
func (c Controller) workflow(ctx context.Context, head, file, blob string) error {
	m, err := c.get(ctx, "contents/.github/workflows/"+file+"?ref="+head)
	if err != nil || m["type"] != "file" || m["sha"] != blob {
		return errors.Join(err, fmt.Errorf("%s differs from the reviewed adapter", file))
	}
	return nil
}

func (c Controller) plan(ctx context.Context, r Request) (value.Map, error) {
	if err := c.Gate.Release("prepare"); err != nil {
		return nil, err
	}
	adapter, ok := adapters[c.language()]
	_, pr := pullAdapters[c.language()]
	if (!ok && !pr) || r.Repository != c.Gate.Repository() || !strings.HasPrefix(r.Repository, clients.Prefix) {
		return nil, errors.New("unknown versioned release adapter")
	}
	for _, text := range []string{r.Notes, r.Changelog, r.Compatibility} {
		if !value.Text(text) || len(text) > 16384 || strings.ContainsRune(text, 0) {
			return nil, errors.New("bounded release notes, changelog and compatibility assessment required")
		}
	}
	tags, err := c.versions(ctx)
	if err != nil {
		return nil, err
	}
	next, previous, err := selectVersion(r.Version, tags)
	if err != nil {
		return nil, err
	}
	branch, err := c.get(ctx, "git/ref/heads/main")
	if err != nil {
		return nil, err
	}
	head := value.String(value.Obj(branch["object"])["sha"])
	if !sha.MatchString(head) {
		return nil, errors.New("release requires main revision")
	}
	if pr {
		return c.pullPlan(ctx, r, head, next, previous)
	}
	if err = c.workflow(ctx, head, "release-dry-run.yml", adapter.Preview); err != nil {
		return nil, err
	}
	if err = c.workflow(ctx, head, "release.yml", adapter.Publish); err != nil {
		return nil, err
	}
	actor, err := github.CurrentAccount(ctx, c.API)
	if err != nil {
		return nil, err
	}
	return value.Map{"repository": r.Repository, "head": head, "version": next, "previous": previous, "actor": actor, "policy": c.Gate.Digest(), "notes": r.Notes, "changelog": r.Changelog, "compatibility": r.Compatibility, "adapter": value.Clone(adapter)}, nil
}
