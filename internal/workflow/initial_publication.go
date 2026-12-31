package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// initialPublication extends the existing journal. The original admission owns
// exact payload and task identity; observations/results never grant authority.
type initialPublication struct {
	runtime                                          *Runtime
	request                                          Request
	original                                         plugin.Input
	plan                                             gitstate.CommitPlan
	journal                                          publication.Journal
	path, target, remote, branch, intended, base, pr string
	reconcileCreate                                  bool
	consume                                          map[string]func(context.Context) error
}

type initialMovementError struct{ reason string }

func (e *initialMovementError) Error() string { return e.reason }

func initialTarget(repository, id string) string { return "initial:" + repository + ":" + id }

// Accepted integration changes the current gate evidence. Discard only cached
// preparation closures so the original scope/answers are checked against it anew.
func (p *initialPublication) refreshIntended(ctx context.Context) error {
	head, err := gitstate.Resolve(ctx, p.runtime.Directory, "HEAD", "commit")
	if err != nil {
		return err
	}
	if head != p.intended {
		p.consume = map[string]func(context.Context) error{}
		p.intended = head
	}
	return nil
}
func (p *initialPublication) fault(phase string) error {
	if p.runtime.initialPublicationFault != nil {
		return p.runtime.initialPublicationFault(phase)
	}
	return nil
}
func (p *initialPublication) remoteHead(ctx context.Context) (string, error) {
	raw, err := tasks.ControllerGit(ctx, p.runtime.Directory, "", nil, "ls-remote", "--heads", p.remote, "refs/heads/"+p.branch)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", nil
	}
	fields := strings.Split(text, "\t")
	if len(fields) != 2 || fields[1] != "refs/heads/"+p.branch || len(fields[0]) != 40 || strings.Trim(fields[0], "0123456789abcdef") != "" {
		return "", errors.New("remote ref observation incomplete")
	}
	return fields[0], nil
}
func (p *initialPublication) observe(ctx context.Context, allowAbsent bool) (github.LifecyclePin, error) {
	var pin github.LifecyclePin
	if p.runtime.Engine == nil {
		return pin, errors.New("initial publication control unavailable")
	}
	head, err := p.remoteHead(ctx)
	if err != nil {
		return pin, err
	}
	known, err := plugin.ObserveInitialPublicationBranch(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, p.runtime.Repository, p.branch, head)
	if err != nil {
		return pin, err
	}
	if head == "" && (!allowAbsent || known) {
		return pin, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, &github.LifecycleError{Code: "branch_deleted", Recovery: "original observed branch cannot be recreated"})
	}
	if p.pr != "" {
		pin, err = github.ObserveLifecycle(ctx, p.runtime.API, p.runtime.Repository, p.pr)
		repo := strings.SplitN(p.runtime.Repository, "/", 2)[1]
		if err == nil && (!pin.Pull.Draft || pin.Pull.HeadRef != p.branch || pin.Pull.BaseRef != p.original.Development.InitialPublication.Base || !strings.EqualFold(pin.Pull.HeadRepository, repo) || pin.Pull.Head != head) {
			return pin, errors.New("original draft lifecycle or branch identity changed")
		}
		if err == nil {
			err = github.RequireWriteAccess(ctx, p.runtime.API, pin.Pull)
		}
	} else {
		pin, err = github.ObserveInitialLifecycle(ctx, p.runtime.API, p.runtime.Repository, p.branch, p.original.Development.InitialPublication.Base, head)
	}

	if err != nil {
		return pin, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, err)
	}
	fresh, err := p.remoteHead(ctx)
	if err == nil && fresh != "" {
		_, err = plugin.ObserveInitialPublicationBranch(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, p.runtime.Repository, p.branch, fresh)
	}
	if err == nil && head != "" && fresh == "" {
		return pin, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, &github.LifecycleError{Code: "branch_deleted", Recovery: "original observed branch cannot be recreated"})
	}
	if err != nil || fresh != head {
		return pin, errors.Join(err, errors.New("source ref moved during initial observation"))
	}
	return pin, nil
}
func (p *initialPublication) authority(ctx context.Context, operation value.Map) error {
	r := p.runtime
	original, err := plugin.RetainedDevelopmentAuthority(ctx, r.Locations, p.request.ID)
	if err != nil {
		return err
	}
	if original.Development == nil || original.Development.InitialPublication == nil || !value.Equal(original.Development, p.original.Development) || original.SelectedDevelopment.Digest != p.original.SelectedDevelopment.Digest || original.Request != p.request.Invocation.Instructions || !value.Equal(original.SelectedPolicies, p.request.DecisionPolicies) {
		return errors.New("original initial publication authority changed or unavailable")
	}
	if err = original.Development.InitialPublication.Validate(); err != nil {
		return err
	}
	if p.request.Inputs["analysis_only"] == true || !original.Development.LinkPR {
		return errors.New("original request denies initial publication")
	}
	if r.Engine == nil || r.Engine.Lifecycle == nil || r.Engine.DevelopmentGate == nil {
		return errors.New("current development prerequisite gate required")
	}
	if err = plugin.CheckInitialPublicationStop(ctx, r.Engine.Lifecycle, p.request.ID, original.Development.InitialPublication); err != nil {
		return err
	}

	if err = r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		if m["state"] == "canceled" {
			return errors.New("whole-workflow stop prevents initial publication")
		}
		return nil
	}); err != nil {
		return err
	}
	if err = r.Engine.DevelopmentGate(ctx, p.request); err != nil {
		return err
	}
	if _, err = r.verifyInitialImplementationContext(ctx, p.request, p.plan); err != nil {
		return err
	}
	if err = r.verifyCommitAssessment(ctx, p.plan); err != nil {
		return err
	}
	if err = gitstate.VerifyPreparedCommit(ctx, r.Directory, p.plan); err != nil {
		return err
	}
	rules, governing, err := r.commitSettings()
	if err != nil {
		return err
	}
	if governing != p.plan.Governing || !value.Equal(rules, p.plan.Rules) {
		return errors.New("initial publication commit policy changed; needs-refresh")
	}
	record := value.Obj(operation["request"])
	approved := value.Obj(record["approved"])
	expected := value.Obj(record["expected"])
	if record["target"] != p.target || approved["request"] != p.request.ID || approved["plan"] != p.plan.ID || approved["publication"] != value.MustDigest(original.Development.InitialPublication) {
		return errors.New("initial operation lost original request/commit/payload attribution")
	}
	kind := value.String(record["kind"])
	// Recheck the original publication against both ends of its own series.
	// The current checkout may already include another upstream target.
	seriesBase := value.String(expected["base_head"])
	commit := value.String(approved["commit"])
	if _, err = gitstate.ValidateCommitSeries(ctx, r.Directory, seriesBase, commit, rules); err != nil {
		return err
	}

	if err = r.CheckWorkspace(ctx, "publication"); err != nil {
		return err
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || head != p.intended {
		return errors.Join(err, errors.New("intended local first-code head changed"))
	}
	for _, ancestor := range []string{p.plan.After.Head, p.plan.Base, commit} {
		if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", ancestor, head); err != nil {
			return errors.New("initial publication lost verified first-code ancestry")
		}
	}
	boundary := "push"
	if kind == "initial-draft" {
		boundary = "publication"
	}
	if consume := p.consume[value.String(operation["operation_id"])]; consume != nil {
		return consume(ctx)
	}
	before := value.String(expected["head"])
	if kind == "initial-draft" || before == "" {
		before = seriesBase
	}
	changes, err := gitstate.IntegrationCommitChanges(ctx, r.Directory, before, commit)
	if err != nil {
		return err
	}
	effects := []policies.Change{}
	proposed := map[string]string{}
	for _, c := range changes {
		change, _ := integrationPolicyChange(c)
		effects = append(effects, change)
		if c.AfterHash != "" {
			data, e := r.Workspace.IntegrationContent(ctx, c.After)
			if e != nil {
				return e
			}
			proposed[c.Path] = string(data)
		}
	}
	candidate := p.integrationRequest()
	candidate.Inputs = value.Merge(candidate.Inputs, value.Map{"initial_publication": value.Map{"request_hash": operation["request_hash"], "commit": commit, "plan": p.plan.ID}})
	candidate = r.bindActionGate(candidate, ctx)
	consume, err := r.prepareIntegrationAction(ctx, candidate, policies.Action{Boundary: boundary, Changes: effects, Evidence: value.MustDigest(candidate.Inputs["initial_publication"])}, proposed)
	if err != nil {
		return err
	}
	p.consume[value.String(operation["operation_id"])] = consume
	return nil
}
func initialRecord(operation value.Map) (string, value.Map, value.Map, error) {
	record := value.Obj(operation["request"])
	a, e := value.Obj(record["approved"]), value.Obj(record["expected"])
	kind := value.String(record["kind"])
	if (kind != "initial-push" && kind != "initial-draft") || a == nil || e == nil || !value.Equal(a["version"], 1) || !value.Text(a["request"]) || !value.Text(a["plan"]) || !value.Text(a["publication"]) || !value.Text(a["commit"]) {
		return "", nil, nil, errors.New("unknown or partial initial publication operation")
	}
	if len(a) != 5 || len(e) != 8 {
		return "", nil, nil, errors.New("initial publication fields changed")
	}
	validOID := func(raw any) bool {
		s, ok := raw.(string)
		return ok && len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
	}
	if !validOID(a["commit"]) || !validOID(e["base_head"]) || !value.Text(e["base"]) || !value.Text(e["branch"]) || !value.Text(e["repository"]) || !value.Text(e["remote"]) || value.List(e["pull_ids"]) == nil {
		return "", nil, nil, errors.New("initial publication proof incomplete")
	}
	if e["head"] != "" && !validOID(e["head"]) {
		return "", nil, nil, errors.New("initial expected remote revision invalid")
	}
	if kind == "initial-draft" && !positivePublication(e["actor"]) || kind == "initial-push" && !value.Equal(e["actor"], 0) {
		return "", nil, nil, errors.New("initial actor proof invalid")
	}
	seen := map[int]bool{}
	for _, id := range value.List(e["pull_ids"]) {
		if !positivePublication(id) || seen[value.Int(id)] {
			return "", nil, nil, errors.New("initial inventory proof invalid")
		}
		seen[value.Int(id)] = true
	}

	return kind, a, e, nil
}
func (p *initialPublication) Check(ctx context.Context, operation value.Map, after bool) error {
	kind, a, e, err := initialRecord(operation)
	if err != nil {
		return err
	}
	if err = p.authority(ctx, operation); err != nil {
		return err
	}
	pin, err := p.observe(ctx, kind == "initial-push" && e["head"] == "" && !after)
	if err != nil {
		return err
	}
	if e["branch"] != p.branch || e["repository"] != p.runtime.Repository || e["base"] != pin.Pull.BaseRef || e["remote"] != p.remote {
		return errors.New("initial publication source/base identity changed")
	}
	base := e["base_head"]
	if after {
		base = p.base
	}
	if base != pin.Pull.BaseTip {
		return &initialMovementError{"initial target moved; reconcile through integration"}
	}
	wanted := e["head"]
	if after || kind == "initial-draft" {
		wanted = p.intended
	}
	if pin.Pull.Head != wanted {
		return &initialMovementError{"initial publication head moved; reconcile through integration"}
	}
	if kind == "initial-push" && !after && a["commit"] != p.intended {
		return errors.New("prepared push no longer matches intended head")
	}
	if kind == "initial-push" && !after && e["head"] == "" {
		pulls, err := p.pulls(ctx)
		if err != nil {
			return err
		}
		if len(pulls) != 0 {
			return errors.New("existing initial-branch PR prohibits branch recreation or foreign adoption")
		}
	}

	if kind == "initial-draft" {
		actor, err := github.CurrentAccount(ctx, p.runtime.API)
		if err != nil || !value.Equal(actor, e["actor"]) {
			return errors.Join(err, errors.New("initial creation actor changed"))
		}
		if !after {
			pulls, err := p.pulls(ctx)
			if err != nil {
				return err
			}
			if !value.Equal(pullIDs(pulls), e["pull_ids"]) {
				return errors.New("PR inventory changed before initial create; no foreign adoption")
			}
		}
	}
	return nil
}
func (p *initialPublication) pulls(ctx context.Context) ([]any, error) {
	repo := strings.SplitN(p.runtime.Repository, "/", 2)[1]
	return github.Pages(ctx, p.runtime.API, "repos/"+repo+"/pulls?state=all&head="+url.QueryEscape(strings.Split(repo, "/")[0]+":"+p.branch), "")
}
func pullIDs(pulls []any) []any {
	ids := []any{}
	for _, raw := range pulls {
		ids = append(ids, value.Obj(raw)["id"])
	}
	return ids
}
func (p *initialPublication) retain(operation value.Map, result any) error {
	return p.journal.RetainNativeResult(p.path, operation, result)
}
func (p *initialPublication) Send(ctx context.Context, operation value.Map) (any, error) {
	kind, a, e, err := initialRecord(operation)
	if err != nil {
		return nil, err
	}
	if err = p.Check(ctx, operation, false); err != nil {
		return nil, err
	}
	if err = p.fault("before-send"); err != nil {
		return nil, err
	}
	var result any
	if kind == "initial-push" {
		if e["head"] == "" {
			result, err = tasks.ControllerCreateBranch(ctx, p.runtime.Directory, p.remote, value.String(a["commit"]), "refs/heads/"+p.branch)
		} else {
			result, err = tasks.ControllerPush(ctx, p.runtime.Directory, p.remote, value.String(a["commit"]), "refs/heads/"+p.branch, value.String(e["head"]))
		}
	} else {
		body := value.Map{"title": p.original.Development.InitialPublication.Title, "body": p.original.Development.InitialPublication.Body, "head": p.branch, "base": e["base"], "draft": true}
		route := "repos/" + strings.SplitN(p.runtime.Repository, "/", 2)[1] + "/pulls"
		if native, ok := p.runtime.API.(publication.NativeCall); ok {
			result, err = native.CallRecorded(ctx, "POST", route, body, func(receipt value.Map) error { return p.retain(operation, receipt) })
			// The immutable native envelope, rather than the transport's decoded view,
			// becomes the journal response. It independently binds argv and raw output.
			if err != nil {
				return nil, err
			}
			return nil, p.fault("after-native-result")
		}
		result, err = p.runtime.API.Call(ctx, "POST", route, body)
	}
	if result != nil {
		if saveErr := p.retain(operation, result); saveErr != nil {
			return nil, errors.Join(err, saveErr)
		}
	}
	if fault := p.fault("after-native-result"); fault != nil {
		return nil, errors.Join(err, fault)
	}
	return result, err
}
func originalCreateResult(operation value.Map) (value.Map, error) {
	response := value.Obj(operation["response"])
	if response == nil {
		return nil, errors.New("initial create has no original native response; matching PRs cannot prove attribution; do not resend")
	}
	if _, native := response["native_api_version"]; native {
		if !value.Equal(response["native_api_version"], 1) || response["state"] != "terminal" || !value.Equal(response["exit_code"], 0) || response["executable"] != "gh" {
			return nil, errors.New("initial create native result incomplete or unsupported")
		}
		response = value.Obj(response["result"])
	}
	if response == nil || !positivePublication(response["id"]) || !positivePublication(response["number"]) {
		return nil, errors.New("original create result identity unavailable")
	}
	return response, nil
}
func positivePublication(v any) bool { n := value.Int(v); return n > 0 && value.Equal(v, n) }
func (p *initialPublication) Observe(ctx context.Context, operation value.Map) (any, error) {
	kind, a, e, err := initialRecord(operation)
	if err != nil {
		return nil, err
	}
	if err = p.authority(ctx, operation); err != nil {
		return nil, err
	}
	if kind == "initial-push" {
		originalSuccess := tasks.ControllerPushApplied(value.Obj(operation["response"]), p.runtime.Directory, p.remote, value.String(a["commit"]), "refs/heads/"+p.branch, value.String(e["head"]))
		allowAbsent := e["head"] == "" && operation["receipt"] == nil && !originalSuccess
		pin, err := p.observe(ctx, allowAbsent)
		if err != nil {
			return nil, err
		}
		if pin.Pull.Head == "" {
			return nil, errors.New("original branch creation remains unobserved; no proof of no effect and no resend")
		}
		if pin.Pull.Head != a["commit"] {
			if tasks.ControllerPushRejected(value.Obj(operation["response"]), p.runtime.Directory, p.remote, value.String(a["commit"]), "refs/heads/"+p.branch, value.String(e["head"])) && e["head"] != "" && pin.Pull.Head != e["head"] {
				if err = p.fetch(ctx, pin); err != nil {
					return nil, err
				}
				return nil, &publication.NoEffectError{Evidence: value.Map{"version": 1, "request": operation["request_hash"], "native": value.MustDigest(operation["response"]), "remote_head": pin.Pull.Head}}
			}
			if err = p.fetch(ctx, pin); err != nil {
				return nil, err
			}
			if _, err = tasks.Git(ctx, p.runtime.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", value.String(a["commit"]), pin.Pull.Head); err != nil && !tasks.ControllerPushApplied(value.Obj(operation["response"]), p.runtime.Directory, p.remote, value.String(a["commit"]), "refs/heads/"+p.branch, value.String(e["head"])) {
				return nil, errors.New("original push effect uncertain; no original native success or remote commit ancestry")
			}
		}
		return value.Map{"commit": a["commit"], "remote_head": pin.Pull.Head, "request": a["request"], "residual_race": "GitHub permission and Git ref transactions are separate finite observations"}, nil
	}
	response, pr, err := p.createIdentity(ctx, operation)
	if err != nil {
		return nil, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, err)
	}
	repo := strings.SplitN(p.runtime.Repository, "/", 2)[1]
	raw, err := p.runtime.API.Call(ctx, "GET", "repos/"+repo+"/pulls/"+strconv.Itoa(value.Int(response["number"])), nil)
	if err != nil {
		return nil, err
	}
	current := value.Obj(raw)
	if !value.Equal(current["id"], response["id"]) || !value.Equal(value.Obj(current["user"])["id"], e["actor"]) {
		return nil, errors.New("original PR identity changed")
	}
	if _, err = github.ObservePullMetadata(p.runtime.Repository, pr, current); err != nil {
		return nil, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, err)
	}
	if current["title"] != response["title"] || !initialBodyMatches(current, p.original.Development.InitialPublication.Body) {
		return nil, errors.New("original PR payload changed")
	}
	pin, err := github.ObserveLifecycle(ctx, p.runtime.API, p.runtime.Repository, pr)
	if err != nil {
		return nil, plugin.InitialPublicationStop(ctx, p.runtime.Engine.Lifecycle, p.request.ID, p.original.Development.InitialPublication, err)
	}
	if err = github.RequireWriteAccess(ctx, p.runtime.API, pin.Pull); err != nil {
		return nil, err
	}
	if !pin.Pull.Draft || (!p.reconcileCreate && pin.Pull.Head != p.intended) || pin.Pull.HeadRef != p.branch || !strings.EqualFold(pin.Pull.HeadRepository, repo) || pin.Pull.BaseRef != e["base"] || pin.Pull.BaseTip != p.base {
		return nil, errors.New("initial publication requires exact open draft source/base and intended first-code head")
	}
	return value.Map{"pr": pr, "id": response["id"], "request": a["request"], "created_head": value.Obj(response["head"])["sha"], "head": pin.Pull.Head, "base": pin.Pull.BaseTip, "draft": true, "residual_race": "GitHub create has no atomic head/base guard or idempotency key; native result attribution and current readback are separate"}, nil
}

