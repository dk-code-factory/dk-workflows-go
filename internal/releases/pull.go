package releases

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type pullAdapter struct {
	Path      string
	Workflows map[string]string
}

var pullAdapters = map[string]pullAdapter{
	"cpp":    {"VERSION", map[string]string{"release-pr.yml": "9a106ce99f8372d12e5b90944d8e9aa9f2620e16", "release-publish.yml": "64a5e7e887da434f646709c5925df6920aca1412", "release-queue.yml": "d24d5be08b6d9c86f39450e2116f7237714d9e44"}},
	"csharp": {"ScyllaDB.Alternator.csproj", map[string]string{"release-pr.yml": "a181ec891f61c90cd28ff907953c83f80fd861a5", "release.yml": "9e9663133cc56f77f7b23ccbb1cf720b8f1e3b2b", "recover-github-release.yml": "b0e648a30b30fedf1b93a5d351a5832dfeb141f4", "release-dry-run.yml": "d44202c9bb75e2e5ffdce6ce2ff6de7f3ee31ac2"}},
}

var prefix = regexp.MustCompile(`<VersionPrefix>([^<]+)</VersionPrefix>`)
var suffix = regexp.MustCompile(`(?m)^[ \t]*<VersionSuffix>dev</VersionSuffix>\r?\n`)

func versionEdit(lang, src, next string) (string, error) {
	invalid := errors.New("expected a version-only advance from supported project metadata")
	if version(next) < 0 {
		return "", invalid
	}
	bare := next[1:]
	if lang == "cpp" {
		current := strings.TrimSuffix(strings.TrimSuffix(src, "\n"), "-SNAPSHOT")
		if !strings.HasSuffix(src, "\n") || version("v"+current) < 0 || version("v"+current) > version(next) || src == bare+"\n" {
			return "", invalid
		}
		return bare + "\n", nil
	}
	m := prefix.FindAllStringSubmatch(src, -1)
	if lang != "csharp" || len(m) != 1 || strings.Count(src, "<VersionPrefix") != 1 || strings.Count(src, "<VersionSuffix") != 1 || !suffix.MatchString(src) || strings.Contains(src, "<Version>") || strings.Contains(src, "<PackageVersion") || version("v"+m[0][1]) < 0 || version("v"+m[0][1]) > version(next) {
		return "", invalid
	}
	return suffix.ReplaceAllString(prefix.ReplaceAllString(src, "<VersionPrefix>"+bare+"</VersionPrefix>"), ""), nil
}
func (c Controller) content(ctx context.Context, path, ref string) (string, error) {
	m, err := c.get(ctx, "contents/"+path+"?ref="+ref)
	raw, e := base64.StdEncoding.DecodeString(value.String(m["content"]))
	if err != nil || e != nil || m["type"] != "file" || m["encoding"] != "base64" || len(raw) == 0 || len(raw) > 65536 || !value.Equal(len(raw), m["size"]) {
		return "", errors.Join(err, e, errors.New("invalid release metadata file"))
	}
	return string(raw), nil
}
func (c Controller) pullPlan(ctx context.Context, r Request, head, next, previous string) (value.Map, error) {
	a := pullAdapters[c.language()]
	for name, blob := range a.Workflows {
		if err := c.workflow(ctx, head, name, blob); err != nil {
			return nil, err
		}
	}
	src, err := c.content(ctx, a.Path, head)
	if err != nil {
		return nil, err
	}
	edit, err := versionEdit(c.language(), src, next)
	if err != nil {
		return nil, err
	}
	actor, err := github.CurrentAccount(ctx, c.API)
	if err != nil {
		return nil, err
	}
	return value.Map{"repository": r.Repository, "head": head, "version": next, "previous": previous, "actor": actor, "policy": c.Gate.Digest(), "notes": r.Notes, "changelog": r.Changelog, "compatibility": r.Compatibility, "adapter": value.Clone(a), "branch": "release/" + next[1:], "content": edit}, nil
}
func (c Controller) pullAction(ctx context.Context, r Request) (value.Map, error) {
	if r.Action == "recovery-plan" || r.Action == "recover" {
		return c.recovery(ctx, r)
	}
	if r.Action == "status" {
		return c.pullStatus(ctx, r)
	}
	plan, err := c.plan(ctx, r)
	if err != nil {
		return nil, err
	}
	if r.Pull > 0 {
		return c.delivery(ctx, r, plan)
	}
	if r.Action == "plan" {
		return value.Map{"plan": plan, "open_approval": value.MustDigest(plan)}, nil
	}
	if r.Action != "open" || r.Version == "" || r.Approval != value.MustDigest(plan) || !value.Text(r.Source) || len(r.Source) > 1024 {
		return nil, errors.New("explicit release PR approval and source required")
	}
	var receipt value.Map
	for _, step := range []string{"branch", "commit", "open"} {
		a := value.Map{"kind": "release-pr", "step": step, "source": r.Source, "approval": r.Approval, "previous": receipt, "publication_authority": c.authority(step, r.Version)}
		op, err := c.Journal.Prepare(ctx, "release-pr", r.Repository, plan, a)
		if err != nil {
			return nil, err
		}
		req := value.Obj(op["request"])
		if !value.Equal(req["expected"], plan) || !value.Equal(req["approved"], a) {
			return nil, errors.New("retained release PR operation differs")
		}
		result, err := c.Journal.Execute(ctx, value.String(op["operation"]), pullPublisher{c, r}, op["status"] != "prepared")
		if err != nil {
			return nil, err
		}
		receipt = value.Obj(result["receipt"])
		if result["status"] != "verified" || receipt == nil {
			return nil, errors.New("release PR step not verified")
		}
	}
	return receipt, nil
}

