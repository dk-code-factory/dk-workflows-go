package releases

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const kind = "release-dispatch"

var artifactDigest = regexp.MustCompile("^sha256:[0-9a-f]{64}$")

func (c Controller) authority(phase, version string) value.Map {
	return value.Map{"release": version, "repository": c.Gate.Repository(), "phase": phase}
}
func (c Controller) find(phase, version string) (value.Map, error) {
	ops, err := c.Journal.Operations(c.Gate.Repository())
	if err != nil {
		return nil, err
	}
	var found value.Map
	for _, op := range ops {
		req := value.Obj(op["request"])
		if req["kind"] == kind && value.Equal(value.Obj(req["approved"])["publication_authority"], c.authority(phase, version)) {
			if found != nil {
				return nil, errors.New("ambiguous release operation")
			}
			found = op
		}
	}
	return found, nil
}

func (c Controller) run(ctx context.Context, id int, plan value.Map, file string) (value.Map, error) {
	if id <= 0 {
		return nil, errors.New("missing dispatch run ID, preserve pending intent")
	}
	run, err := c.get(ctx, fmt.Sprintf("actions/runs/%d", id))
	if err != nil {
		return nil, err
	}
	if !value.Equal(run["id"], id) || run["head_sha"] != plan["head"] || run["head_branch"] != "main" || run["event"] != "workflow_dispatch" || run["path"] != ".github/workflows/"+file || !value.Equal(value.Obj(run["actor"])["id"], plan["actor"]) || !strings.EqualFold(value.String(value.Obj(run["repository"])["full_name"]), strings.TrimPrefix(c.root(), "repos/")) || value.Int(run["run_attempt"]) < 1 {
		return nil, errors.New("release run identity changed")
	}
	return run, nil
}

func (c Controller) preview(ctx context.Context, plan value.Map) (value.Map, error) {
	op, err := c.find("preview", value.String(plan["version"]))
	if err != nil || op["status"] != "verified" || !value.Equal(value.Obj(op["request"])["expected"], plan) {
		return nil, errors.Join(err, errors.New("verified preview for this exact plan required"))
	}
	id := value.Int(value.Obj(op["receipt"])["run"])
	run, err := c.run(ctx, id, plan, "release-dry-run.yml")
	if err != nil || run["status"] != "completed" || run["conclusion"] != "success" {
		return nil, errors.Join(err, errors.New("release preview incomplete"))
	}
	name := adapters[c.language()].Artifact
	if strings.HasSuffix(name, "-") {
		name += strconv.Itoa(value.Int(run["run_attempt"]))
	}
	return c.artifact(ctx, id, name, run["run_attempt"])
}

func (c Controller) artifact(ctx context.Context, id int, name string, attempt any) (value.Map, error) {
	m, err := c.get(ctx, fmt.Sprintf("actions/runs/%d/artifacts?per_page=100", id))
	if err != nil {
		return nil, err
	}
	items := value.List(m["artifacts"])
	if len(items) == 0 || !value.Equal(m["total_count"], len(items)) {
		return nil, errors.New("incomplete release artifact inventory")
	}
	var proof value.Map
	for _, raw := range items {
		a := value.Obj(raw)
		if a["name"] != name {
			continue
		}
		if proof != nil || a["expired"] != false || value.Int(a["id"]) <= 0 || value.Int(a["size_in_bytes"]) <= 0 || !artifactDigest.MatchString(value.String(a["digest"])) {
			return nil, errors.New("ambiguous, expired or unsigned artifact metadata")
		}
		proof = value.Map{"run": id, "attempt": attempt, "name": name, "id": a["id"], "digest": a["digest"], "bytes": a["size_in_bytes"]}
	}
	if proof == nil {
		return nil, errors.New("expected release artifact unavailable")
	}
	return proof, nil
}

func (c Controller) publicationPlan(ctx context.Context, plan value.Map) (value.Map, error) {
	preview, err := c.preview(ctx, plan)
	if err != nil {
		return nil, err
	}
	env, err := c.get(ctx, "environments/release")
	if err != nil || env["name"] != "release" || value.Int(env["id"]) <= 0 || len(value.List(env["protection_rules"])) == 0 {
		return nil, errors.Join(err, errors.New("protected release environment required"))
	}
	return value.Merge(plan, value.Map{"preview": preview, "environment": value.MustDigest(env)}), nil
}

