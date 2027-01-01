package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type branchPublication struct {
	runtime                             *Runtime
	request                             Request
	journal                             publication.Journal
	path, remote, branch, lease, commit string
	approved, expected                  value.Map
}

func (p branchPublication) current(ctx context.Context) (string, error) {
	remote := initialPublication{runtime: p.runtime, remote: p.remote, branch: p.branch}
	return remote.remoteHead(ctx)
}

func (p branchPublication) Check(ctx context.Context, op value.Map, after bool) error {
	r, a := p.runtime, p.approved
	record := value.Obj(op["request"])
	if record["kind"] != "push" || record["target"] != r.PR || !value.Equal(record["approved"], a) || !value.Equal(record["expected"], p.expected) {
		return errors.New("branch publication differs from original authority")
	}
	settings, err := r.Engine.Config.Effective(fixOwner, r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return err
	}
	if value.Obj(settings.Options["permissions"])["push_commits"] != true {
		return errors.New("current fix policy denies push")
	}
	actor, err := github.CurrentAccount(ctx, r.API)
	if err != nil || actor <= 0 || !value.Equal(actor, a["actor_id"]) {
		return errors.Join(err, errors.New("push actor changed"))
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	pull := pin.Pull
	want := a["head"]
	if after && p.lease != "" {
		want = p.commit
	}
	if pull.AuthorID != actor || pull.HeadRepository != pull.Repository || pull.Head != want || pull.Base != a["base"] || pull.BaseTip != a["target"] || pull.HeadRef != p.expected["source"] || pull.BaseRef != p.expected["base_ref"] {
		return errors.New("push requires current owned same-repository PR and pinned target")
	}
	if err = github.RequireWriteAccess(ctx, r.API, pull); err != nil {
		return err
	}
	if _, err = tasks.ControllerGit(ctx, r.Directory, "", nil, "check-ref-format", "refs/heads/"+p.branch); err != nil {
		return err
	}
	if strings.HasPrefix(p.branch, "refs/") || strings.HasPrefix(p.branch, "-") || p.branch == "HEAD" || p.branch == pull.BaseRef || (p.branch == pull.HeadRef) != (p.lease != "") {
		return errors.New("push requires the original source branch or a distinct new branch")
	}
	raw, err := tasks.ControllerGit(ctx, r.Directory, "", nil, "show", "-s", "--format=%H %T", p.commit)
	if err != nil || strings.TrimSpace(string(raw)) != p.commit+" "+value.String(a["tree"]) {
		return errors.Join(err, errors.New("push commit or tree changed"))
	}
	ancestor := p.lease
	if ancestor == "" {
		ancestor = pull.BaseTip
	}
	if p.commit == ancestor {
		return errors.New("push requires a new commit")
	}
	if _, err = tasks.ControllerGit(ctx, r.Directory, "", nil, "merge-base", "--is-ancestor", ancestor, p.commit); err != nil {
		return errors.New("push would replace required ancestry")
	}
	// The reviewed URL and single branch must not expand into a different
	// destination or additional refs through the checkout's Git configuration.
	keys, err := tasks.ControllerGit(ctx, r.Directory, "", nil, "config", "--null", "--name-only", "--list")
	if err != nil {
		return err
	}
	for _, key := range strings.Split(strings.ToLower(string(keys)), "\x00") {
		if (strings.HasPrefix(key, "url.") && (strings.HasSuffix(key, ".insteadof") || strings.HasSuffix(key, ".pushinsteadof"))) ||
			key == "push.followtags" || key == "push.recursesubmodules" || key == "submodule.recurse" {
			return errors.New("standalone push requires direct Git transport and one-ref configuration")
		}
	}
	tip, err := p.current(ctx)
	expected := p.lease
	if after {
		expected = p.commit
	}
	if err != nil || tip != expected {
		return errors.Join(err, errors.New("push lease or published branch changed"))
	}
	if after {
		return nil
	}
	return r.checkPublicationAction(ctx, p.request, a, nil)
}

func (p branchPublication) Send(ctx context.Context, op value.Map) (any, error) {
	if err := p.Check(ctx, op, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	var result value.Map
	var err error
	ref := "refs/heads/" + p.branch
	if p.lease == "" {
		result, err = tasks.ControllerCreateBranch(ctx, p.runtime.Directory, p.remote, p.commit, ref)
	} else {
		result, err = tasks.ControllerPush(ctx, p.runtime.Directory, p.remote, p.commit, ref, p.lease)
	}
	if result != nil {
		if saveErr := p.journal.RetainNativeResult(p.path, op, result); saveErr != nil {
			return nil, errors.Join(err, saveErr)
		}
	}
	return result, err
}

func (p branchPublication) Observe(ctx context.Context, op value.Map) (any, error) {
	response := value.Obj(op["response"])
	ref := "refs/heads/" + p.branch
	if tasks.StandalonePushRejected(response, p.runtime.Directory, p.remote, p.commit, ref, p.lease) {
		return nil, &publication.NoEffectError{Evidence: value.Map{"disposition": "not_applied", "response": value.MustDigest(response), "request_hash": op["request_hash"]}}
	}
	if !tasks.ControllerPushApplied(response, p.runtime.Directory, p.remote, p.commit, ref, p.lease) {
		return nil, errors.New("original exact-ref push receipt unavailable")
	}
	return value.Map{"commit": p.commit, "branch": p.branch, "tree": p.approved["tree"], "response": value.MustDigest(response)}, nil
}

func (r *Runtime) publishBranch(ctx context.Context, request Request, raw value.Map, j publication.Journal) (Outcome, error) {
	remote := "https://" + r.Repository + ".git"
	if repo, err := github.RemoteIdentity(remote); err != nil || repo != r.Repository {
		return Outcome{ID: request.ID}, errors.New("noncanonical publication remote")
	}
	return r.publishBranchTo(ctx, request, raw, j, remote)
}

func (r *Runtime) publishBranchTo(ctx context.Context, request Request, raw value.Map, j publication.Journal, remote string) (Outcome, error) {
	out := Outcome{ID: request.ID}
	if kind, err := explicitPublicationPayload(r.PR, raw); err != nil || kind != "push" {
		return out, errors.Join(err, errors.New("explicit push required"))
	}
	authority := value.Map{"run": request.ID, "intent": value.MustDigest(raw)}
	p := branchPublication{
		runtime: r, request: request, journal: j, remote: remote,
		branch: value.String(raw["branch"]), commit: value.String(raw["commit"]),
		approved: value.Merge(raw, value.Map{"publication_authority": authority}),
	}
	if raw["create_branch"] == false {
		p.lease = value.String(raw["head"])
	}
	ops, err := j.Operations(r.PR)
	if err != nil {
		return out, err
	}
	var op value.Map
	for _, row := range ops {
		a := value.Obj(value.Obj(row["request"])["approved"])
		if value.Obj(a["publication_authority"])["run"] == request.ID {
			if op != nil || !value.Equal(a, value.Merge(p.approved, value.Map{"actor_id": a["actor_id"]})) || value.Int(a["actor_id"]) <= 0 {
				return out, errors.New("original push authority changed or ambiguous")
			}
			op = row
			p.approved = a
		}
	}
	if op == nil {
		actor, err := github.CurrentAccount(ctx, r.API)
		if err != nil {
			return out, err
		}
		p.approved["actor_id"] = actor
		pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
		if err != nil {
			return out, err
		}
		p.expected = value.Map{"source": pin.Pull.HeadRef, "base_ref": pin.Pull.BaseRef, "remote": remote, "lease": p.lease}
		op, err = j.Prepare(ctx, "push", r.PR, p.expected, p.approved)
		if err != nil {
			return out, err
		}
	} else {
		p.expected = value.Obj(value.Obj(op["request"])["expected"])
		if p.expected["remote"] != remote || p.expected["lease"] != p.lease {
			return out, errors.New("push remote or lease changed")
		}
	}
	p.path = value.String(op["operation"])
	receipt, err := j.Execute(ctx, p.path, p, op["status"] != "prepared")
	if err == nil && receipt["status"] == "not_applied" {
		out.Report = value.Map{"publication": receipt}
		return out, &publication.Diagnostic{Code: "fresh_preparation_required", Operation: p.path}
	}
	if err != nil || receipt["status"] != "verified" {
		out.Report = value.Map{"publication_operation": p.path}
		return out, errors.Join(err, errors.New("push not verified"))
	}
	return complete(request, value.Map{"publication": receipt}), nil
}