type pullPublisher struct {
	Controller
	r Request
}

func (p pullPublisher) Check(ctx context.Context, op value.Map, after bool) error {
	if after {
		return nil
	}
	plan, err := p.plan(ctx, p.r)
	req := value.Obj(op["request"])
	if err != nil || !value.Equal(req["expected"], plan) || p.r.Approval != value.MustDigest(plan) {
		return errors.Join(err, errors.New("release PR plan changed"))
	}
	a := value.Obj(req["approved"])
	if a["step"] == "open" {
		head := value.String(value.Obj(a["previous"])["head"])
		ref, err := p.get(ctx, "git/ref/heads/"+value.String(plan["branch"]))
		if err != nil || value.Obj(ref["object"])["sha"] != head {
			return errors.New("release branch changed")
		}
		if err = p.verifyCommit(ctx, plan, head); err != nil {
			return err
		}
	}
	return servicepolicy.Dispatch(ctx, req)
}

const createCommit = `mutation($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){clientMutationId commit{oid}}}`

func (p pullPublisher) Send(ctx context.Context, op value.Map) (any, error) {
	if err := p.Check(ctx, op, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	req := value.Obj(op["request"])
	plan, a := value.Obj(req["expected"]), value.Obj(req["approved"])
	branch := value.String(plan["branch"])
	title := "Release " + p.r.Version
	switch a["step"] {
	case "branch":
		return p.API.Call(ctx, "POST", p.root()+"/git/refs", value.Map{"ref": "refs/heads/" + branch, "sha": plan["head"]})
	case "commit":
		addition := value.Map{"path": pullAdapters[p.language()].Path, "contents": base64.StdEncoding.EncodeToString([]byte(value.String(plan["content"])))}
		input := value.Map{"clientMutationId": op["operation_id"], "branch": value.Map{"repositoryNameWithOwner": strings.TrimPrefix(p.root(), "repos/"), "branchName": branch}, "expectedHeadOid": plan["head"], "message": value.Map{"headline": title}, "fileChanges": value.Map{"additions": []any{addition}}}
		return p.API.Call(ctx, "POST", "graphql", value.Map{"query": createCommit, "variables": value.Map{"input": input}})
	case "open":
		return p.API.Call(ctx, "POST", p.root()+"/pulls", value.Map{"base": "main", "head": branch, "title": title, "body": p.r.Notes + "\n\n" + p.r.Changelog, "draft": false})
	}
	return nil, publication.BeforeDispatch(errors.New("unknown release PR action"))
}
func (c Controller) verifyCommit(ctx context.Context, plan value.Map, head string) error {
	if !sha.MatchString(head) {
		return errors.New("invalid release head")
	}
	m, err := c.get(ctx, "commits/"+head)
	parents, files := value.List(m["parents"]), value.List(m["files"])
	path := pullAdapters[c.language()].Path
	if err != nil || m["sha"] != head || len(parents) != 1 || value.Obj(parents[0])["sha"] != plan["head"] || len(files) != 1 || value.Obj(files[0])["filename"] != path || value.Obj(files[0])["status"] != "modified" {
		return errors.Join(err, errors.New("release must be one version change from current main"))
	}
	content, err := c.content(ctx, path, head)
	if err != nil || content != plan["content"] {
		return errors.New("release contents differ")
	}
	return nil
}
func (p pullPublisher) Observe(ctx context.Context, op value.Map) (any, error) {
	req, res := value.Obj(op["request"]), value.Obj(op["response"])
	plan, a := value.Obj(req["expected"]), value.Obj(req["approved"])
	branch := value.String(plan["branch"])
	switch a["step"] {
	case "branch":
		if res["ref"] == "refs/heads/"+branch && value.Obj(res["object"])["sha"] == plan["head"] {
			return value.Map{"branch": branch, "base": plan["head"]}, nil
		}
	case "commit":
		m := value.Obj(value.Obj(res["data"])["createCommitOnBranch"])
		head := value.String(value.Obj(m["commit"])["oid"])
		if m["clientMutationId"] == op["operation_id"] && res["errors"] == nil {
			if err := p.verifyCommit(ctx, plan, head); err != nil {
				return nil, err
			}
			return value.Map{"head": head}, nil
		}
	case "open":
		n := value.Int(res["number"])
		head := value.Obj(a["previous"])["head"]
		if n > 0 && value.Equal(value.Obj(res["user"])["id"], plan["actor"]) && value.Obj(res["head"])["sha"] == head && value.Obj(res["head"])["ref"] == branch && value.Obj(res["base"])["sha"] == plan["head"] && res["html_url"] == fmt.Sprintf("https://%s/pull/%d", p.Gate.Repository(), n) {
			return value.Map{"pull": n, "url": res["html_url"], "head": head}, nil
		}
	}
	return nil, errors.New("release operation lacks native attribution, do not resend")
}
