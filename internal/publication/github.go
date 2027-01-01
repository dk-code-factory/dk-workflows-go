package publication

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Authorizer func(context.Context, string, value.Map) error

// GitHubPublisher dispatches structured API requests. Authorize must read the
// current permission and its source; a prepared receipt is not authorization.
type GitHubPublisher struct {
	// ReleaseProof is installed only by the release controller. Ordinary
	// publication requests cannot supply it through JSON.
	ReleaseProof func(context.Context, github.Pull) (value.Map, error)
	Directory    string
	API          github.API
	Authorize    Authorizer
	ReplyJournal *Journal // resolution consumes a separately verified reply operation
	// Guard rechecks caller-specific authority on the exact retained payload.
	// The journal reads effects before invoking the post-effect guard.
	Guard func(context.Context, value.Map, bool) error
}

func endpoint(pr string) (string, string, error) {
	u, e := url.Parse(pr)
	if e != nil {
		return "", "", e
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 {
		return "", "", errors.New("canonical PR URL required")
	}
	subject, e := tasks.Identity(u.Host+"/"+parts[0]+"/"+parts[1], pr)
	if e != nil || subject["pr"] != pr {
		return "", "", errors.New("canonical PR URL required")
	}
	return "repos/" + parts[0] + "/" + parts[1], parts[3], nil
}
func (p GitHubPublisher) metadata(ctx context.Context, pr string) (value.Map, error) {
	pull, e := p.currentPull(ctx, pr)
	if e != nil {
		return nil, e
	}
	if !sha.MatchString(pull.Head) || !sha.MatchString(pull.Base) || !sha.MatchString(pull.BaseTip) {
		return nil, errors.New("PR identity or head unavailable")
	}
	return value.Map{"url": pr, "headRefOid": pull.Head, "title": pull.Title, "body": pull.Body,
		"lifecycle": value.Map{"base": pull.Base, "target": pull.BaseTip, "head_ref": pull.HeadRef, "head_repository": pull.HeadRepository, "base_ref": pull.BaseRef, "state": pull.State, "draft": pull.Draft}}, nil
}

func (p GitHubPublisher) currentPull(ctx context.Context, pr string) (github.Pull, error) {
	root, _, err := endpoint(pr)
	if err != nil {
		return github.Pull{}, err
	}
	u, _ := url.Parse(pr)
	pin, err := github.ObserveLifecycle(ctx, p.API, u.Host+"/"+strings.TrimPrefix(root, "repos/"), pr)
	return pin.Pull, err
}

var sha = regexp.MustCompile(`^[a-f0-9]{40}$`)
var login = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func positive(v any) bool { return value.Int(v) > 0 && value.Equal(v, value.Int(v)) }
func (p GitHubPublisher) authorize(ctx context.Context, request value.Map) error {
	if p.API == nil || p.Authorize == nil {
		return errors.New("publication requires native GitHub API and current explicit permission resolver")
	}
	return p.Authorize(ctx, value.String(request["kind"]), request)
}
func (p GitHubPublisher) replies(ctx context.Context, request value.Map) ([]any, error) {
	return p.replyList(ctx, request, true)
}
func (p GitHubPublisher) replyList(ctx context.Context, request value.Map, filter bool) ([]any, error) {
	root, number, e := endpoint(value.String(request["pr"]))
	if e != nil {
		return nil, e
	}
	route := root + "/issues/" + number + "/comments"
	if request["kind"] == "reply-inline" {
		route = root + "/pulls/" + number + "/comments"
	}
	all, e := github.Pages(ctx, p.API, route, "")
	if e != nil {
		return nil, e
	}
	filtered := []any{}
	seen := map[int]bool{}
	for _, raw := range all {
		m := value.Obj(raw)
		id := value.Int(m["id"])
		if !positive(m["id"]) || seen[id] {
			return nil, errors.New("missing or duplicate reply identity")
		}
		seen[id] = true
		if !filter || request["kind"] != "reply-inline" || value.Equal(m["in_reply_to_id"], request["parent"]) {
			filtered = append(filtered, m)
		}
	}
	return filtered, nil
}
func ids(items []any) []any {
	result := []any{}
	for _, raw := range items {
		result = append(result, value.Obj(raw)["id"])
	}
	return result
}
func contains(list []any, v any) bool {
	for _, item := range list {
		if value.Equal(item, v) {
			return true
		}
	}
	return false
}
func containsIdentity(list []any, identity any) bool {
	name, ok := identity.(string)
	if !ok {
		return false
	}
	for _, item := range list {
		if strings.EqualFold(value.String(item), name) {
			return true
		}
	}
	return false
}
func projection(m value.Map, keys ...string) value.Map {
	result := value.Map{}
	for _, k := range keys {
		result[k] = m[k]
	}
	return result
}
func (p GitHubPublisher) actor(ctx context.Context) (value.Map, error) {
	raw, e := p.API.Call(ctx, "GET", "user", nil)
	if e != nil {
		return nil, e
	}
	m := value.Obj(raw)
	if !positive(m["id"]) || !value.Text(m["login"]) {
		return nil, errors.New("complete current GitHub actor identity required")
	}
	return m, nil
}

func matchesPublicationActor(request, actor value.Map) bool {
	return actor["login"] == request["actor"] && (request["actor_id"] == nil || value.Equal(request["actor_id"], actor["id"]))
}

// Prepare captures exact current metadata and preexisting object IDs. It is a
// read-only network phase; Journal.Prepare then persists the reviewed request.
func (p GitHubPublisher) Prepare(ctx context.Context, raw value.Map) (value.Map, value.Map, error) {
	if raw == nil {
		return nil, nil, errors.New("publication request must be object")
	}
	request := value.Clone(raw).(value.Map)
	if e := p.authorize(ctx, request); e != nil {
		return nil, nil, e
	}
	kind := value.String(request["kind"])
	pr := value.String(request["pr"])
	root, n, e := endpoint(pr)
	if e != nil {
		return nil, nil, e
	}
	if !sha.MatchString(value.String(request["head"])) {
		return nil, nil, errors.New("full reviewed head required")
	}
	meta, e := p.metadata(ctx, pr)
	if e != nil {
		return nil, nil, e
	}
	if meta["headRefOid"] != request["head"] {
		return nil, nil, errors.New("PR head changed")
	}
	if lifecycle := value.Obj(meta["lifecycle"]); request["base"] != nil && request["base"] != lifecycle["base"] || request["target"] != nil && request["target"] != lifecycle["target"] {
		return nil, nil, errors.New("PR base or target changed")
	}
	expected := value.Map{"metadata": meta}
	switch kind {
	case "create-draft-pr":
		existing, err := p.draftState(ctx, request, meta, true)
		if err != nil {
			return nil, nil, err
		}
		expected["existing"] = existing
	case "edit-pr":
		fields := value.Obj(request["fields"])
		if len(fields) == 0 {
			return nil, nil, errors.New("reviewed title/body fields required")
		}
		for k, v := range fields {
			if k != "title" && k != "body" {
				return nil, nil, errors.New("unsupported PR field")
			}
			text, ok := v.(string)
			if !ok || (k == "title" && (!value.Text(text) || strings.ContainsAny(text, "\r\n"))) {
				return nil, nil, errors.New("title/body must be text; title must be a nonempty single line")
			}
		}
		expected = meta
	case "reply-inline", "reply-comment":
		if !value.Text(request["body"]) || (kind == "reply-inline" && !positive(request["parent"])) {
			return nil, nil, errors.New("reviewed reply body and inline parent required")
		}
		actor, e := p.actor(ctx)
		if e != nil {
			return nil, nil, e
		}
		request["actor"] = actor["login"]
		items, e := p.replies(ctx, request)
		if e != nil {
			return nil, nil, e
		}
		expected = value.Merge(meta, value.Map{"reply_ids": ids(items)})
		var identical []value.Map
		for _, raw := range items {
			m := value.Obj(raw)
			if m["body"] == request["body"] && matchesPublicationActor(request, value.Obj(m["user"])) {
				identical = append(identical, m)
			}
		}
		if len(identical) > 1 {
			return nil, nil, errors.New("existing identical replies ambiguous")
		}
		if len(identical) == 1 {
			request["existing_reply"] = identical[0]["id"]
		}
	case "resolve-thread":
		if e = p.checkAnsweredThread(ctx, request); e != nil {
			return nil, nil, e
		}
		thread, e := p.thread(ctx, request, true)
		if e != nil {
			return nil, nil, e
		}
		expected["thread"] = thread
	case "request-review":
		count := 0
		for _, k := range []string{"reviewers", "team_reviewers"} {
			list := value.List(request[k])
			if list == nil {
				if _, ok := request[k]; ok {
					return nil, nil, errors.New("review recipients must be arrays")
				}
				list = []any{}
				request[k] = list
			}
			seen := map[string]bool{}
			for _, v := range list {
				s := value.String(v)
				if !login.MatchString(s) || seen[strings.ToLower(s)] {
					return nil, nil, errors.New("review recipients must be distinct native logins/team slugs")
				}
				seen[strings.ToLower(s)] = true
				count++
			}
		}
		if count == 0 {
			return nil, nil, errors.New("review recipient required")
		}
		if e = p.prepareReviewRequest(ctx, request, expected); e != nil {
			return nil, nil, e
		}
	case "post-review":
		if request["event"] == nil {
			request["event"] = "COMMENT"
		}
		event := request["event"]
		if event != "COMMENT" && event != "APPROVE" && event != "REQUEST_CHANGES" {
			return nil, nil, errors.New("unsupported review event")
		}
		if request["body"] == nil {
			request["body"] = ""
		}
		if _, ok := request["body"].(string); !ok {
			return nil, nil, errors.New("review body must be text")
		}
		if e = p.ValidateComments(ctx, request); e != nil {
			return nil, nil, e
		}
		if event != "APPROVE" && !value.Text(request["body"]) && len(value.List(request["comments"])) == 0 {
			return nil, nil, errors.New("review requires a body or inline comments")
		}
		actor, e := p.actor(ctx)
		if e != nil {
			return nil, nil, e
		}
		request["actor"] = actor["login"]
		if event == "APPROVE" {
			if request["actor_id"] != nil && !value.Equal(request["actor_id"], actor["id"]) {
				return nil, nil, errors.New("approval actor changed")
			}
			request["actor_id"] = actor["id"]
			pull, e := p.API.Call(ctx, "GET", root+"/pulls/"+n, nil)
			if e != nil {
				return nil, nil, e
			}
			if value.Obj(pull)["draft"] != false || value.Obj(value.Obj(pull)["head"])["sha"] != request["head"] {
				return nil, nil, errors.New("approval requires the current non-draft head")
			}
			author := value.Obj(value.Obj(pull)["user"])
			if !positive(author["id"]) || value.Equal(author["id"], actor["id"]) {
				return nil, nil, errors.New("cannot approve own PR; verified author identity required")
			}
			expected["approval_identity"] = value.Map{"actor_id": actor["id"], "author_id": author["id"], "actor": actor["login"]}
		}
		reviews, e := github.Pages(ctx, p.API, root+"/pulls/"+n+"/reviews", "")
		if e != nil {
			return nil, nil, e
		}
		expected["review_ids"] = ids(reviews)
		if request["publication_authority"] != nil || event == "APPROVE" {
			delete(request, "existing_review")
			for _, raw := range reviews {
				review := value.Obj(raw)
				if !matchesReview(request, review) {
					continue
				}
				if _, err := p.observeComments(ctx, request, review); err != nil {
					if errors.Is(err, errDifferentReviewComments) {
						continue
					}
					return nil, nil, errors.Join(err, errors.New("existing similar review requires reconciliation before publication"))
				}
				if request["existing_review"] != nil {
					return nil, nil, errors.New("existing identical reviews are ambiguous")
				}
				request["existing_review"] = review["id"]
			}
		}
	case "merge-pr":
		if request["base"] == nil || request["target"] == nil {
			return nil, nil, errors.New("merge requires an explicitly reviewed base and target")
		}
		pull, err := p.currentPull(ctx, pr)
		if err != nil {
			return nil, nil, err
		}
		proof, err := p.mergeProof(ctx, request, pull)
		if err != nil {
			return nil, nil, err
		}
		expected["merge"] = proof
	default:
		return nil, nil, fmt.Errorf("publication %s requires its Go domain handler", kind)
	}
	return expected, request, nil
}

// MetadataCurrent is only a routing hint for historical receipt reuse. The
// journal must still observe the effect and run its full current Check.
func (p GitHubPublisher) MetadataCurrent(ctx context.Context, operation value.Map) (bool, error) {
	record := value.Obj(operation["request"])
	request := value.Obj(record["approved"])
	meta, err := p.metadata(ctx, value.String(request["pr"]))
	if err != nil {
		return false, err
	}
	return value.Equal(meta, publicationMetadata(request, value.Obj(record["expected"]), true)), nil
}

func publicationMetadata(request, expected value.Map, verified bool) value.Map {
	switch request["kind"] {
	case "edit-pr":
		if verified {
			return value.Merge(expected, value.Obj(request["fields"]))
		}
		return expected
	case "reply-inline", "reply-comment":
		wanted := value.Merge(expected, value.Map{})
		delete(wanted, "reply_ids")
		return wanted
	default:
		return value.Obj(expected["metadata"])
	}
}

func (p GitHubPublisher) Check(ctx context.Context, operation value.Map, verified bool) error {
	record := value.Obj(operation["request"])
	request, expected := value.Obj(record["approved"]), value.Obj(record["expected"])
	if request["kind"] != record["kind"] || request["pr"] != record["target"] {
		return errors.New("publication payload target/kind changed")
	}
	if e := p.authorize(ctx, request); e != nil {
		return e
	}
	if p.Guard != nil {
		if e := p.Guard(ctx, operation, verified); e != nil {
			return e
		}
	}
	if request["kind"] == "merge-pr" && verified {
		receipt, err := p.Observe(ctx, operation)
		if err != nil {
			return err
		}
		if !value.Equal(receipt, operation["receipt"]) {
			return errors.New("original merge receipt changed")
		}
		return nil
	}
	meta, e := p.metadata(ctx, value.String(request["pr"]))
	if e != nil {
		return e
	}
	kind := request["kind"]
	wanted := publicationMetadata(request, expected, verified)
	if (kind == "reply-inline" || kind == "reply-comment") && operation["reply_dispositions"] != nil {
		return errors.New("use publication reconcile-reply for the historical receipt")
	}
	if !value.Equal(meta, wanted) {
		return errors.New("PR head or governing metadata changed")
	}
	if kind == "create-draft-pr" {
		existing, err := p.draftState(ctx, request, meta, !verified)
		if err != nil {
			return err
		}
		if !verified && !value.Equal(existing, expected["existing"]) {
			return errors.New("draft candidates changed before publication")
		}
	}
	if kind == "resolve-thread" {
		if e := p.checkAnsweredThread(ctx, request); e != nil {
			return e
		}
		thread, e := p.thread(ctx, request, true)
		if e != nil {
			return e
		}
		wanted := value.Obj(expected["thread"])
		if verified && wanted["resolved"] != true {
			wanted = value.Merge(wanted, value.Map{"resolved": true})
			if request["actor_id"] != nil {
				wanted["resolved_by"] = request["actor_id"]
			}
		}
		if !value.Equal(thread, wanted) {
			return errors.New("answered thread changed before resolution")
		}
	}
	if verified {
		return nil
	}
	if kind == "reply-inline" || kind == "reply-comment" {
		items, e := p.replies(ctx, request)
		if e != nil {
			return e
		}
		if !value.Equal(ids(items), expected["reply_ids"]) {
			return errors.New("reply conversation changed before publication")
		}
		actor, e := p.actor(ctx)
		if e != nil {
			return e
		}
		if !matchesPublicationActor(request, actor) {
			return errors.New("reply actor changed")
		}
		return nil
	}
	if kind == "request-review" {
		return p.checkReviewRequest(ctx, request, expected)
	}
	if kind == "post-review" {
		captured, approved, e := p.Prepare(ctx, request)
		if e != nil {
			return e
		}
		// The workflow guard independently checks its native clean-review proof.
		if request["event"] == "APPROVE" && p.Guard != nil && expected["clean_review"] != nil {
			captured["clean_review"] = expected["clean_review"]
		}
		if !value.Equal(captured, expected) || !value.Equal(approved, request) {
			return errors.New("review payload, actor or existing reviews changed")
		}
	}
	if kind == "merge-pr" {
		pull, err := p.currentPull(ctx, value.String(request["pr"]))
		if err != nil {
			return err
		}
		proof, err := p.mergeProof(ctx, request, pull)
		if err != nil {
			return err
		}
		if !value.Equal(proof, expected["merge"]) {
			return errors.New("current merge checks, review decision or actor changed; refresh merge evidence")
		}
	}
	return nil
}
func (p GitHubPublisher) Send(ctx context.Context, operation value.Map) (any, error) {
	record := value.Obj(operation["request"])
	request, expected := value.Obj(record["approved"]), value.Obj(record["expected"])
	// Recheck after durable intent, including direct adapter callers. Supported
	// comment/edit/review endpoints have no atomic current-head/base guard.
	// Reviews still pin commit_id; post-send lifecycle races stay uncertain.
	if e := p.Check(ctx, operation, false); e != nil {
		return nil, &notDispatchedError{e}
	}
	if p.Guard != nil || request["kind"] == "merge-pr" {
		current, e := p.metadata(ctx, value.String(request["pr"]))
		if e != nil || !value.Equal(current, publicationMetadata(request, expected, false)) {
			return nil, &notDispatchedError{errors.Join(e, errors.New("governing PR metadata changed before dispatch"))}
		}
	}
	root, n, e := endpoint(value.String(request["pr"]))
	if e != nil {
		return nil, e
	}
	switch request["kind"] {
	case "create-draft-pr":
		response, err := p.API.Call(ctx, "POST", root+"/pulls", value.Map{"head": request["head_branch"], "base": request["base_branch"], "title": request["title"], "body": request["body"], "draft": true})
		if response == nil {
			return nil, err
		}
		return projection(value.Obj(response), "id", "html_url"), err
	case "edit-pr":
		fields := value.Obj(request["fields"])
		same := true
		for k, v := range fields {
			same = same && value.Equal(expected[k], v)
		}
		if same {
			return value.Map{"already_satisfied": true}, nil
		}
		return p.API.Call(ctx, "PATCH", root+"/pulls/"+n, fields)
	case "reply-inline", "reply-comment":
		if request["existing_reply"] != nil {
			return value.Map{"already_satisfied": true}, nil
		}
		route := root + "/issues/" + n + "/comments"
		if request["kind"] == "reply-inline" {
			route = root + "/pulls/" + n + "/comments/" + strconv.Itoa(value.Int(request["parent"])) + "/replies"
		}
		return p.API.Call(ctx, "POST", route, value.Map{"body": request["body"]})
	case "resolve-thread":
		if value.Obj(expected["thread"])["resolved"] == true {
			return value.Map{"already_satisfied": true}, nil
		}
		return p.API.Call(ctx, "POST", "graphql", value.Map{"query": `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{id isResolved}}}`, "variables": value.Map{"id": request["thread"]}})
	case "request-review":
		missing := value.Obj(value.Obj(expected["review_request_timeline"])["dispatch"])
		if missing == nil {
			missing = reviewRequestSubset(request, value.Obj(expected["requested"]))
		}
		if !hasReviewRecipients(missing) {
			return value.Map{"already_satisfied": true}, nil
		}
		return p.API.Call(ctx, "POST", root+"/pulls/"+n+"/requested_reviewers", missing)
	case "post-review":
		if request["existing_review"] != nil {
			return value.Map{"already_satisfied": true}, nil
		}
		comments := request["comments"]
		if comments == nil {
			comments = []any{}
		}
		return p.API.Call(ctx, "POST", root+"/pulls/"+n+"/reviews", value.Map{"commit_id": request["head"], "event": request["event"], "body": request["body"], "comments": comments})
	case "merge-pr":
		if proof := value.Obj(value.Obj(expected["merge"])["service"]); proof["queue"] != nil {
			return p.API.Call(ctx, "POST", "graphql", value.Map{"query": enqueue, "variables": value.Map{"input": value.Map{"pullRequestId": proof["node"], "expectedHeadOid": request["head"], "clientMutationId": operation["operation_id"], "jump": false}}})
		}
		return p.API.Call(ctx, "PUT", root+"/pulls/"+n+"/merge", value.Map{"sha": request["head"], "merge_method": request["method"]})
	default:
		return nil, errors.New("unsupported publication send")
	}
}
func (p GitHubPublisher) Observe(ctx context.Context, operation value.Map) (any, error) {
	record := value.Obj(operation["request"])
	request, expected := value.Obj(record["approved"]), value.Obj(record["expected"])
	root, n, e := endpoint(value.String(request["pr"]))
	if e != nil {
		return nil, e
	}
	switch request["kind"] {
	case "create-draft-pr":
		return p.observeCreatedDraft(ctx, operation, request, expected)
	case "edit-pr":
		// Effect reconciliation remains possible after closure/deletion. A
		// separate live Check controls readiness; a receipt grants no permission.
		raw, e := p.API.Call(ctx, "GET", root+"/pulls/"+n, nil)
		if e != nil {
			return nil, e
		}
		m := value.Obj(raw)
		body := m["body"]
		if body == nil {
			body = ""
		}
		meta := value.Map{"url": value.String(request["pr"]), "title": m["title"], "body": body}
		if !strings.EqualFold(value.String(m["html_url"]), value.String(request["pr"])) || !value.Equal(meta, projection(value.Merge(expected, value.Obj(request["fields"])), "url", "title", "body")) {
			return nil, errors.New("PR edit not verified")
		}
		return meta, nil
	case "reply-inline", "reply-comment":
		items, e := p.replies(ctx, request)
		if e != nil {
			return nil, e
		}
		original := request["existing_reply"]
		if operation["status"] == "verified" {
			original = value.Obj(operation["receipt"])["id"]
		}
		matches := []value.Map{}
		for _, raw := range items {
			m := value.Obj(raw)
			candidate := !contains(value.List(expected["reply_ids"]), m["id"])
			if original != nil {
				candidate = value.Equal(m["id"], original)
			}
			if candidate && m["body"] == request["body"] && matchesPublicationActor(request, value.Obj(m["user"])) {
				matches = append(matches, m)
			}
		}
		if len(matches) != 1 {
			return nil, errors.New("reply absent or ambiguous; do not resend")
		}
		return value.Map{"id": matches[0]["id"], "url": matches[0]["html_url"]}, nil
	case "resolve-thread":
		thread, e := p.thread(ctx, request, false)
		if e != nil || thread["resolved"] != true {
			return nil, errors.Join(e, errors.New("thread resolution not observed; do not resend"))
		}
		before := value.Obj(expected["thread"])
		actor := request["actor_id"]
		if before["resolved"] == true {
			actor = before["resolved_by"]
		}
		if request["publication_authority"] != nil && !value.Equal(thread["resolved_by"], actor) {
			return nil, errors.New("observed resolution belongs to a different actor; do not resend")
		}
		return thread, nil
	case "request-review":
		return p.observeReviewRequest(ctx, operation, request, expected)
	case "post-review":
		reviews, e := github.Pages(ctx, p.API, root+"/pulls/"+n+"/reviews", "")
		if e != nil {
			return nil, e
		}
		matches := []value.Map{}
		for _, raw := range reviews {
			m := value.Obj(raw)
			candidate := !contains(value.List(expected["review_ids"]), m["id"])
			if request["existing_review"] != nil {
				candidate = value.Equal(m["id"], request["existing_review"])
			}
			if operation["status"] == "verified" {
				candidate = positive(value.Obj(operation["receipt"])["id"]) && value.Equal(m["id"], value.Obj(operation["receipt"])["id"])
			}
			if id := value.Obj(operation["response"])["id"]; id != nil && !value.Equal(m["id"], id) {
				continue
			}
			if request["event"] == "APPROVE" {
				identity := value.Obj(expected["approval_identity"])
				if !positive(identity["actor_id"]) || !positive(identity["author_id"]) || value.Equal(identity["actor_id"], identity["author_id"]) || !value.Equal(value.Obj(m["user"])["id"], identity["actor_id"]) {
					continue
				}
			}
			if candidate && matchesReview(request, m) {
				matches = append(matches, m)
			}
		}
		if len(matches) != 1 || !positive(matches[0]["id"]) {
			return nil, errors.New("submitted review absent or ambiguous; do not resend")
		}
		comments, e := p.observeComments(ctx, request, matches[0])
		if e != nil {
			return nil, e
		}
		receipt := value.Map{"id": matches[0]["id"], "url": matches[0]["html_url"], "head": request["head"], "comments": comments}
		if operation["status"] == "verified" && !value.Equal(receipt, operation["receipt"]) {
			return nil, errors.New("published review or inline identities changed")
		}
		return receipt, nil
	case "merge-pr":
		if value.Obj(value.Obj(expected["merge"])["service"])["queue"] != nil {
			return p.queueReceipt(ctx, operation)
		}
		return p.mergedEffect(ctx, request, expected)
	default:
		return nil, errors.New("unsupported publication observation")
	}
}

func matchesReview(request, review value.Map) bool {
	state := map[string]string{"COMMENT": "COMMENTED", "APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED"}[value.String(request["event"])]
	return positive(review["id"]) && review["commit_id"] == request["head"] && review["state"] == state &&
		review["body"] == request["body"] && matchesPublicationActor(request, value.Obj(review["user"]))
}

var hunk = regexp.MustCompile(`^@@ -([0-9]+)(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)
var errDifferentReviewComments = errors.New("published comments differ from the reviewed payload")

// ValidateComments verifies changed lines using the same read-only checks as review preparation.
func (p GitHubPublisher) ValidateComments(ctx context.Context, request value.Map) error {
	comments := value.List(request["comments"])
	if _, ok := request["comments"]; ok && comments == nil {
		return errors.New("review comments must be a list")
	}
	if len(comments) == 0 {
		return nil
	}
	root, n, e := endpoint(value.String(request["pr"]))
	if e != nil {
		return e
	}
	files, e := github.Pages(ctx, p.API, root+"/pulls/"+n+"/files", "")
	if e != nil {
		return e
	}
	lines := map[string]map[int]bool{}
	for _, raw := range files {
		file := value.Obj(raw)
		old, new := 0, 0
		active := false
		for _, line := range strings.Split(value.String(file["patch"]), "\n") {
			if m := hunk.FindStringSubmatch(line); m != nil {
				old, _ = strconv.Atoi(m[1])
				new, _ = strconv.Atoi(m[2])
				active = true
				continue
			}
			if !active || len(line) == 0 {
				continue
			}
			side, num := "", 0
			switch line[0] {
			case '+':
				side, num = "RIGHT", new
				new++
			case '-':
				side, num = "LEFT", old
				old++
			case ' ':
				old++
				new++
			}
			if side != "" {
				key := value.String(file["filename"]) + "\x00" + side
				if lines[key] == nil {
					lines[key] = map[int]bool{}
				}
				lines[key][num] = true
			}
		}
	}
	for _, raw := range comments {
		m := value.Obj(raw)
		if len(m) != 4 || !value.Text(m["body"]) || !positive(m["line"]) || !lines[value.String(m["path"])+"\x00"+value.String(m["side"])][value.Int(m["line"])] {
			return errors.New("review comment must identify a changed line at the exact head")
		}
	}
	return nil
}
func (p GitHubPublisher) observeComments(ctx context.Context, request, review value.Map) ([]any, error) {
	root, n, e := endpoint(value.String(request["pr"]))
	if e != nil {
		return nil, e
	}
	comments, e := github.Pages(ctx, p.API, root+"/pulls/"+n+"/reviews/"+strconv.Itoa(value.Int(review["id"]))+"/comments", "")
	if e != nil {
		return nil, e
	}
	expected := value.List(request["comments"])
	if len(comments) != len(expected) {
		return nil, errDifferentReviewComments
	}
	result := []any{}
	observed := []string{}
	wanted := []string{}
	for _, raw := range expected {
		wanted = append(wanted, value.MustDigest(projection(value.Obj(raw), "path", "line", "side", "body")))
	}
	for _, raw := range comments {
		listed := value.Obj(raw)
		if !positive(listed["id"]) {
			return nil, errors.New("review comment id missing")
		}
		raw, e := p.API.Call(ctx, "GET", root+"/pulls/comments/"+strconv.Itoa(value.Int(listed["id"])), nil)
		if e != nil {
			return nil, e
		}
		comment := value.Obj(raw)
		u, _ := url.Parse(value.String(request["pr"]))
		apiURL := "https://" + u.Host + "/api/v3/" + root + "/pulls/" + n
		if u.Host == "github.com" {
			apiURL = "https://api.github.com/" + root + "/pulls/" + n
		}
		if !value.Equal(comment["id"], listed["id"]) || !value.Equal(comment["pull_request_review_id"], review["id"]) || !strings.EqualFold(value.String(comment["pull_request_url"]), apiURL) || !matchesPublicationActor(request, value.Obj(comment["user"])) || comment["original_commit_id"] != request["head"] || comment["in_reply_to_id"] != nil || comment["start_line"] != nil || comment["original_start_line"] != nil {
			return nil, errors.New("published comment identity differs from prepared review")
		}
		for _, k := range []string{"path", "body", "line", "side", "original_line", "commit_id", "original_commit_id", "pull_request_review_id", "pull_request_url", "in_reply_to_id", "start_line", "original_start_line"} {
			if k == "pull_request_url" && strings.EqualFold(value.String(listed[k]), value.String(comment[k])) {
				continue
			}
			if listed[k] != nil && !value.Equal(listed[k], comment[k]) {
				return nil, errors.New("inconsistent published review evidence")
			}
		}
		line := comment["original_line"]
		if line == nil && comment["commit_id"] == request["head"] {
			line = comment["line"]
		}
		if !positive(line) || (comment["side"] != "LEFT" && comment["side"] != "RIGHT") {
			return nil, errors.New("original changed-line location unavailable")
		}
		item := value.Map{"id": comment["id"], "path": comment["path"], "line": line, "side": comment["side"], "body": comment["body"]}
		result = append(result, item)
		observed = append(observed, value.MustDigest(projection(item, "path", "line", "side", "body")))
	}
	sort.Strings(observed)
	sort.Strings(wanted)
	if !value.Equal(observed, wanted) {
		return nil, errDifferentReviewComments
	}
	return result, nil
}
