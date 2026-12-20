package integrations

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const ReviewOperation = "review"
const reviewProtocol = "dk-review-v1"

type reviewRegistration struct {
	Host    string    `json:"host"`
	Scope   string    `json:"scope"`
	Version string    `json:"version"`
	Model   string    `json:"model"`
	Effort  string    `json:"reasoning_effort,omitempty"`
	Roles   []string  `json:"roles"`
	Options value.Map `json:"options,omitempty"`
	Passes  []any     `json:"passes"`
}

type reviewCapability struct {
	observation Observation
	endpoint    *url.URL
	token       string
	plugin      string
	server      string
	principal   string
	reviewRegistration
}

// ReviewContract is a transient privately admitted execution requirement. The
// scope proof can be retained, but the endpoint and credential never leave the
// broker. The selected settings must agree with the private registration.
type ReviewContract struct {
	Skill   string
	Version string
	Model   string
	Effort  string
	Passes  []any
}

type ReviewRequest struct {
	// Dispatch identifies one original retained claim. Separate assignments
	// and explicitly retried terminal failures have separate claims.
	Repository string    `json:"repository"`
	PR         string    `json:"pr"`
	Dispatch   string    `json:"dispatch"`
	Capture    string    `json:"capture"`
	Head       string    `json:"head"`
	Base       string    `json:"base"`
	Target     string    `json:"target"`
	Paths      *[]string `json:"paths,omitempty"`
	Prompt     string    `json:"instructions"`
	Options    value.Map `json:"options"`
}

type ReviewResult struct {
	Handle   string    `json:"handle"`
	State    string    `json:"state"`
	Original string    `json:"output"`
	Receipt  value.Map `json:"receipt"`
	Passes   []any     `json:"passes"`
}

var reviewIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:+/-]{0,127}$`)
var reviewRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)
var reviewDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (b Broker) reviewCapability(ctx context.Context, req config.IntegrationRequirement, role string) (reviewCapability, error) {
	var cap reviewCapability
	if err := req.Validate(); err != nil {
		return cap, err
	}
	if req.Provider != "plugin" || req.Operation != ReviewOperation || role != "reviewer" {
		return cap, accessError(req, Denied, "external review is restricted to a registered plugin reviewer")
	}
	c, err := b.registeredConnection(req)
	if err != nil {
		return cap, err
	}
	for _, registered := range c.Reviews {
		if registered.Scope != req.Scope {
			continue
		}
		if cap.Scope != "" {
			return cap, accessError(req, Unavailable, "duplicate scoped reviewer registrations")
		}
		cap.reviewRegistration = registered
	}
	repository, _ := registeredReviewSubject(cap.Host, req.Scope)
	if cap.Scope == "" || repository == "" || !strings.EqualFold(repository, strings.TrimPrefix(b.Repository, "remote:")) || !slices.Contains(cap.Roles, role) {
		return cap, accessError(req, Denied, "review operation and scope are not allowed for this task")
	}
	if cap.Passes == nil || !externalPlugin.MatchString(c.Plugin) || !reviewIdentity.MatchString(c.Server) ||
		!reviewIdentity.MatchString(cap.Version) || !reviewIdentity.MatchString(cap.Model) || c.UserEnv != "" {
		return cap, accessError(req, Unavailable, "reviewer registration has an invalid execution contract")
	}
	cap.endpoint, cap.token, err = b.endpoint(req, c)
	if err != nil {
		return cap, err
	}
	cap.plugin, cap.server = c.Plugin, c.Server
	registered := value.Map{"endpoint": cap.endpoint.String(), "server": c.Server, "skill": cap.plugin, "review": cap.reviewRegistration}
	probe, err := b.reviewCall(ctx, req, cap, http.MethodGet, "", nil)
	if err != nil {
		return cap, err
	}
	if !reviewIdentity.MatchString(value.String(probe["principal"])) || probe["review"] != true || !value.Equal(probe["passes"], cap.Passes) {
		return cap, accessError(req, Unavailable, "reviewer did not establish scoped access and pass evidence support")
	}
	cap.principal = value.String(probe["principal"])
	cap.observation = Observation{Requirement: req, Identity: value.MustDigest(registered), Revision: value.MustDigest(probe)}
	return cap, nil
}

func (b Broker) currentReview(ctx context.Context, proof Observation, role string) (reviewCapability, error) {
	cap, err := b.reviewCapability(ctx, proof.Requirement, role)
	if err == nil && cap.observation != proof {
		err = accessError(proof.Requirement, Unavailable, "reviewer registration or access changed")
	}
	return cap, err
}

func (b Broker) ReviewContract(ctx context.Context, proof Observation, role, skill, model, effort string, options value.Map) (ReviewContract, error) {
	cap, err := b.currentReview(ctx, proof, role)
	if err != nil {
		return ReviewContract{}, err
	}
	if skill != cap.plugin || model != "" && model != cap.Model || effort != "" && effort != cap.Effort ||
		!value.Equal(value.Merge(options, nil), value.Merge(cap.Options, nil)) {
		return ReviewContract{}, accessError(proof.Requirement, Denied, "selected skill, model, reasoning effort or options do not match the private reviewer registration")
	}
	return ReviewContract{Skill: cap.plugin, Version: cap.Version, Model: cap.Model, Effort: cap.Effort, Passes: cap.Passes}, nil
}

// RunReview either sends the already recorded original claim once or observes
// it. Only the Go controller can use this method. Start replies never establish
// completion. A subsequent authenticated scoped observation must supply it.
func (b Broker) RunReview(ctx context.Context, proof Observation, req ReviewRequest, start bool) (ReviewResult, error) {
	var result ReviewResult
	cap, err := b.currentReview(ctx, proof, "reviewer")
	if err != nil {
		return result, err
	}
	r := proof.Requirement
	repository, pr := registeredReviewSubject(cap.Host, r.Scope)
	if req.Repository != repository || req.PR != pr || !reviewDigest.MatchString(req.Dispatch) || !reviewDigest.MatchString(req.Capture) ||
		!reviewRevision.MatchString(req.Head) || !reviewRevision.MatchString(req.Base) || !reviewRevision.MatchString(req.Target) ||
		!value.Equal(value.Merge(req.Options, nil), value.Merge(cap.Options, nil)) {
		return result, accessError(r, Denied, "review request differs from its admitted registration or lacks exact revision pins")
	}
	input, err := req.Encode()
	if err != nil {
		return result, accessError(r, Unavailable, "review request exceeds the bounded transport size")
	}
	if start {
		// A transport error may follow an accepted request. Always use the
		// read-only path afterward and never infer that it is safe to resend.
		if _, startErr := b.reviewCall(ctx, r, cap, http.MethodPost, req.Dispatch, input); startErr != nil && ctx.Err() != nil {
			return result, startErr
		}
	}
	reply, err := b.reviewCall(ctx, r, cap, http.MethodGet, req.Dispatch, nil)
	if err != nil {
		return result, err
	}
	if reply["principal"] != cap.principal || reply["dispatch"] != req.Dispatch || reply["request_sha256"] != value.Hash(input) ||
		reply["repository"] != req.Repository || reply["pr"] != req.PR || reply["head"] != req.Head || reply["base"] != req.Base || reply["target"] != req.Target {
		return result, accessError(r, Unavailable, "review observation does not match the original request and revision")
	}
	result.Handle, result.State = value.String(reply["handle"]), value.String(reply["state"])
	if !reviewIdentity.MatchString(result.Handle) || result.State != "completed" && result.State != "failed" && result.State != "running" && result.State != "queued" {
		return ReviewResult{}, accessError(r, Unavailable, "review observation has an unsupported handle or state")
	}
	if result.State == "running" || result.State == "queued" {
		return result, nil
	}
	result.Original, result.Passes = value.String(reply["output"]), value.List(reply["passes"])
	if len(result.Original) > 32<<10 || reply["output_sha256"] != value.Hash([]byte(result.Original)) ||
		!reviewIdentity.MatchString(value.String(reply["terminal_receipt"])) || result.Passes == nil {
		return result, accessError(r, Unavailable, "review observation lacks verifiable terminal output")
	}
	result.Receipt = value.Map{"protocol": reviewProtocol, "reviewer": cap.plugin, "version": cap.Version,
		"principal": cap.principal, "model": cap.Model, "effort": cap.Effort, "scope": r.Scope, "repository": req.Repository, "pr": req.PR,
		"claim_dispatch": req.Dispatch, "capture": req.Capture, "request_sha256": reply["request_sha256"],
		"head": req.Head, "base": req.Base, "target": req.Target, "handle": result.Handle,
		"state": result.State, "output_sha256": reply["output_sha256"], "terminal_receipt": reply["terminal_receipt"]}
	return result, nil
}

func registeredReviewSubject(host, scope string) (string, string) {
	repo, number, ok := strings.Cut(scope, "#")
	n, err := strconv.Atoi(number)
	if host == "" || !ok || err != nil || n < 1 || strconv.Itoa(n) != number {
		return "", ""
	}
	repository := strings.ToLower(host + "/" + repo)
	return repository, "https://" + repository + "/pull/" + number
}

func (r ReviewRequest) Encode() ([]byte, error) {
	data, err := value.Canonical(r)
	if err != nil || len(data) > 16<<10 {
		return nil, errors.New("external reviewer request exceeds the bounded transport size")
	}
	return data, nil
}

func (b Broker) reviewCall(ctx context.Context, r config.IntegrationRequirement, cap reviewCapability, method, dispatch string, payload []byte) (value.Map, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	u := *cap.endpoint
	query := u.Query()
	query.Set("scope", r.Scope)
	query.Set("repository_host", cap.Host)
	query.Set("skill", cap.plugin)
	if dispatch != "" {
		query.Set("dispatch", dispatch)
	}
	u.RawQuery = query.Encode()
	headers := http.Header{"Accept": []string{"application/json"}, "Content-Type": []string{"application/json"}}
	body, _, err := b.exchange(ctx, r, method, u.String(), cap.token, "", headers, bytes.NewReader(payload), 0)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost && len(body) == 0 {
		return nil, nil
	}
	result, err := value.Object(body)
	if err != nil || result["protocol"] != reviewProtocol || result["server"] != cap.server || result["skill"] != cap.plugin ||
		result["scope"] != r.Scope || result["repository_host"] != cap.Host || result["version"] != cap.Version || result["model"] != cap.Model ||
		strings.TrimSpace(value.String(result["reasoning_effort"])) != cap.Effort {
		return nil, accessError(r, Unavailable, "review service did not verify the registered execution identity")
	}
	return result, nil
}