// GitHub's required pull-request body response is a nullable string. Only an
// explicitly requested empty body permits null; missing or other types do not.
// Raw native output and the exact string request remain unchanged evidence.
func initialBodyMatches(raw value.Map, wanted string) bool {
	body, present := raw["body"]
	if !present {
		return false
	}
	if text, ok := body.(string); ok {
		return text == wanted
	}
	return wanted == "" && body == nil
}
func (p *initialPublication) createIdentity(ctx context.Context, operation value.Map) (value.Map, string, error) {
	kind, a, e, err := initialRecord(operation)
	if err != nil || kind != "initial-draft" {
		return nil, "", errors.New("original initial draft operation required")
	}
	response, err := originalCreateResult(operation)
	if err != nil {
		return nil, "", err
	}
	if native := value.Obj(operation["response"]); native["native_api_version"] != nil {
		body := value.Map{"title": p.original.Development.InitialPublication.Title, "body": p.original.Development.InitialPublication.Body, "head": p.branch, "base": e["base"], "draft": true}
		route := "repos/" + strings.SplitN(p.runtime.Repository, "/", 2)[1] + "/pulls"
		if _, err = github.ValidateRecordedCall(native, strings.Split(p.runtime.Repository, "/")[0], p.runtime.Directory, "POST", route, body); err != nil {
			return nil, "", err
		}
	}

	repo := strings.SplitN(p.runtime.Repository, "/", 2)[1]
	pr := "https://" + p.runtime.Repository + "/pull/" + strconv.Itoa(value.Int(response["number"]))
	if !strings.EqualFold(value.String(response["html_url"]), pr) || !value.Equal(value.Obj(response["user"])["id"], e["actor"]) {
		return nil, "", errors.New("original create subject or actor differs")
	}
	for _, id := range value.List(e["pull_ids"]) {
		if value.Equal(id, response["id"]) {
			return nil, "", errors.New("original result is a preexisting foreign PR")
		}
	}
	if _, err := github.ObservePullMetadata(p.runtime.Repository, pr, response); err != nil {
		return nil, "", err
	}
	if !initialBodyMatches(response, p.original.Development.InitialPublication.Body) {
		return nil, "", errors.New("original create response body differs")
	}
	wanted := value.Map{"url": pr, "actor": e["actor"], "title": p.original.Development.InitialPublication.Title, "branch": p.branch, "source": repo, "base": e["base"], "repository": repo}
	observed := value.Map{"url": response["html_url"], "actor": value.Obj(response["user"])["id"], "title": response["title"], "head": value.Obj(response["head"])["sha"], "branch": value.Obj(response["head"])["ref"], "source": value.Obj(value.Obj(response["head"])["repo"])["full_name"], "base": value.Obj(response["base"])["ref"], "repository": value.Obj(value.Obj(response["base"])["repo"])["full_name"]}
	for key, want := range wanted {
		if (key == "url" || key == "source" || key == "repository") && strings.EqualFold(value.String(observed[key]), value.String(want)) {
			continue
		}
		if !value.Equal(observed[key], want) {
			return nil, "", fmt.Errorf("original create response %s differs: got %v wanted %v", key, observed[key], want)
		}
	}
	// POST names the branch, so its original response may observe a later
	// source commit. Attribute the PR independently, but retain that observed
	// history: only a real commit reachable from the freshly fetched source
	// can proceed to gated integration. The final postcheck still requires the
	// integrated intended head, and never treats this observation as approval.
	createdHead := value.String(observed["head"])
	if len(createdHead) != 40 || strings.Trim(createdHead, "0123456789abcdef") != "" {
		return nil, "", errors.New("original create response head invalid")
	}
	if createdHead != a["commit"] {
		current, err := p.remoteHead(ctx)
		if err != nil {
			return nil, "", err
		}
		if current == "" {
			return nil, "", &github.LifecycleError{Code: "branch_deleted", Recovery: "original observed branch cannot be recreated"}
		}
		if err = p.fetch(ctx, github.LifecyclePin{Pull: github.Pull{Head: current}}); err != nil {
			return nil, "", err
		}
		commit, err := gitstate.Resolve(ctx, p.runtime.Directory, createdHead, "commit")
		if err != nil || commit != createdHead {
			return nil, "", errors.New("original create response head is not an available source commit")
		}
		if _, err = tasks.Git(ctx, p.runtime.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", createdHead, current); err != nil {
			return nil, "", errors.New("original create response head is outside current source history")
		}
	}
	return response, pr, nil
}