func (c Controller) Execute(ctx context.Context, r Request) (value.Map, error) {
	ctx = c.Gate.Bind(ctx)
	if r.Repository != c.Gate.Repository() {
		return nil, errors.New("release repository changed")
	}
	if r.Action == "verify" {
		return c.verify(ctx, r)
	}
	if _, ok := pullAdapters[c.language()]; ok {
		return c.pullAction(ctx, r)
	}
	if r.Action == "status" {
		return c.status(ctx, r)
	}
	plan, err := c.plan(ctx, r)
	if err != nil {
		return nil, err
	}
	preview := r.Action == "preview"
	if r.Action == "plan" {
		result := value.Map{"plan": plan, "preview_approval": value.MustDigest(plan)}
		if full, e := c.publicationPlan(ctx, plan); e == nil {
			result["publication"] = full
			result["publication_approval"] = value.MustDigest(full)
		} else {
			result["publication_blocked"] = true
		}
		return result, nil
	}
	if !preview && r.Action != "publish" {
		return nil, errors.New("unknown release action")
	}
	policy, err := c.Gate.Current()
	if err != nil {
		return nil, err
	}
	route, file := "prepare", "release-dry-run.yml"
	if preview {
		if err = servicepolicy.Check(ctx, r.Repository, "release_preview"); err != nil {
			return nil, err
		}
	} else {
		route, file = policy.Releases, "release.yml"
		if route != "explicit" && route != "automatic" {
			return nil, errors.New("release publication disabled")
		}
		plan, err = c.publicationPlan(ctx, plan)
		if err != nil {
			return nil, err
		}
	}
	if r.Version == "" || r.Approval != value.MustDigest(plan) || !value.Text(r.Source) || len(r.Source) > 1024 {
		return nil, errors.New("exact release version, current plan approval and source required")
	}
	approved := value.Map{"kind": kind, "workflow": file, "route": route, "version": r.Version, "source": r.Source, "approval": r.Approval, "publication_authority": c.authority(r.Action, r.Version)}
	return c.dispatch(ctx, r, plan, approved)
}

func (c Controller) dispatch(ctx context.Context, r Request, plan, approved value.Map) (value.Map, error) {
	op, err := c.Journal.Prepare(ctx, kind, r.Repository, plan, approved)
	if err != nil {
		return nil, err
	}
	req := value.Obj(op["request"])
	if !value.Equal(plan, req["expected"]) || !value.Equal(approved, req["approved"]) {
		return nil, errors.New("different retained release intent, reconcile original")
	}
	return c.Journal.Execute(ctx, value.String(op["operation"]), publisher{c, r}, op["status"] != "prepared")
}

type publisher struct {
	Controller
	request Request
}

func (p publisher) Check(ctx context.Context, op value.Map, after bool) error {
	if after {
		return nil
	}
	if p.request.Action == "recover" {
		plan, e := p.recoveryPlan(ctx, p.request)
		if e != nil || !value.Equal(plan, value.Obj(op["request"])["expected"]) || p.request.Approval != value.MustDigest(plan) {
			return errors.Join(e, errors.New("recovery evidence changed"))
		}
		return servicepolicy.Dispatch(ctx, value.Obj(op["request"]))
	}
	plan, err := p.plan(ctx, p.request)
	if err != nil {
		return err
	}
	if p.request.Action == "publish" {
		plan, err = p.publicationPlan(ctx, plan)
		if err != nil {
			return err
		}
	}
	if !value.Equal(plan, value.Obj(op["request"])["expected"]) || p.request.Approval != value.MustDigest(plan) {
		return errors.New("release proof changed")
	}
	return servicepolicy.Dispatch(ctx, value.Obj(op["request"]))
}
func (p publisher) Send(ctx context.Context, op value.Map) (any, error) {
	if err := p.Check(ctx, op, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	a := value.Obj(value.Obj(op["request"])["approved"])
	inputs := value.Map{"release-version": a["version"]}
	if p.request.Action == "recover" {
		inputs = value.Obj(value.Obj(value.Obj(op["request"])["expected"])["inputs"])
	}
	return p.API.Call(ctx, "POST", p.root()+"/actions/workflows/"+value.String(a["workflow"])+"/dispatches", value.Map{"ref": "main", "inputs": inputs})
}
func (p publisher) Observe(ctx context.Context, op value.Map) (any, error) {
	req := value.Obj(op["request"])
	id := value.Int(value.Obj(op["response"])["workflow_run_id"])
	plan := value.Obj(req["expected"])
	file := value.String(value.Obj(req["approved"])["workflow"])
	if _, err := p.run(ctx, id, plan, file); err != nil {
		return nil, err
	}
	return value.Map{"run": id, "workflow": file, "version": plan["version"], "head": plan["head"]}, nil
}

func (c Controller) status(ctx context.Context, r Request) (value.Map, error) {
	if !stable.MatchString(r.Version) {
		return nil, errors.New("exact version required")
	}
	result := value.Map{}
	for _, phase := range []string{"preview", "publish", "recover"} {
		op, err := c.find(phase, r.Version)
		if err != nil {
			return nil, err
		}
		if op == nil {
			continue
		}
		current := value.Map{"dispatch": op["status"]}
		result[phase] = current
		if op["status"] == "prepared" || op["status"] == "not_applied" {
			continue
		}
		receipt, err := c.Journal.Execute(ctx, value.String(op["operation"]), publisher{c, r}, true)
		if err != nil {
			return nil, err
		}
		ref := value.Obj(receipt["receipt"])
		run, err := c.run(ctx, value.Int(ref["run"]), value.Obj(value.Obj(op["request"])["expected"]), value.String(ref["workflow"]))
		if err != nil {
			return nil, err
		}
		current["dispatch"], current["receipt"], current["state"], current["conclusion"], current["attempt"] = "verified", ref, run["status"], run["conclusion"], run["run_attempt"]
	}
	return result, nil
}
