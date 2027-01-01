package alternatives

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var rejectionHead = regexp.MustCompile(`^[a-f0-9]{40}$`)

// ReconcileRejection reads a verified publication. It never dispatches a
// review or counts historical design work as current ordinary review.
func ReconcileRejection(ctx context.Context, store *tasks.Store, journal publication.Journal, path string, api github.API) (value.Map, error) {
	return reconcileSnapshot(ctx, store, journal, path, api, false, "")
}

func ReconcileAssessedRejection(ctx context.Context, store *tasks.Store, journal publication.Journal, path string, api github.API, request string) (value.Map, error) {
	return reconcileSnapshot(ctx, store, journal, path, api, true, request)
}

func reconcileSnapshot(ctx context.Context, store *tasks.Store, journal publication.Journal, path string, api github.API, assessed bool, request string) (value.Map, error) {
	read := func() (value.Map, error) {
		if !assessed {
			return store.LegacyAlternativeStages(reviewOwner)
		}
		if request != "" {
			return store.RequestedStages(ctx, reviewOwner, request)
		}
		snapshot, err := store.AssessedStages(reviewOwner)
		if err != nil {
			return nil, err
		}
		inventory := value.Obj(value.Obj(snapshot["stages"])["inventory"])
		if prior := value.Obj(value.Obj(inventory["assigned"])["request"]); prior != nil {
			return store.RequestedStages(ctx, reviewOwner, value.String(prior["path"]))
		}
		return snapshot, nil
	}
	snapshot, err := read()
	if err != nil {
		return nil, err
	}
	if snapshot["owner"] != reviewOwner {
		return nil, errors.New("incoming review evidence required")
	}
	result, err := observeRejection(ctx, store.Subject, value.Obj(snapshot["stages"]), journal, path, api, assessed, request != "")
	if err != nil {
		return nil, err
	}
	fresh, err := read()
	if err != nil || !value.Equal(snapshot, fresh) {
		return nil, errors.New("alternatives evidence changed during reconciliation")
	}
	return result, nil
}

func observeRejection(ctx context.Context, subject, stages value.Map, journal publication.Journal, path string, api github.API, assessed, manual bool) (value.Map, error) {
	var plan value.Map
	var refs []any
	var err error
	if assessed {
		plan, err = assessedPlanWithEvidence(ctx, reviewOwner, reviewOwner, stages, &refs)
	} else {
		plan, err = legacyPlan(ctx, reviewOwner, reviewOwner, stages)
	}
	if err != nil {
		return nil, err
	}
	return observeVerified(ctx, subject, stages, journal, path, api, assessed, manual, plan, refs)
}

func observeVerified(ctx context.Context, subject, stages value.Map, journal publication.Journal, path string, api github.API, assessed, manual bool, plan value.Map, refs []any) (value.Map, error) {
	if plan["outcome"] != "mismatch_verified" {
		return nil, errors.New("independent mismatch verification required")
	}
	record := func(stage string) value.Map { return value.Obj(value.Obj(stages[stage])["record"]) }
	head := value.String(value.Obj(record("alignment")["commits"])["head"])
	pr, repo := value.String(subject["pr"]), value.String(subject["repository"])
	op, err := journal.Load(path)
	if err != nil {
		return nil, err
	}
	req := value.Obj(op["request"])
	approved := value.Obj(req["approved"])
	if !rejectionHead.MatchString(head) || value.Obj(record("verification")["commits"])["head"] != head {
		return nil, errors.New("verification must refer to the alignment commit")
	}
	if op["status"] != "verified" || op["receipt"] == nil || req["kind"] != "post-review" || !strings.EqualFold(value.String(req["target"]), pr) {
		return nil, errors.New("verified review operation for this PR required")
	}
	comments := value.List(approved["comments"])
	if approved["kind"] != "post-review" || approved["pr"] != pr || approved["head"] != head ||
		!value.Text(approved["actor"]) || approved["event"] != "REQUEST_CHANGES" ||
		approved["body"] != plan["required_changes"] || !value.Text(plan["required_changes"]) ||
		approved["comments"] != nil && (comments == nil || len(comments) > 0) {
		return nil, errors.New("verified rejection for the same PR, head and exact required changes without inline comments required")
	}
	before, err := github.FetchPull(ctx, api, repo, pr)
	if err != nil {
		return nil, err
	}
	if _, err := (publication.GitHubPublisher{API: api}).Observe(ctx, op); err != nil {
		return nil, err
	}
	after, err := github.FetchPull(ctx, api, repo, pr)
	if err != nil || before.Head != after.Head || !rejectionHead.MatchString(after.Head) {
		return nil, errors.New("PR changed during rejection reconciliation")
	}
	fresh, err := journal.Load(path)
	if err != nil || !value.Equal(op, fresh) {
		return nil, errors.New("review operation changed during reconciliation")
	}
	if manual && (before.Body != after.Body || head != after.Head || !matchesPR(ctx, value.Obj(stages["alignment"]), after)) {
		return nil, errors.New("explicit alternatives request requires current alignment")
	}
	plan["head"], plan["current_head"] = head, after.Head
	plan["ordinary_review_complete"], plan["publicationAuthority"] = false, false
	if head == after.Head {
		plan["outcome"], plan["complete"] = "alternatives_rejected", true
		return plan, nil
	}
	if !assessed {
		for _, stage := range []string{"comparison", "selection", "alignment", "verification"} {
			refs = append(refs, record(stage)["reference"])
		}
	}
	for _, ref := range refs {
		if !value.Text(ref) {
			return nil, errors.New("missing original design reference")
		}
	}
	plan["outcome"], plan["release_reviewers"], plan["governing_evidence"] = "planned", true, refs
	return plan, nil
}