func (p *initialPublication) fetch(ctx context.Context, pin github.LifecyclePin) error {
	ref := "refs/dk-workflows/integration-fetch/" + value.Hash([]byte(p.runtime.PR)) + "/" + pin.Pull.Head
	if pin.Pull.Head != "" {
		if _, err := tasks.Git(ctx, p.runtime.Directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", p.remote, "refs/heads/"+p.branch+":"+ref); err != nil {
			return err
		}
		actual, err := gitstate.Resolve(ctx, p.runtime.Directory, ref, "commit")
		if err != nil || actual != pin.Pull.Head {
			return errors.New("initial remote moved during fetch")
		}
	}
	return nil
}

// PublishInitialDraft is reachable only through original opt-in development
// authority after accepted commit preparation. It completes initial publication
// alone; callers retain the separate full-iteration/readiness obligation.
func (r *Runtime) PublishInitialDraft(ctx context.Context, request Request, plan gitstate.CommitPlan) (value.Map, error) {
	original, err := plugin.RetainedDevelopmentAuthority(ctx, r.Locations, request.ID)
	if err != nil {
		return nil, err
	}
	if original.Development == nil || original.Development.InitialPublication == nil {
		return nil, errors.New("original request has no initial publication authority")
	}
	if err = original.Development.InitialPublication.Validate(); err != nil {
		return nil, err
	}
	if r.Workspace == nil || plan.ID == "" || plan.Task != request.ID+"/commit-preparation" || len(plan.Commits) == 0 || plan.PublishedHead != "" {
		return nil, errors.New("initial publication needs original verified first-code commit plan")
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return nil, err
	}
	info, err := r.Workspace.Recover(ctx, true)
	if err != nil {
		return nil, err
	}
	if info.Directory != r.Directory {
		return nil, errors.New("initial publication workspace identity changed")
	}
	remote := "https://" + r.Repository + ".git"
	if _, err = github.RemoteIdentity(remote); err != nil {
		return nil, err
	}
	p := &initialPublication{runtime: r, request: request, original: original, plan: plan, journal: journal, target: initialTarget(r.Repository, request.ID), remote: remote, branch: strings.TrimPrefix(info.Branch, "refs/heads/"), intended: plan.After.Head, consume: map[string]func(context.Context) error{}}
	err = p.refreshIntended(ctx)
	if err != nil {
		return nil, err
	}
	if err = p.fault("before-prepare"); err != nil {
		return nil, err
	}
	previous := r.initialLifecycle
	r.initialLifecycle = func(ctx context.Context) (github.LifecyclePin, error) { return p.observe(ctx, false) }
	defer func() { r.initialLifecycle = previous }()
	operations, err := journal.Operations(p.target)
	if err != nil {
		return nil, err
	}
	var draft value.Map
	owned := false
	knownBranch := false
	for _, op := range operations {
		if value.Obj(op["request"])["kind"] == "initial-push" && op["status"] != "prepared" && op["status"] != "not_applied" {
			response, e := journal.Response(value.String(op["operation"]))
			if e != nil {
				return nil, e
			}
			approved := value.Obj(value.Obj(op["request"])["approved"])
			expected := value.Obj(value.Obj(op["request"])["expected"])
			if op["receipt"] != nil || expected["head"] != "" || tasks.ControllerPushApplied(value.Obj(response), r.Directory, remote, value.String(approved["commit"]), "refs/heads/"+p.branch, value.String(expected["head"])) {
				knownBranch = true
			}
		}

		if value.Obj(op["request"])["kind"] == "initial-draft" {
			if op["status"] == "not_applied" {
				continue
			}
			if draft != nil {
				return nil, errors.New("multiple active initial draft intents; reconcile originals")
			}
			draft = op
			if draft["status"] != "prepared" {
				response, e := journal.Response(value.String(draft["operation"]))
				if e != nil {
					return nil, e
				}
				draft["response"] = response
				_, pr, e := p.createIdentity(ctx, draft)
				if e != nil {
					return nil, plugin.InitialPublicationStop(ctx, r.Engine.Lifecycle, request.ID, original.Development.InitialPublication, e)
				}
				p.pr = pr
			}
		}
	}
	initialPin, err := p.observe(ctx, !knownBranch && p.pr == "")
	if err != nil {
		return nil, err
	}
	p.base = initialPin.Pull.BaseTip
	for _, op := range operations {
		kind, _, _, e := initialRecord(op)
		if e != nil {
			return nil, e
		}
		if kind == "initial-draft" {
			continue
		}
		if op["status"] == "prepared" {
			continue
		}
		p.path = value.String(op["operation"])
		// A native result gap is reconciled before creating any new intent. Exact
		// reachability can prove a push, but never creates attribution for a PR.
		result, e := journal.Execute(ctx, p.path, p, true)
		if e != nil {
			var movement *initialMovementError
			retained, readErr := journal.Load(p.path)
			if !errors.As(e, &movement) || readErr != nil || retained["status"] != "verified" {
				return nil, e
			}
			owned = true
		} else if result["status"] == "verified" {
			owned = true
		}
	}
	pin, err := p.observe(ctx, !owned && draft == nil)
	if err != nil {
		return nil, err
	}
	if !owned && pin.Pull.Head != "" {
		return nil, errors.New("foreign initial branch collision; no adoption or overwrite")
	}
	if owned && draft != nil && draft["status"] == "pending" {
		// Attribute the original create before preparing a required merge push.
		// A moved current head cannot erase its native effect. The ordinary
		// postcheck still blocks completion until integration is published.
		p.path = value.String(draft["operation"])
		p.base = pin.Pull.BaseTip
		p.reconcileCreate = true
		_, reconcileErr := journal.Execute(ctx, p.path, p, true)
		p.reconcileCreate = false
		retained, readErr := journal.Load(p.path)
		if reconcileErr != nil {
			var movement *initialMovementError
			if !errors.As(reconcileErr, &movement) || readErr != nil || retained["status"] != "verified" {
				return nil, reconcileErr
			}
		}
		if readErr != nil {
			return nil, readErr
		}
		retained["operation"] = p.path
		draft = retained
	}
	if owned {
		if _, err = r.ReconcileExternal(ctx, "editing", p.integrationRequest()); err != nil {
			return nil, err
		}
		err = p.refreshIntended(ctx)
		if err != nil {
			return nil, err
		}
		pin, err = p.observe(ctx, false)
		if err != nil {
			return nil, err
		}
	}
	if pin.Pull.BaseTip != plan.Base {
		// Supported compatible target movement uses the same actual planner/repair
		// and scoped apply/stage/commit gates, even before the PR exists.
		if pin.Pull.Head == "" {
			ref := "refs/dk-workflows/integration-fetch/" + value.Hash([]byte(r.PR)) + "/" + plan.After.Head
			if existing, e := gitstate.Resolve(ctx, r.Directory, ref, "commit"); e != nil {
				if _, e = tasks.ControllerGit(ctx, r.Directory, "", nil, "update-ref", ref, plan.After.Head, strings.Repeat("0", 40)); e != nil {
					return nil, e
				}
			} else if existing != plan.After.Head {
				return nil, errors.New("foreign initial integration pin")
			}
			pin.Pull.Head = plan.After.Head
			r.initialLifecycle = func(call context.Context) (github.LifecyclePin, error) {
				fresh, e := p.observe(call, true)
				if fresh.Pull.Head == "" {
					fresh.Pull.Head = plan.After.Head
				}
				return fresh, e
			}
		}
		if _, err = r.ReconcileExternal(ctx, "editing", p.integrationRequest()); err != nil {
			return nil, err
		}
		err = p.refreshIntended(ctx)
		if err != nil {
			return nil, err
		}
		pin, err = p.observe(ctx, !owned)
		if err != nil {
			return nil, err
		}
	}
	p.base = pin.Pull.BaseTip
	expected := value.Map{"head": pin.Pull.Head, "base": pin.Pull.BaseRef, "base_head": pin.Pull.BaseTip, "branch": p.branch, "repository": r.Repository, "remote": remote, "actor": 0, "pull_ids": []any{}}
	approved := value.Map{"version": 1, "request": request.ID, "plan": plan.ID, "publication": value.MustDigest(original.Development.InitialPublication), "commit": p.intended}
	if !owned || pin.Pull.Head != p.intended {
		op, err := journal.Prepare(ctx, "initial-push", p.target, expected, approved)
		if err != nil {
			return nil, err
		}
		p.path = value.String(op["operation"])
		if _, err = journal.Execute(ctx, p.path, p, false); err != nil {
			return nil, err
		}
	}
	if draft != nil && draft["status"] == "prepared" {
		record := value.Obj(draft["request"])
		if value.Obj(record["approved"])["commit"] != p.intended || value.Obj(record["expected"])["base_head"] != p.base {
			if err = journal.RetireUnsentInitialDraft(ctx, value.String(draft["operation"])); err != nil {
				return nil, err
			}
			draft = nil
		}
	}
	if draft == nil {
		actor, err := github.CurrentAccount(ctx, r.API)
		if err != nil {
			return nil, err
		}
		pulls, err := p.pulls(ctx)
		if err != nil {
			return nil, err
		}
		if len(pulls) != 0 {
			return nil, errors.New("existing PR on initial branch; do not adopt or create replacement")
		}
		expected["head"], expected["actor"], expected["pull_ids"] = p.intended, actor, pullIDs(pulls)
		draft, err = journal.Prepare(ctx, "initial-draft", p.target, expected, approved)
		if err != nil {
			return nil, err
		}
	}
	p.path = value.String(draft["operation"])
	if draft["status"] == "prepared" {
		if err := p.fault("before-draft-check"); err != nil {
			return nil, err
		}
	}
	result, err := journal.Execute(ctx, p.path, p, draft["status"] != "prepared")
	if err != nil {
		return nil, fmt.Errorf("initial draft publication requires reconciliation: %w", err)
	}
	return value.Merge(value.Obj(result["receipt"]), value.Map{"operation": p.path, "initial_publication_complete": true, "iteration_complete": false, "ready": false}), nil
}

