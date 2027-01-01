package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type retryPublisher struct {
	runtime *Runtime
	journal publication.Journal
	hash    string
}

func (r *Runtime) PublishRetry(ctx context.Context, head, path string, reconcile bool) (value.Map, error) {
	j, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	op, err := j.Load(path)
	if err != nil {
		return nil, err
	}
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	expected := value.Obj(req["expected"])
	if req["kind"] != "ci-rerun" || req["target"] != r.PR || a["task"] != nil || a["publication_authority"] != nil || value.Obj(a["diagnosis"]) == nil || !publicationSHA.MatchString(head) || a["head"] != head || expected["head"] != head || a["upstream"] != r.Engine.Upstream || value.Int(a["run_id"]) < 1 || value.Int(a["attempt"]) < 1 {
		return nil, errors.New("original standalone retry, PR, head and upstream required")
	}
	return j.Execute(ctx, path, &retryPublisher{r, j, value.String(op["request_hash"])}, reconcile)
}

// Under the journal dispatch lock, account for other reservations and for
// tighter limits retained since this attempt was first prepared.
func (p *retryPublisher) allowance(op, a value.Map) error {
	ops, err := p.journal.Operations(p.runtime.PR)
	if err != nil {
		return err
	}
	limit, count, matched := 3, 0, 0
	for _, row := range ops {
		req := value.Obj(row["request"])
		other := value.Obj(req["approved"])
		if req["kind"] != "ci-rerun" || row["status"] == "not_applied" || other["head"] != a["head"] {
			continue
		}
		count++
		if raw := other["automatic_limit"]; raw != nil {
			n := value.Int(raw)
			if n < 0 || n > 3 || !value.Equal(n, raw) {
				return errors.New("invalid retained retry limit")
			}
			limit = min(limit, n)
		}
		if value.Equal(a["run_id"], other["run_id"]) && value.Equal(a["attempt"], other["attempt"]) {
			if row["operation_id"] != op["operation_id"] {
				return errors.New("conflicting retry for this attempt")
			}
			matched++
		}
	}
	if matched != 1 || count > limit || a["automatic_limit"] == nil {
		return errors.New("retry reservation missing or allowance exhausted")
	}
	return nil
}

func (r *Runtime) validateRetry(ctx context.Context, a value.Map) error {
	d := value.Obj(a["diagnosis"])
	root, err := r.Locations.Path("ci")
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "retry", value.MustDigest(r.PR))
	if resolved, err := storage.PrivateRoot(dir, r.Directory); err != nil || resolved != dir {
		return errors.New("expected private retry evidence directory")
	}
	for key, suffix := range map[string]string{"source_file": ".json", "archive_file": ".zip"} {
		file := value.String(d[key])
		if filepath.Dir(file) != dir {
			return errors.New("foreign retry evidence")
		}
		raw, mode, err := storage.ReadRegular(file, 16<<20)
		if err != nil || mode&0077 != 0 || file != filepath.Join(dir, value.Hash(raw)+suffix) {
			return errors.New("missing or corrupt original retry evidence")
		}
	}
	// Other workflows may already be retrying. Only this workflow's jobs
	// and checks enter its capture, while all PR file and ref inputs remain.
	inspection, err := r.inspectRetry(ctx, value.String(a["head"]), nil, value.Obj(a["behavior"]), value.Int(a["run_id"]))
	if err != nil {
		return err
	}
	runs := value.List(inspection["runs"])
	if len(runs) != 1 || value.Obj(runs[0])["capture"] != d["capture"] || len(value.List(inspection["blockers"])) != 0 {
		return errors.New("failed workflow diagnosis changed")
	}
	assessment := value.Map{"run_id": a["run_id"], "attempt": a["attempt"], "jobs": d["jobs"]}
	eligible, blockers, err := ci.RetryDiagnoses(ctx, inspection, value.Map{"capture": inspection["capture"], "runs": []any{assessment}})
	if err != nil || len(eligible) != 1 || len(blockers) != 0 || !value.Equal(eligible[0]["diagnosis"], d) {
		return errors.New("retry diagnosis no longer supported")
	}
	return nil
}

func (p *retryPublisher) Check(ctx context.Context, op value.Map, after bool) error {
	if op["request_hash"] != p.hash {
		return errors.New("retry operation was refreshed")
	}
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	r := p.runtime
	if !after {
		if err := p.allowance(op, a); err != nil {
			return err
		}
		_, err := ci.Classify(ctx, time.Minute, nil, func(call context.Context) (bool, error) { return true, r.evidenceReader().validateRetry(call, a) })
		if err != nil {
			return err
		}
		// Use the same fix-owner write policy as managed infrastructure reruns.
		if err := publication.ConfigAuthorization(r.Engine.Config, "dk-workflows:dk-pr-fix", r.Repository, r.Engine.Upstream, nil)(ctx, "commit-suggestion", a); err != nil {
			return err
		}
		if err := servicepolicy.Check(ctx, r.Repository, "rerun_ci"); err != nil {
			return err
		}
	}
	pin, err := r.ObserveBoundary(ctx, "ci")
	if err != nil {
		return err
	}
	if pin.Pull.Head != a["head"] || pin.Pull.Base != value.Obj(req["expected"])["base"] {
		return errors.New("PR changed before retry verification")
	}
	if !after {
		if err := github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
			return err
		}
	}
	if after {
		return requireCIRerunAttempt(ctx, r.API, pin.Pull, a, true)
	}
	run, err := r.API.Call(ctx, "GET", fmt.Sprintf("repos/%s/actions/runs/%d", pin.Pull.Repository, value.Int(a["run_id"])), nil)
	m := value.Obj(run)
	if err != nil || !value.Equal(m["id"], a["run_id"]) || !value.Equal(m["run_attempt"], a["attempt"]) || m["head_sha"] != a["head"] || m["status"] != "completed" || m["conclusion"] != "failure" && m["conclusion"] != "timed_out" {
		return errors.New("current failed attempt changed before dispatch")
	}
	return nil
}

func (p *retryPublisher) Send(ctx context.Context, op value.Map) (any, error) {
	if err := p.Check(ctx, op, false); err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	r := p.runtime
	a := value.Obj(value.Obj(op["request"])["approved"])
	c, err := newFlakeCollector(r.API, r.Repository, 1)
	if err != nil {
		return nil, publication.BeforeDispatch(err)
	}
	return r.API.Call(ctx, "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", c.repo, value.Int(a["run_id"])), nil)
}
func (p *retryPublisher) Observe(ctx context.Context, op value.Map) (any, error) {
	if err := p.Check(ctx, op, true); err != nil {
		return nil, err
	}
	a := value.Obj(value.Obj(op["request"])["approved"])
	return value.Map{"head": a["head"], "run_id": a["run_id"], "attempt": value.Int(a["attempt"]) + 1}, nil
}
