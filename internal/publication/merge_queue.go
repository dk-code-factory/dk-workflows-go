package publication

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const enqueue = `mutation($input:EnqueuePullRequestInput!){enqueuePullRequest(input:$input){clientMutationId mergeQueueEntry{id}}}`

func syntheticRevision(pull github.Pull, status value.Map) (string, string, error) {
	m := value.Obj(status["potentialMergeCommit"])
	parents := value.List(value.Obj(m["parents"])["nodes"])
	id, tree := value.String(m["oid"]), value.String(value.Obj(m["tree"])["oid"])
	if !sha.MatchString(id) || !sha.MatchString(tree) || len(parents) != 2 || value.Obj(parents[0])["oid"] != pull.BaseTip || value.Obj(parents[1])["oid"] != pull.Head {
		return "", "", errors.New("synthetic merge commit does not bind the reviewed target and head")
	}
	return id, tree, nil
}

func (p GitHubPublisher) serviceMergeProof(ctx context.Context, pull github.Pull, status, actor, request value.Map) (value.Map, error) {
	var release value.Map
	if p.ReleaseProof != nil {
		proof, err := p.ReleaseProof(ctx, pull)
		if err != nil || proof == nil {
			return nil, errors.Join(err, errors.New("release merge evidence missing"))
		}
		release = proof
	} else if err := checkReleaseMerge(ctx, p.Directory, pull); err != nil {
		return nil, err
	}
	route := value.String(request["service_route"])
	if route == "" {
		route = "explicit"
	}
	method := value.String(request["method"])
	rules, err := github.MergeRules(ctx, p.API, pull, p.Directory, route, method, value.Int(actor["id"]), status)
	if err != nil {
		return nil, err
	}
	if release != nil {
		rules["release"] = release
	}
	if status["mergeQueueEntry"] != nil {
		return nil, errors.New("already enqueued, observe the original queue entry")
	}
	if status["mergeQueue"] != nil {
		queue := value.Obj(status["mergeQueue"])
		if !value.Text(queue["id"]) || !strings.EqualFold(value.String(value.Obj(queue["configuration"])["mergeMethod"]), method) {
			return nil, errors.New("merge queue method does not match authorized method")
		}
		rules["queue"], rules["node"], rules["actor"] = queue["id"], status["id"], actor["login"]
	}
	id, tree, err := syntheticRevision(pull, status)
	if err != nil {
		return nil, err
	}
	synthetic := pull
	synthetic.Head = id
	snapshot, err := github.RoundSnapshot(ctx, p.API, synthetic)
	if err != nil {
		return nil, err
	}
	if snapshot["result"] != "success" && snapshot["result"] != "no_checks" {
		return nil, errors.New("synthetic merge checks are not clear")
	}
	if snapshot["result"] == "no_checks" && len(value.List(snapshot["workflows"])) != 0 {
		return nil, errors.New("synthetic workflow has no verified checks")
	}
	rules["synthetic"], rules["tree"], rules["checks"] = id, tree, mergeChecksDigest(value.List(snapshot["checks"]), value.List(snapshot["workflows"]), value.List(snapshot["required_checks"]))
	return rules, nil
}

func (p GitHubPublisher) queueReceipt(ctx context.Context, operation value.Map) (value.Map, error) {
	record := value.Obj(operation["request"])
	req := value.Obj(record["approved"])
	proof := value.Obj(value.Obj(value.Obj(record["expected"])["merge"])["service"])
	data := value.Obj(value.Obj(value.Obj(operation["response"])["data"])["enqueuePullRequest"])
	entryID := value.String(value.Obj(data["mergeQueueEntry"])["id"])
	if !value.Text(entryID) || !value.Text(operation["operation_id"]) || data["clientMutationId"] != operation["operation_id"] {
		return nil, errors.New("missing native queue attribution, do not resend")
	}
	pull, err := p.currentPull(ctx, value.String(req["pr"]))
	if err != nil {
		return nil, err
	}
	status, err := github.MergeStatus(ctx, p.API, pull)
	if err != nil {
		return nil, err
	}
	entry := value.Obj(status["mergeQueueEntry"])
	if status["id"] != proof["node"] || pull.Head != req["head"] || entry["id"] != entryID || value.Obj(entry["mergeQueue"])["id"] != proof["queue"] || value.Obj(entry["enqueuer"])["login"] != proof["actor"] {
		return nil, errors.New("queue entry moved or removed, reconcile without replay")
	}
	return value.Map{"queue": proof["queue"], "entry": entryID, "pr": pull.URL, "head": pull.Head, "enqueued": true}, nil
}

