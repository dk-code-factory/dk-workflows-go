package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type partitionStep struct {
	runtime            *Runtime
	journal            publication.Journal
	path, kind, remote string
	approved           value.Map
	guard              func(context.Context) error
}

func (s partitionStep) Check(ctx context.Context, op value.Map, after bool) error {
	record := value.Obj(op["request"])
	if record["kind"] != s.kind || record["target"] != s.runtime.PR || !value.Equal(record["approved"], s.approved) {
		return errors.New("partition operation changed")
	}
	if !after {
		if err := s.guard(ctx); err != nil {
			return err
		}
	}
	// A retained push proves a past effect. Check the other branches even
	// when the source has already moved and the original plan cannot rerun.
	if s.approved["final"] == true {
		recovery := "refs/dk-workflows/partition/" + value.String(s.approved["intent"])
		expected := value.Obj(record["expected"])
		row := value.Obj(s.approved["boundary"])
		if expected["recovery"] != recovery || !value.Text(row["lease"]) || len(value.List(s.approved["drafts"])) == 0 {
			return errors.New("partition cleanup lacks recovery evidence")
		}
		tip, err := tasks.ControllerGit(ctx, s.runtime.Directory, "", nil, "show-ref", "--verify", "--hash", recovery)
		if err != nil || strings.TrimSpace(string(tip)) != row["lease"] {
			return errors.Join(err, errors.New("partition recovery ref no longer preserves original head"))
		}
	}
	for _, raw := range value.List(s.approved["drafts"]) {
		d := value.Obj(raw)
		receipt, row := value.Obj(d["receipt"]), value.Obj(d["boundary"])
		remote := initialPublication{runtime: s.runtime, remote: s.remote, branch: value.String(row["branch"])}
		tip, err := remote.remoteHead(ctx)
		if err != nil || tip == "" || tip != row["head"] || receipt["head"] != tip || receipt["branch"] != row["branch"] {
			return errors.Join(err, errors.New("partition draft branch differs from retained receipt"))
		}
		if err := s.checkDraft(ctx, value.String(receipt["pr"]), value.Obj(d["draft"]), row); err != nil {
			return err
		}
	}
	if after {
		if s.approved["final"] == true {
			p, err := s.runtime.pull(ctx)
			if err != nil {
				return err
			}
			row := value.Obj(s.approved["boundary"])
			if p.Head != row["head"] || p.BaseTip != row["target"] || p.BaseRef != row["base"] || p.HeadRef != row["branch"] || p.HeadRepository != p.Repository || p.AuthorID != value.Int(s.approved["actor"]) {
				return errors.New("source PR no longer matches cleanup receipt")
			}
		}
		return nil
	}
	row := value.Obj(s.approved["boundary"])
	branch := value.String(row["branch"])
	remote := initialPublication{runtime: s.runtime, remote: s.remote, branch: branch}
	tip, err := remote.remoteHead(ctx)
	if err != nil {
		return err
	}
	if s.kind == "partition-push" {
		if tip != row["lease"] {
			return errors.New("partition lease changed")
		}
	} else if tip != row["head"] {
		return errors.New("draft branch changed")
	}
	if row["lease"] == "" {
		pulls, err := remote.pulls(ctx)
		if err != nil || len(pulls) != 0 {
			return errors.Join(err, errors.New("partition branch already associated with a PR"))
		}
	}
	return nil
}