var _ publication.Publisher = (*initialPublication)(nil)

// verifyInitialImplementationContext revalidates the actual original selection
// at publication/recovery boundaries. Original native/assignment evidence is
// immutable; current evidence neither replaces it nor authorizes semantic replay.
func (r *Runtime) verifyInitialImplementationContext(ctx context.Context, request Request, plan gitstate.CommitPlan) (value.Map, error) {
	if r.Effects == nil {
		return nil, errors.New("original implementation task store unavailable")
	}
	id := request.ID + "/implementation"
	var err error
	if serviceIssue(ctx) {
		id, err = r.acceptedIssueImplementation(ctx, request.ID, plan.Implementation, plan.Before)
		if err != nil {
			return nil, err
		}
	}

	if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, id, plan.Implementation); err != nil {
		return nil, err
	}
	manifest, err := r.Effects.Read()
	if err != nil {
		return nil, err
	}
	key := tasks.Key(r.Effects.Subject, id, "dk-workflows-go:leaf", nil)
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	if err = r.Effects.ValidateOriginal(key, value.Obj(entry["result"])); err != nil {
		return nil, err
	}
	saved, err := r.Effects.Saved(entry)
	if err != nil {
		return nil, err
	}
	terminal, err := restoredTerminal(saved, id)
	if err != nil || !terminal.Complete || !value.Equal(terminal.NativeEvidence, plan.Implementation) {
		return nil, errors.Join(err, errors.New("commit plan no longer names the original managed implementation result"))
	}
	capture := tasks.Capture{Key: key, Subject: r.Effects.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"]), Cacheable: true}
	assignment, err := r.Effects.CapturedAssignment(capture)
	if err != nil {
		return nil, err
	}
	inputs := value.Obj(value.Obj(assignment["request"])["inputs"])
	uses, err := decodeIntegrationUses(inputs[integrationEvidenceKey])
	if err != nil {
		return nil, err
	}
	if err = checkIntegrationProofs(ctx, r.Engine.Integrations, uses); err != nil {
		return nil, err
	}

	// Refresh the exact captured setup and decision query. Owned commits and
	// accepted external integration have their own current workspace proofs;
	// do not recapture their source tree as a new semantic implementation input.
	var implementation Request
	if err = policies.Decode(assignment["request"], &implementation); err != nil {
		return nil, err
	}
	if implementation.ID != id || implementation.Role != "implementation" {
		return nil, errors.New("original publication implementation assignment identity changed")
	}
	implementation.Validation, implementation.ValidationProfile = request.Validation, request.ValidationProfile
	implementation.DecisionPolicies = request.DecisionPolicies
	fresh, err := r.RefreshSetupContext(ctx, implementation)
	if err != nil {
		return nil, fmt.Errorf("original publication implementation setup needs-refresh: %w", err)
	}
	if !value.Equal(inputs["repository_setup"], fresh.Inputs["repository_setup"]) {
		return nil, errors.New("original publication implementation repository_setup changed; explicit reassessment required")
	}
	if consumed, selected := inputs["repository_decisions"]; selected {
		_, rows, err := r.Effects.SourceEditState(key)
		if err != nil {
			return nil, err
		}
		var original value.Map
		for _, row := range rows {
			envelope := value.Obj(row["envelope"])
			if envelope["fingerprint"] != capture.Fingerprint || value.Obj(row["observation"])["disposition"] != "applied" {
				continue
			}
			context := value.Obj(value.Obj(envelope["intent"])["original_decision_context"])
			if context == nil || !value.Equal(context["version"], 1) || context["selection"] != value.MustDigest(consumed) || context["contents"] != decisionSelectionContents(consumed) || original != nil && !value.Equal(original, context) {
				return nil, errors.New("original publication implementation decision query proof changed or missing")
			}
			original = context
		}
		if original == nil {
			return nil, errors.New("original publication implementation decision query proof unavailable")
		}
		var query decisions.Query
		if err = policies.Decode(original["query"], &query); err != nil {
			return nil, err
		}
		fresh, err = r.resolveDecisionContext(ctx, implementation, query)
		if err != nil {
			return nil, fmt.Errorf("original publication implementation decisions/knowledge needs-refresh: %w", err)
		}
		if !value.Equal(consumed, fresh.Inputs["repository_decisions"]) {
			return nil, errors.New("original publication implementation repository_decisions changed; explicit reassessment required")
		}
	}
	return assignment, nil
}