// QueueProgress is observation only. A group can be rebuilt or removed.
// Even a passing group never establishes a merged pull request.
func (p GitHubPublisher) QueueProgress(ctx context.Context, pull github.Pull, status value.Map) (value.Map, error) {
	entry := value.Obj(status["mergeQueueEntry"])
	if !value.Text(entry["id"]) || !value.Text(value.Obj(status["mergeQueue"])["id"]) || value.Obj(entry["mergeQueue"])["id"] != value.Obj(status["mergeQueue"])["id"] {
		return nil, errors.New("queue identity missing")
	}
	result := value.Map{"entry": entry["id"], "state": entry["state"], "merged": false}
	switch entry["state"] {
	case "QUEUED", "UNMERGEABLE":
		return result, nil
	case "LOCKED", "AWAITING_CHECKS", "MERGEABLE":
	default:
		return nil, errors.New("unknown GitHub merge queue state")
	}
	group := value.String(value.Obj(entry["headCommit"])["oid"])
	base := value.String(value.Obj(entry["baseCommit"])["oid"])
	if !sha.MatchString(group) || !sha.MatchString(base) || group == pull.Head || group == value.Obj(status["potentialMergeCommit"])["oid"] {
		return nil, errors.New("missing distinct merge group revision")
	}
	candidate := pull
	candidate.Head = group
	round, err := github.RoundSnapshot(ctx, p.API, candidate)
	if err != nil {
		return nil, err
	}
	fresh, err := github.MergeStatus(ctx, p.API, pull)
	if err != nil || !value.Equal(fresh["mergeQueueEntry"], entry) {
		return nil, errors.Join(err, errors.New("group changed during observation"))
	}
	result["group"], result["base"], result["checks"] = group, base, round
	return result, nil
}

// A rebase has new commit IDs. Require a linear chain of the original size,
// rooted at the reviewed target, with the synthetic merge's exact final tree.
func (p GitHubPublisher) verifyRebase(ctx context.Context, root, target string, object, proof value.Map) error {
	count := value.Int(proof["commits"])
	if count < 1 || count > 250 || !sha.MatchString(value.String(proof["tree"])) || value.Obj(object["tree"])["sha"] != proof["tree"] {
		return errors.New("unverified rebased tree or commit count")
	}
	for n := 0; n < count; n++ {
		parents := value.List(object["parents"])
		if len(parents) != 1 {
			return errors.New("rebased history is not linear")
		}
		id := value.String(value.Obj(parents[0])["sha"])
		if n == count-1 && id == target {
			return nil
		}
		if id == target || !sha.MatchString(id) || n == count-1 {
			break
		}
		raw, err := p.API.Call(ctx, "GET", fmt.Sprintf("%s/git/commits/%s", root, id), nil)
		object = value.Obj(raw)
		if err != nil || object["sha"] != id {
			return errors.New("rebased commit unavailable")
		}
	}
	return errors.New("rebased ancestry differs from reviewed target")
}

// Merging these release PRs can initiate publication. Ordinary merge
// authority never substitutes for the dedicated release controller.
func checkReleaseMerge(ctx context.Context, dir string, pull github.Pull) error {
	if strings.HasPrefix(strings.ToLower(pull.HeadRef), "release/") {
		return errors.New("release branch requires separate publication authority")
	}
	path := map[string]string{"scylladb/alternator-client-csharp": "ScyllaDB.Alternator.csproj", "scylladb/alternator-client-cpp": "VERSION"}[strings.ToLower(pull.Repository)]
	if path == "" {
		return nil
	}
	raw, err := tasks.Git(ctx, dir, "--no-replace-objects", "diff", "--no-ext-diff", "--name-only", pull.BaseTip+"..."+pull.Head, "--", path)
	if err != nil || len(raw) != 0 {
		return errors.Join(err, errors.New("release-sensitive changes need separate authorization"))
	}
	return nil
}