func (s partitionStep) Send(ctx context.Context, op value.Map) (any, error) {
	if err := s.Check(ctx, op, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	row := value.Obj(s.approved["boundary"])
	var result any
	var err error
	if s.kind == "partition-push" {
		ref := "refs/heads/" + value.String(row["branch"])
		if lease := value.String(row["lease"]); lease != "" {
			result, err = tasks.ControllerPush(ctx, s.runtime.Directory, s.remote, value.String(row["head"]), ref, lease)
		} else {
			result, err = tasks.ControllerCreateBranch(ctx, s.runtime.Directory, s.remote, value.String(row["head"]), ref)
		}
	} else {
		route := "repos/" + strings.SplitN(s.runtime.Repository, "/", 2)[1] + "/pulls"
		body := value.Obj(s.approved["draft"])
		if api, ok := s.runtime.API.(publication.NativeCall); ok {
			_, err = api.CallRecorded(ctx, "POST", route, body, func(receipt value.Map) error { return s.journal.RetainNativeResult(s.path, op, receipt) })
			return nil, err
		}
		result, err = s.runtime.API.Call(ctx, "POST", route, body)
	}
	if result != nil {
		if e := s.journal.RetainNativeResult(s.path, op, result); e != nil {
			return nil, errors.Join(err, e)
		}
	}
	return result, err
}

func (s partitionStep) Observe(ctx context.Context, op value.Map) (any, error) {
	row := value.Obj(s.approved["boundary"])
	branch, head := value.String(row["branch"]), value.String(row["head"])
	remote := initialPublication{runtime: s.runtime, remote: s.remote, branch: branch}
	tip, err := remote.remoteHead(ctx)
	if err != nil || tip != head {
		return nil, errors.Join(err, errors.New("partition head unavailable or changed"))
	}
	receipt := value.Map{"branch": branch, "head": head}
	if s.kind == "partition-push" {
		if !tasks.ControllerPushApplied(value.Obj(op["response"]), s.runtime.Directory, s.remote, head, "refs/heads/"+branch, value.String(row["lease"])) {
			return nil, errors.New("original partition push proof missing")
		}
	} else {
		created, err := originalCreateResult(op)
		if err != nil {
			return nil, err
		}
		url := fmt.Sprintf("https://%s/pull/%d", s.runtime.Repository, value.Int(created["number"]))
		if created["html_url"] != url {
			return nil, errors.New("created draft URL mismatch")
		}
		if err := s.checkDraft(ctx, url, value.Obj(s.approved["draft"]), row); err != nil {
			return nil, err
		}
		receipt["pr"], receipt["id"] = url, created["id"]
	}
	return receipt, nil
}

func (r *Runtime) partitionAuthority(ctx context.Context, request Request, raw value.Map, actor int) error {
	current, err := github.CurrentAccount(ctx, r.API)
	if err != nil || current != actor || actor <= 0 {
		return errors.Join(err, errors.New("partition actor changed"))
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	p := pin.Pull
	if p.AuthorID != actor || p.HeadRepository != p.Repository || p.Head != raw["head"] || p.Base != raw["base"] || p.BaseTip != raw["target"] {
		return errors.New("partition requires the exact owned same-repository PR")
	}
	if err := github.RequireWriteAccess(ctx, r.API, p); err != nil {
		return err
	}
	settings, err := r.Engine.Config.Effective("dk-workflows:dk-pr-fix", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return err
	}
	permissions := value.Obj(settings.Options["permissions"])
	if permissions["push_commits"] != true || permissions["create_draft_prs"] != true {
		return errors.New("current fix permissions deny partition publication")
	}
	plan, err := r.Partition(ctx, nil, value.Obj(raw["proposal"]))
	if err != nil || plan["digest"] != raw["plan_digest"] {
		return errors.Join(err, errors.New("partition assessment changed"))
	}
	return r.checkPublicationAction(ctx, request, raw, nil)
}

func (r *Runtime) publishPartition(ctx context.Context, request Request, raw value.Map, j publication.Journal) (Outcome, error) {
	out := Outcome{ID: request.ID}
	actor, err := github.CurrentAccount(ctx, r.API)
	if err != nil {
		return out, err
	}
	proposal := value.Obj(raw["proposal"])
	planID := value.String(raw["plan_digest"])
	remote := "https://" + r.Repository + ".git"
	recovery := "refs/dk-workflows/partition/" + value.MustDigest(raw)
	guard := func(ctx context.Context) error { return r.partitionAuthority(ctx, request, raw, actor) }
	// A completed or uncertain source push changes the input head. Reconcile
	// that original effect without attempting to prepare a replacement plan.
	ops, err := j.Operations(r.PR)
	if err != nil {
		return out, err
	}
	for _, op := range ops {
		a := value.Obj(value.Obj(op["request"])["approved"])
		if a["partition_run"] == request.ID && a["intent"] == value.MustDigest(raw) && a["final"] == true && op["status"] != "prepared" {
			if value.Int(a["actor"]) != actor {
				return out, errors.New("partition actor changed")
			}
			step := partitionStep{r, j, value.String(op["operation"]), "partition-push", remote, a, guard}
			receipt, err := j.Execute(ctx, step.path, step, true)
			if err != nil || receipt["status"] != "verified" {
				return out, errors.Join(err, errors.New("source cleanup unverified"))
			}
			return complete(request, value.Map{"publication": receipt, "drafts": a["drafts"], "recovery": recovery, "checks": a["checks"]}), nil
		}
	}
	if err := guard(ctx); err != nil {
		return out, err
	}
	plan, err := r.Partition(ctx, nil, proposal)
	if err != nil || plan["digest"] != planID {
		return out, errors.Join(err, errors.New("partition plan changed"))
	}
	if _, err := tasks.ControllerGit(ctx, r.Directory, "", nil, "update-ref", recovery, value.String(raw["head"]), strings.Repeat("0", 40)); err != nil {
		existing, e := tasks.ControllerGit(ctx, r.Directory, "", nil, "rev-parse", "--verify", recovery)
		if e != nil || strings.TrimSpace(string(existing)) != raw["head"] {
			return out, errors.Join(err, e)
		}
	}
	drafts := []any{}
	rows := value.List(value.Obj(plan["proof"])["boundaries"])
	for i, boundary := range rows {
		row := value.Obj(boundary)
		last := i == len(rows)-1
		part := value.Obj(value.List(proposal["parts"])[i])
		for _, kind := range []string{"partition-push", "partition-draft"} {
			if last && kind == "partition-draft" {
				break
			}
			auth := value.Map{"run": request.ID, "intent": value.MustDigest(raw), "index": i, "kind": kind}
			a := value.Map{"publication_authority": auth, "partition_run": request.ID, "intent": value.MustDigest(raw), "boundary": row, "actor": actor, "final": last, "drafts": drafts}
			if last {
				a["checks"] = plan["checks"]
			}
			if kind == "partition-draft" {
				a["draft"] = value.Map{"head": row["branch"], "base": row["base"], "title": part["title"], "body": part["body"], "draft": true}
			}
			var op value.Map
			for _, existing := range ops {
				prior := value.Obj(value.Obj(existing["request"])["approved"])
				if value.Equal(prior["publication_authority"], auth) {
					if last && prior["checks"] == nil {
						delete(a, "checks")
					}
					op = existing
					break
				}
			}
			if op == nil {
				op, err = j.Prepare(ctx, kind, r.PR, value.Map{"recovery": recovery, "plan": planID}, a)
			}
			if err != nil {
				return out, err
			}
			step := partitionStep{r, j, value.String(op["operation"]), kind, remote, a, guard}
			receipt, err := j.Execute(ctx, step.path, step, op["status"] != "prepared")
			if err != nil || receipt["status"] != "verified" {
				out.Report = value.Map{"publication_operation": step.path}
				return out, errors.Join(err, errors.New("partition step unverified"))
			}
			if kind == "partition-draft" {
				drafts = append(drafts, value.Map{"operation": step.path, "receipt": receipt["receipt"], "draft": a["draft"], "boundary": row})
			}
			if last {
				return complete(request, value.Map{"publication": receipt, "drafts": drafts, "recovery": recovery, "checks": plan["checks"]}), nil
			}
		}
	}
	return out, errors.New("partition boundaries required")
}

func (s partitionStep) checkDraft(ctx context.Context, url string, draft, row value.Map) error {
	pin, err := github.ObserveLifecycle(ctx, s.runtime.API, s.runtime.Repository, url)
	if err != nil {
		return err
	}
	p := pin.Pull
	if !p.Draft || p.AuthorID != value.Int(s.approved["actor"]) || p.HeadRepository != p.Repository || p.Head != row["head"] || p.HeadRef != row["branch"] || p.BaseRef != row["base"] || p.BaseTip != row["target"] || p.Title != draft["title"] || p.Body != draft["body"] {
		return errors.New("partition draft differs from original intent")
	}
	return nil
}
