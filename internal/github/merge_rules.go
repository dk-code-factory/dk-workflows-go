package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const branchMergeQuery = `query($owner:String!,$name:String!,$number:Int!,$ref:String!){repository(owner:$owner,name:$name){ref(qualifiedName:$ref){name target{oid} branchProtectionRule{requiresApprovingReviews requiredApprovingReviewCount requiresCodeOwnerReviews requiresStrictStatusChecks requiresConversationResolution}} pullRequest(number:$number){id url headRefOid baseRefOid reviewDecision mergeStateStatus potentialMergeCommit{oid tree{oid} parents(first:3){nodes{oid}}} mergeQueue{id configuration{mergeMethod}} mergeQueueEntry{id state headCommit{oid} baseCommit{oid} enqueuer{login} mergeQueue{id}}}}}`

func MergeStatus(ctx context.Context, api API, p Pull) (value.Map, error) {
	owner, name, _ := strings.Cut(p.Repository, "/")
	data, err := graph(ctx, api, branchMergeQuery, value.Map{"owner": owner, "name": name, "number": p.Number, "ref": "refs/heads/" + p.BaseRef})
	if err != nil {
		return nil, err
	}
	repo := value.Obj(data["repository"])
	ref := value.Obj(repo["ref"])
	pr := value.Obj(repo["pullRequest"])
	if ref["name"] != p.BaseRef || value.Obj(ref["target"])["oid"] != p.BaseTip || !strings.EqualFold(value.String(pr["url"]), p.URL) || pr["headRefOid"] != p.Head || pr["baseRefOid"] != p.BaseTip || !value.Text(pr["id"]) {
		return nil, errors.New("merge rule target changed")
	}
	if _, present := ref["branchProtectionRule"]; !present {
		return nil, errors.New("missing branch protection evidence")
	}
	for _, key := range []string{"mergeQueue", "mergeQueueEntry", "reviewDecision", "potentialMergeCommit", "mergeStateStatus"} {
		if _, ok := pr[key]; !ok {
			return nil, errors.New("incomplete merge state")
		}
	}
	pr["protection"] = ref["branchProtectionRule"]
	return pr, nil
}

// Automatic merging supports individual global owners. Complex path
// assignments and teams require an explicit workflow or repository enforcement.
func globalOwner(rules string, approved map[int]string) bool {
	var owners []string
	for _, line := range strings.Split(rules, "\n") {
		content, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(content)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 || fields[0] != "*" {
			return false
		}
		owners = fields[1:]
	}
	for _, owner := range owners {
		login, ok := strings.CutPrefix(owner, "@")
		if !ok || !recipientName.MatchString(login) {
			continue
		}
		for _, name := range approved {
			if strings.EqualFold(name, login) {
				return true
			}
		}
	}
	return false
}

func mergeRequirements(status value.Map, rules []any, method string) (int, bool, error) {
	count := 0
	owner := false
	if status["protection"] != nil {
		rule := value.Obj(status["protection"])
		enabled, ok := rule["requiresApprovingReviews"].(bool)
		required, known := rule["requiresCodeOwnerReviews"].(bool)
		if !ok || !known {
			return 0, false, errors.New("incomplete classic review policy")
		}
		owner = required
		if enabled {
			count = max(1, value.Int(rule["requiredApprovingReviewCount"]))
		}
	}
	for _, raw := range rules {
		rule := value.Obj(raw)
		options := value.Obj(rule["parameters"])
		switch rule["type"] {
		case "pull_request":
			n := value.Int(options["required_approving_review_count"])
			required, ok := options["require_code_owner_review"].(bool)
			if !ok || n < 0 || !value.Equal(options["required_approving_review_count"], n) {
				return 0, false, errors.New("incomplete ruleset review policy")
			}
			count = max(count, n)
			owner = owner || required
			if methods := value.List(options["allowed_merge_methods"]); methods != nil {
				allowed := false
				for _, v := range methods {
					allowed = allowed || v == method
				}
				if !allowed {
					return 0, false, errors.New("merge method denied by ruleset")
				}
			}
		case "merge_queue":
			if status["mergeQueue"] == nil {
				return 0, false, errors.New("merge queue required but missing")
			}
		case "required_linear_history":
			if method == "merge" {
				return 0, false, errors.New("linear history required")
			}
		case "update":
			return 0, false, errors.New("restricted branch updates require operator review")
		}
	}
	return count, owner, nil
}

func MergeRules(ctx context.Context, api API, p Pull, dir, route, method string, actor int, status value.Map) (value.Map, error) {
	rules, err := Pages(ctx, api, fmt.Sprintf("repos/%s/rules/branches/%s", p.Repository, url.PathEscape(p.BaseRef)), "")
	if err != nil {
		return nil, err
	}
	count, owner, err := mergeRequirements(status, rules, method)
	if err != nil {
		return nil, err
	}
	d, err := Conversation(ctx, api, p)
	if err != nil {
		return nil, err
	}
	threads, err := Threads(ctx, api, p)
	if err != nil {
		return nil, err
	}
	d["threads"], d["pr"], d["head"], d["base"], d["target"] = threads, p.URL, p.Head, p.Base, p.BaseTip
	state, err := ReviewState(p, d)
	if err != nil || !state.Clear() {
		return nil, errors.Join(err, errors.New("unresolved merge feedback"))
	}
	delete(state.Approved, actor)
	for id, login := range state.Approved {
		if !recipientName.MatchString(login) {
			delete(state.Approved, id)
			continue
		}
		raw, err := api.Call(ctx, "GET", "repos/"+p.Repository+"/collaborators/"+login+"/permission", nil)
		if err != nil {
			return nil, err
		}
		access := value.Obj(raw)
		user := value.Obj(access["user"])
		if user["type"] != "User" || !strings.EqualFold(login, value.String(user["login"])) || !value.Equal(user["id"], id) || access["permission"] != "write" && access["permission"] != "admin" && access["permission"] != "maintain" {
			delete(state.Approved, id)
		}
	}
	if len(state.Approved) < count {
		return nil, errors.New("insufficient independent approvals on current head")
	}
	path, content, err := ownerRules(ctx, dir, p.BaseTip)
	if err != nil {
		return nil, err
	}
	if (owner || route == "owner_approval") && !globalOwner(content, state.Approved) {
		return nil, errors.New("current independent CODEOWNER approval required")
	}
	return value.Map{"rules": value.MustDigest(rules), "protection": status["protection"], "discussion": state.Digest, "owners": value.MustDigest([]string{path, content})}, nil
}