// Reenter publication before replaying semantic or commit preparation. Original
// implementation/candidate evidence stays immutable; changed requirements/design
// still need the normal explicit bounded reassessment before this boundary.
func (r *Runtime) resumeInitialDevelopment(ctx context.Context, request Request, requirements, proof value.Map) (Outcome, bool, error) {
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return Outcome{}, false, err
	}
	operations, err := journal.Operations(initialTarget(r.Repository, request.ID))
	if err != nil {
		return Outcome{}, false, err
	}
	if len(operations) == 0 {
		return Outcome{}, false, nil
	}
	plan, state, err := r.Workspace.ReconcileCommits(ctx)
	if err != nil || state != "applied" {
		return developmentBlocked(request, "draft", nil), true, errors.Join(err, errors.New("publication recovery lost original applied commit plan"))
	}
	assignment, err := r.verifyInitialImplementationContext(ctx, request, plan)
	if err != nil {
		return developmentBlocked(request, "draft", nil), true, err
	}
	inputs := value.Obj(value.Obj(assignment["request"])["inputs"])
	for field, wanted := range (value.Map{"requirements": requirements, "alternatives_evidence": proof, "original_request": request.Invocation.Instructions}) {
		if !value.Equal(value.Clone(inputs[field]), value.Clone(wanted)) {
			return developmentBlocked(request, "draft", nil), true, fmt.Errorf("original publication implementation %s changed (%s versus %s); explicit reassessment required", field, value.MustDigest(inputs[field]), value.MustDigest(wanted))
		}
	}
	request.commitImplementation = plan.Implementation
	published, err := r.PublishInitialDraft(ctx, request, plan)
	if err != nil {
		return developmentBlocked(request, "draft", nil), true, err
	}
	return developmentBlocked(request, "iteration", value.Map{"reason": "original initial draft publication reconciled; complete iteration remains separate", "initial_publication": published, "pr": published["pr"], "implementation_prerequisite_verified": true}), true, nil
}

func (p *initialPublication) integrationRequest() Request {
	candidate := p.request
	candidate.ID = p.request.ID + "/initial-publication"
	candidate.policyRoot = p.request.ID
	candidate.policyOrigins = []string{p.request.ID, candidate.ID}
	candidate.Role = "implementation"
	candidate.Invocation.Skill = "dk-workflows:dk-commit-message"
	return candidate
}
