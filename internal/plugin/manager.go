// Package plugin provides a thin host transport for Go-owned workflow runs.
package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Version = "0.4.0"

// Input preserves the user's instruction separately from structured parameters.
// The plugin namespace maps to the existing configuration namespace in Go.
type Input struct {
	Development         *DevelopmentOptions             `json:"development,omitempty"`
	SelectedDevelopment *DevelopmentAdmission           `json:"-"`
	LinkedRepository    string                          `json:"-"`
	LinkedPR            string                          `json:"-"`
	DecisionPolicies    *policies.Admission             `json:"decision_policies,omitempty"`
	SelectedPolicies    *policies.Profile               `json:"-"`
	Skill               string                          `json:"skill"`
	Request             string                          `json:"request"`
	Directory           string                          `json:"directory"`
	PR                  string                          `json:"pr,omitempty"`
	Options             value.Map                       `json:"options,omitempty"`
	Validation          *config.ValidationOptions       `json:"validation,omitempty"`
	SelectedValidation  *config.ValidationProfile       `json:"-"`
	Integrations        []config.IntegrationRequirement `json:"integrations,omitempty"`
	Agent               value.Map                       `json:"agent,omitempty"`
	Inputs              value.Map                       `json:"inputs,omitempty"`
	ReuseContract       string                          `json:"reuse_contract,omitempty"`
	ManagedWorkspace    bool                            `json:"managed_workspace,omitempty"`
	// Runtime workspace fields are supplied by the controller, never accepted JSON.
	WorkspaceSource   string `json:"-"`
	WorkspaceIdentity string `json:"-"`
}

type Runner func(context.Context, string, Input) (value.Map, error)
type record struct {
	MergeAfterDigest      string                    `json:"merge_after_digest,omitempty"`
	ServicePolicy         string                    `json:"service_policy,omitempty"`
	Development           *DevelopmentAdmission     `json:"development,omitempty"`
	DevelopmentPR         *DevelopmentPR            `json:"development_pr,omitempty"`
	JSONNumbers           int                       `json:"json_numbers,omitempty"`
	Schema                int                       `json:"schema"`
	ValidationVersion     int                       `json:"validation_version,omitempty"`
	ValidationProfile     *config.ValidationProfile `json:"validation_profile,omitempty"`
	Lifecycle             int                       `json:"lifecycle,omitempty"`
	PolicyVersion         int                       `json:"policy_version,omitempty"`
	PolicyDecisionVersion int                       `json:"policy_decision_version,omitempty"`
	PolicyDigest          string                    `json:"policy_digest,omitempty"`
	ID                    string                    `json:"id"`
	Input                 Input                     `json:"input"`
	State                 string                    `json:"state"`
	Created               time.Time                 `json:"created"`
	Updated               time.Time                 `json:"updated"`
	Result                value.Map                 `json:"result,omitempty"`
	Error                 string                    `json:"error,omitempty"`
}
type job struct {
	mu     sync.Mutex
	r      record
	ctx    context.Context
	cancel context.CancelFunc
	unlock func()
}
type Manager struct {
	// DevelopmentRunner executes the original development admission, including
	// continuation after its verified PR association. No replacement run is made.
	DevelopmentRunner Runner
	CheckAdmission    func(Input) error
	GitHub            func(repository, directory string) github.API
	ReadDecisions     func(context.Context, string, json.RawMessage) (value.Map, error)
	locations         storage.Locations
	root              string
	runner            Runner
	ctx               context.Context
	cancel            context.CancelFunc
	mu                sync.Mutex
	active            map[string]*job
	queue             []*job
	available         *sync.Cond
	done              chan struct{}
	closed            bool
}

// New serializes workflows; each workflow retains the CLI's leaf concurrency.
// Another host can inspect the same durable records without replaying work.
func New(ctx context.Context, loc storage.Locations, runner Runner) (*Manager, error) {
	if runner == nil {
		return nil, errors.New("workflow runner required")
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	root, err = storage.ResolveExisting(filepath.Join(root, "plugin-runs"))
	if err != nil {
		return nil, err
	}
	for p := root; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			return nil, errors.New("plugin state must remain outside Git checkouts")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	m := &Manager{locations: loc, root: root, runner: runner, ctx: ctx, cancel: cancel, active: map[string]*job{}, queue: make([]*job, 0, 64), done: make(chan struct{})}
	m.available = sync.NewCond(&m.mu)
	go m.loop()
	return m, nil
}

var policyDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var runID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var prURL = regexp.MustCompile(`https://[A-Za-z0-9.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*`)

// Normalize resolves the same bundled assignments and inferred PR targets
// before service queue admission as the interactive plugin.
func Normalize(in Input) (Input, error) { return normalize(in) }

func normalize(in Input) (Input, error) {
	if err := in.Validation.Validate(); err != nil {
		return in, err
	}
	if in.Options == nil {
		in.Options = value.Map{}
	}
	in.Skill = config.CanonicalSkill(strings.Replace(in.Skill, "dk-workflows-go:", "dk-workflows:", 1))
	found := false
	for _, s := range config.Catalog() {
		found = found || s == in.Skill
	}
	if !found {
		return in, errors.New("unknown bundled workflow skill")
	}
	if len(in.ReuseContract) > 4096 || strings.ContainsRune(in.ReuseContract, 0) {
		return in, errors.New("reuse_contract must be at most 4096 bytes without NUL")
	}
	if len(in.Request) > 1<<20 || strings.ContainsRune(in.Request, 0) {
		return in, errors.New("request must be at most 1 MiB without NUL")
	}
	if !filepath.IsAbs(in.Directory) {
		return in, errors.New("directory must be an absolute checkout path")
	}
	dir, err := filepath.EvalSymlinks(in.Directory)
	if err != nil {
		return in, errors.New("checkout directory is unavailable")
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return in, errors.New("checkout directory is unavailable")
	}
	in.Directory = dir
	if in.Skill != config.DevelopSkill && in.PR == "" {
		urls := prURL.FindAllString(in.Request, -1)
		for _, u := range urls {
			if in.PR != "" && in.PR != u {
				return in, errors.New("multiple PR targets; supply one explicit pr parameter")
			}
			in.PR = u
		}
	}
	if in.PR != "" {
		match := prURL.FindString(in.PR)
		if match != in.PR {
			return in, errors.New("canonical PR URL required")
		}
		if _, err := tasks.Identity(strings.SplitN(strings.TrimPrefix(in.PR, "https://"), "/pull/", 2)[0], in.PR); err != nil {
			return in, errors.New("canonical PR URL required")
		}
	}
	if err := validateMergeAfter(in); err != nil {
		return in, err
	}
	if err := config.ValidateOptions(in.Skill, in.Options); err != nil {
		return in, errors.New("invalid invocation options for selected skill")
	}
	invocation := value.Map{"skill": in.Skill, "options": in.Options}
	if len(in.Agent) > 0 {
		invocation["agent"] = in.Agent
	}
	if in.Integrations != nil {
		invocation["integrations"] = in.Integrations
	}
	if _, err := config.ParseInvocation(invocation); err != nil {
		return in, errors.New("invalid workflow invocation or agent settings")
	}
	if in.Inputs == nil {
		in.Inputs = value.Map{}
	}
	if in.Request != "" && (in.Skill == "dk-workflows:dk-config" || in.Skill == "dk-workflows:dk-preferences") && in.Inputs["action"] == nil {
		for k := range in.Inputs {
			if k == "apply_settled" && in.Skill == "dk-workflows:dk-config" && in.Inputs[k] == true {
				continue
			}
			if k != "skill" || in.Skill != "dk-workflows:dk-config" || !value.Text(in.Inputs[k]) {
				return in, errors.New("configuration requests accept only an optional target skill without a structured action")
			}
		}
		in.Inputs["action"] = "request"
	}
	if err := normalizeDevelopment(&in); err != nil {
		return in, err
	}
	return in, nil
}

// Service jobs inherit authority from their manager, never from submitted
// inputs. Persist its identity so interactive resume cannot shed that limit.
func (m *Manager) serviceIdentity(ctx context.Context) (string, error) {
	gate, bound := servicepolicy.Bound(m.ctx)
	if caller, ok := servicepolicy.Bound(ctx); ok && (!bound || caller.Digest() != gate.Digest()) {
		return "", errors.New("service manager policy mismatch")
	}
	if !bound {
		return "", nil
	}
	if err := gate.CheckIntake(); err != nil {
		return "", err
	}
	return gate.Digest(), nil
}

func (m *Manager) checkServiceRecord(ctx context.Context, r record) error {
	digest, err := m.serviceIdentity(ctx)
	if err != nil {
		return err
	}
	if digest != r.ServicePolicy {
		return errors.New("original service policy required")
	}
	if digest == "" {
		return nil
	}
	repo, _, err := github.RepositoryContext(ctx, r.Input.Directory, "", r.Input.PR, "")
	if err != nil {
		return err
	}
	return servicepolicy.Check(m.ctx, repo)
}

func (m *Manager) Start(ctx context.Context, in Input) (value.Map, error) {
	return m.start(ctx, in, "", nil)
}
func (m *Manager) start(ctx context.Context, in Input, reserved string, admit func() error) (value.Map, error) {
	serviceID, err := m.serviceIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if in.Options == nil {
		in.Options = value.Map{}
	}
	// Clone accepted data: a caller cannot change a queued request after return.
	b, err := json.Marshal(in)
	if err != nil {
		return nil, errors.New("invalid workflow input")
	}
	if len(b) > 2<<20 {
		return nil, errors.New("workflow input exceeds 2 MiB")
	}
	var acceptedInput Input
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err = decoder.Decode(&acceptedInput); err != nil {
		return nil, err
	}
	in = acceptedInput
	in, err = normalize(in)
	if err != nil {
		return nil, err
	}
	if in.Inputs["merge_after"] != nil && serviceID != "" {
		return nil, errors.New("service jobs cannot accept merge_after")
	}
	if flag, ok := in.Inputs["apply_settled"]; ok && (flag != true || serviceID != "" || in.ManagedWorkspace || in.Skill != "dk-workflows:dk-config" || in.Inputs["action"] != "request" || !value.Text(in.Request)) {
		return nil, errors.New("apply_settled requires an interactive configuration request")
	}
	if m.CheckAdmission != nil {
		if err := m.CheckAdmission(in); err != nil {
			return nil, err
		}
	}
	// Serialize development admission across hosts. A lost accepted response is
	// recovered by listing/status; an exact duplicate start cannot create effects.
	if in.Skill == config.DevelopSkill {
		unlock, lockErr := storage.Lock(ctx, filepath.Join(m.root, ".development-admission.lock"))
		if lockErr != nil {
			return nil, lockErr
		}
		defer unlock()
		if prior, findErr := m.findDevelopment(ctx, in); findErr != nil || prior != nil {
			return prior, findErr
		}
	}
	if in.ManagedWorkspace {
		if err := gitstate.ValidateWorkspaceEnvironment(); err != nil {
			return nil, err
		}
	}
	repository, upstream, err := github.RepositoryContext(ctx, in.Directory, "", in.PR, "")
	if err != nil {
		return nil, err
	}
	if err := servicepolicy.Check(m.ctx, repository); err != nil {
		return nil, err
	}
	var development *DevelopmentAdmission
	if in.Skill == config.DevelopSkill {
		development, err = m.admitDevelopment(ctx, in, repository, upstream)
		if err != nil {
			return nil, err
		}
	}
	profile, err := (config.Loader{Locations: m.locations}).Validation(repository, upstream, in.Validation)
	if err != nil {
		return nil, err
	}
	profile.UserRequest = value.Hash([]byte(in.Request))
	var policyProfile *policies.Profile
	if in.DecisionPolicies != nil {
		policyProfile, err = (policies.Resolver{Locations: m.locations, Repository: repository, Upstream: upstream, Directory: in.Directory}).Admit(in.Request, *in.DecisionPolicies)
		if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.ctx.Err() != nil {
		return nil, errors.New("plugin server is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(m.queue) == cap(m.queue) {
		return nil, errors.New("workflow queue is full")
	}
	if err := storage.Outside(m.root, in.Directory); err != nil {
		return nil, err
	}
	id := reserved
	if id == "" {
		id = tasks.ID()
	}
	dir := filepath.Join(m.root, id)
	unlock, err := storage.TryLock(filepath.Join(dir, ".lock"))
	if err != nil {
		return nil, err
	}
	scope := tasks.AdmissionScope{Version: 1, ID: id, Directory: in.Directory, Skill: in.Skill, InputDigest: value.MustDigest(in), Created: time.Now().UTC()}
	if in.Development != nil {
		scope.AdmissionKey = in.Development.AdmissionKey
	}
	incomplete := func(cause error) error {
		return fmt.Errorf("workflow admission %s incomplete; inspect status/list and retained preparation before continuation: %w", id, cause)
	}
	control, err := tasks.CreateWorkflow(ctx, m.locations, id, in.Directory, scope)
	if err != nil {
		unlock()
		return nil, incomplete(err)
	}
	if policyProfile != nil {
		if err = policies.Bind(ctx, control, policyProfile); err != nil {
			unlock()
			return nil, incomplete(err)
		}
	}
	if in.ManagedWorkspace {
		if _, err = gitstate.PrepareWorkspace(ctx, m.locations, id, in.Directory, value.MustDigest(in)); err != nil {
			unlock()
			return nil, incomplete(err)
		}
	}
	jobCtx, cancel := context.WithCancel(m.ctx)
	j := &job{r: record{ServicePolicy: serviceID, Development: development, Schema: 1, JSONNumbers: 1, Lifecycle: 1, ValidationVersion: 1, ValidationProfile: &profile, ID: id, Input: in, State: "queued", Created: scope.Created, Updated: time.Now().UTC()}, ctx: jobCtx, cancel: cancel, unlock: unlock}
	if in.Inputs["merge_after"] != nil {
		j.r.MergeAfterDigest = value.MustDigest(in)
	}
	if policyProfile != nil {
		j.r.PolicyVersion = 1
		j.r.PolicyDecisionVersion = 1
		j.r.PolicyDigest = value.MustDigest(policyProfile)
	}
	if err = m.save(j); err != nil {
		cancel()
		unlock()
		return nil, incomplete(err)
	}
	if admit != nil {
		if err := admit(); err != nil {
			cancel()
			unlock()
			return nil, err
		}
	}
	m.active[id] = j
	accepted := m.public(ctx, j.r, false)
	m.queue = append(m.queue, j)
	m.available.Signal()
	return accepted, nil
}

func (m *Manager) save(j *job) error {
	return m.saveRecord(&j.r)
}

func (m *Manager) saveRecord(r *record) error {
	r.Updated = time.Now().UTC()
	return storage.Write(filepath.Join(m.root, r.ID, "run.json"), r)
}

// Commit the association before exposing it to Resume or starting PR work.
// The worker may still update its result if the handoff fails.
func (m *Manager) retainInitialAssociation(j *job, linked *DevelopmentPR, result value.Map) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	next := j.r
	if next.DevelopmentPR == nil {
		next.DevelopmentPR = linked
	} else if next.DevelopmentPR.URL != linked.URL || next.DevelopmentPR.Repository != linked.Repository {
		return errors.New("original development association changed")
	}
	next.Result = result
	if err := m.saveRecord(&next); err != nil {
		return err
	}
	j.r.DevelopmentPR, j.r.Updated = next.DevelopmentPR, next.Updated
	j.r.Result = value.Clone(result).(value.Map)
	return nil
}
func terminal(s string) bool { return s != "queued" && s != "running" }

// public projects retained results at the boundary shared by status, link and replay.
// Omitted results must never trigger remote observations.
func (m *Manager) public(ctx context.Context, r record, result bool) value.Map {
	v := value.Map{"id": r.ID, "skill": r.Input.Skill, "directory": r.Input.Directory, "pr": r.Input.PR, "state": r.State, "created": r.Created, "updated": r.Updated}
	if r.Development != nil {
		v["development"] = value.Clone(r.Development)
		v["original_request"] = r.Input.Request
		v["original_authorization"] = value.Map{"development": value.Clone(r.Input.Development), "decision_policies": value.Clone(r.Input.DecisionPolicies)}
		if r.DevelopmentPR != nil {
			v["development_pr"] = value.Clone(r.DevelopmentPR)
		}
	}
	if r.ValidationProfile != nil {
		v["validation_profile"] = value.Clone(r.ValidationProfile)
	}
	if r.Input.ManagedWorkspace {
		v["managed_workspace"] = true
		v["workspace_branch"] = "dk-workflows/" + r.ID
	}
	if r.Error != "" {
		v["error"] = r.Error
	}
	if result && r.Result != nil {
		v["result"] = r.Result
		m.observeDevelopmentReadyStatus(ctx, r, v)
	}
	return v
}

// next transfers ownership from the cancellable FIFO to the single worker.
// On shutdown the worker drains canceled entries to retain their outcomes.
func (m *Manager) next() *job {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.queue) == 0 && !m.closed {
		m.available.Wait()
	}
	if len(m.queue) == 0 {
		return nil
	}
	j := m.queue[0]
	m.queue = slices.Delete(m.queue, 0, 1)
	return j
}

func (m *Manager) loop() {
	defer close(m.done)
	for j := m.next(); j != nil; j = m.next() {
		j.mu.Lock()
		canRun := false
		if j.ctx.Err() == nil {
			j.r.State = "running"
			if err := m.save(j); err == nil {
				canRun = true
			} else {
				j.r.State, j.r.Error = "failed", "could not persist running state; no workflow work started"
			}
		}
		id, in := j.r.ID, j.r.Input
		var initial value.Map
		if prior := value.Obj(value.Obj(j.r.Result["report"])["initial_publication"]); prior != nil {
			initial = value.Clone(prior).(value.Map)
		}
		in.SelectedDevelopment = j.r.Development
		if j.r.DevelopmentPR != nil {
			in.LinkedPR = j.r.DevelopmentPR.URL
			in.LinkedRepository = j.r.DevelopmentPR.Repository
		}
		if j.r.ValidationVersion == 1 {
			selected := *j.r.ValidationProfile
			selected.TargetedTests = append([]config.GoTestSelection(nil), selected.TargetedTests...)
			selected.References = append([]config.ValidationReference{}, selected.References...)
			selected.Constraints = append([]config.ValidationConstraint{}, selected.Constraints...)
			in.SelectedValidation = &selected
		}
		j.mu.Unlock()
		var result value.Map
		var err error
		if canRun {
			err = m.checkServiceRecord(j.ctx, j.r)
			if err == nil && j.r.PolicyVersion == 1 {
				var state *policies.State
				state, err = m.retainedPolicies(j.ctx, j.r)
				if err == nil {
					in.SelectedPolicies = state.Profile
				}
			}
			if err == nil && in.ManagedWorkspace {
				in, err = m.workspaceInput(j.ctx, id, in)
			}
			if err == nil {
				if in.SelectedDevelopment != nil {
					result, err = m.runDevelopment(j.ctx, id, in)
				} else {
					result, err = m.runner(j.ctx, id, in)
					if err == nil && in.Skill == "dk-workflows:dk-config" && in.Inputs["apply_settled"] == true && value.Obj(result["report"])["kind"] == "propose" {
						result, err = m.applySettled(j.ctx, id, in, result)
					}
				}
			}
			if err == nil && in.SelectedDevelopment != nil && in.LinkedPR == "" && value.Obj(value.Obj(result["report"])["initial_publication"])["initial_publication_complete"] == true {
				var linked *DevelopmentPR
				linked, err = m.initialDevelopmentPR(j.ctx, id, in, result)
				if err == nil {
					err = m.retainInitialAssociation(j, linked, result)
					if err == nil {
						initial = value.Clone(value.Obj(value.Obj(result["report"])["initial_publication"])).(value.Map)
						in.LinkedPR, in.LinkedRepository = linked.URL, linked.Repository
						control, openErr := tasks.OpenWorkflow(m.locations, id, in.Directory)
						err = openErr
						if err == nil {
							err = control.PolicyControl(j.ctx, func(state value.Map) error {
								if state["state"] != "blocked" {
									return errors.New("initial draft handoff requires its blocked original development control")
								}
								state["state"] = "queued"
								return nil
							})
						}
						if err == nil {
							result, err = m.runDevelopment(j.ctx, id, in)
							if err != nil && result == nil {
								result = value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked", "prerequisite": "iteration", "pr": in.LinkedPR, "iteration_complete": false, "ready": false}}
							}
						}
					}
				}
			}
			if in.SelectedDevelopment != nil && in.LinkedPR != "" && initial != nil {
				if result == nil {
					result = value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked", "prerequisite": "iteration", "pr": in.LinkedPR}}
				}
				report := value.Obj(result["report"])
				if report != nil {
					report["initial_publication"] = initial
				}
			}
			if in.ManagedWorkspace && in.WorkspaceSource != "" {
				workspace, openErr := gitstate.OpenWorkspace(m.locations, id, in.WorkspaceSource, in.WorkspaceIdentity)
				if openErr == nil {
					openErr = workspace.Check(j.ctx, "acceptance")
				}
				err = errors.Join(err, openErr)
			}
			if err != nil && in.LinkedPR == "" {
				if initial := value.Obj(value.Obj(result["report"])["initial_publication"]); initial != nil {
					initial["initial_publication_complete"] = false
					initial["reconciliation_required"] = true
				}
			}
		}
		// Wait reads run.json without the manager lock. Once it sees a
		// terminal state, Resume must not find the old active owner.
		// Match the manager-before-job lock order used by Cancel and Resume.
		m.mu.Lock()
		j.mu.Lock()
		if canRun {
			j.r.Result, j.r.State = result, "succeeded"
			if err != nil {
				j.r.State, j.r.Error = "failed", err.Error()
			}
			if value.Obj(result["report"])["workflow_state"] == "blocked" {
				j.r.State = "blocked"
			}
			if result["complete"] != true && err == nil && j.r.State != "blocked" {
				j.r.State, j.r.Error = "failed", "workflow is incomplete"
			}
		}
		if j.ctx.Err() != nil && (j.r.State != "succeeded" || !m.completedBeforeStop(j)) {
			j.r.State, j.r.Error = "canceled", "workflow canceled; retained native receipts are preserved"
		}
		// If this write fails, the on-disk active record is reconciled as
		// interrupted after unlock. Never manufacture a durable success.
		_ = m.save(j)
		j.mu.Unlock()
		j.cancel()
		delete(m.active, j.r.ID)
		j.unlock()
		m.mu.Unlock()
	}
}

// A stop may race with delivery of an already committed success. A worker
// returning success after cancellation alone is not proof of completion.
func (m *Manager) completedBeforeStop(j *job) bool {
	control, err := tasks.OpenWorkflow(m.locations, j.r.ID, j.r.Input.Directory)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(j.ctx), 5*time.Second)
	defer cancel()
	recorded, err := control.Completed(ctx)
	return err == nil && recorded != nil
}

func (m *Manager) Status(id string) (value.Map, error) {
	return m.status(context.Background(), id, true)
}

// StatusContext bounds evidence-lock contention and honors caller cancellation.
// The compatibility Status method performs a validated nonblocking observation.
func (m *Manager) StatusContext(ctx context.Context, id string) (value.Map, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return m.status(ctx, id, false)
}

type policyStatusUnavailable struct{ cause error }

func (e *policyStatusUnavailable) Error() string {
	return "retained decision-policy status unavailable: " + e.cause.Error()
}
func (e *policyStatusUnavailable) Unwrap() error { return e.cause }

func (m *Manager) status(ctx context.Context, id string, immediate bool) (value.Map, error) {
	return m.readRun(ctx, id, runReadOptions{immediate: immediate, includeResult: true})
}

type runReadOptions struct {
	immediate, includeResult bool
}

func (m *Manager) readRun(ctx context.Context, id string, opts runReadOptions) (value.Map, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !runID.MatchString(id) {
		return nil, errors.New("invalid workflow run id")
	}
	dir := filepath.Join(m.root, id)
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if errors.Is(err, os.ErrNotExist) {
		partial, _, partialErr := m.partialAdmission(ctx, id)
		return partial, partialErr
	}
	if err != nil {
		return nil, errors.New("workflow run not found or unreadable")
	}
	var r record
	if decodeRecord(data, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) {
		return nil, errors.New("damaged workflow run; retain state for recovery")
	}
	if !terminal(r.State) {
		if unlock, err := storage.TryLockExisting(filepath.Join(dir, ".lock")); err == nil {
			defer unlock()
			// Re-read under the lock: another process might have finished.
			data, err = os.ReadFile(filepath.Join(dir, "run.json"))
			if err != nil || decodeRecord(data, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) {
				return nil, errors.New("damaged workflow run; retain state for recovery")
			}
			if !terminal(r.State) {
				r.State, r.Error, r.Updated = "interrupted", "plugin server stopped without a terminal outcome; inspect retained native receipts before starting new work", time.Now().UTC()
				if err = storage.Write(filepath.Join(dir, "run.json"), r); err != nil {
					return nil, err
				}
			}
		} else if !storage.LockHeld(err) {
			return nil, err
		}
	}
	return m.publicStatus(ctx, r, opts)
}

func (m *Manager) publicStatus(ctx context.Context, r record, opts runReadOptions) (value.Map, error) {
	// Validate retained policies before any remote readiness observation.
	policy := value.Map{}
	if r.PolicyVersion == 1 {
		state, err := m.readRetainedPolicies(ctx, r, opts.immediate)
		if err != nil {
			return nil, &policyStatusUnavailable{cause: err}
		}
		policy["decision_policies"] = value.Clone(state)
		control, err := tasks.OpenWorkflow(m.locations, r.ID, r.Input.Directory)
		if err != nil {
			return nil, err
		}
		policy["decision_reports"] = value.Clone(policies.InspectReports(control, state))
	}
	if r.Lifecycle == 1 && (r.State == "blocked" || r.State == "failed") && (r.Input.PR != "" || r.DevelopmentPR != nil) {
		control, err := tasks.OpenWorkflow(m.locations, r.ID, r.Input.Directory)
		if err != nil {
			return nil, err
		}
		snapshot, err := control.ReadAdmission(ctx)
		if err != nil {
			return nil, err
		}
		questions, err := pendingDecisionQuestions(snapshot)
		if err != nil {
			return nil, err
		}
		if len(questions) > 0 {
			policy["pr_decision_questions"] = questions
		}
	}
	result := m.public(ctx, r, opts.includeResult)
	maps.Copy(result, policy)
	if err := m.developmentStatus(ctx, r, result, opts.immediate); err != nil {
		return nil, err
	}
	return result, nil
}
func (m *Manager) developmentStatus(ctx context.Context, r record, result value.Map, immediate bool) error {
	if r.Development != nil {
		w, err := tasks.OpenWorkflow(m.locations, r.ID, r.Input.Directory)
		if err != nil {
			return err
		}
		inspect := w.InspectPolicies
		if immediate {
			inspect = w.TryInspectPolicies
		}
		if err = inspect(ctx, func(state value.Map) error {
			if raw, present := state["go_issue_alternatives"]; present && value.Obj(raw) == nil {
				return errors.New("damaged alternatives state; preserve original evidence")
			}
			if err := alternatives.ValidateSelectionQuestions(state); err != nil {
				return err
			}
			if q := state["go_issue_alternatives_questions"]; q != nil {
				result["alternatives_questions"] = value.Clone(q)
			}
			return nil
		}); err != nil {
			// A damaged/missing control remains inspectable; it never becomes
			// permission to reconstruct questions or resume semantic work.
			result["alternatives_status"] = "unavailable"
			result["alternatives_error"] = err.Error()
			// The settled outcome remains historical evidence, not current
			// authority. This projection never edits run/checkpoint/native bytes.
			if prior, ok := result["result"]; ok {
				result["retained_result"] = value.Clone(prior)
			}
			result["result"] = value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked", "prerequisite": "selection", "implementation_prerequisite_verified": false, "reason": err.Error()}}
			result["error"] = err.Error()
		}
	}
	return nil
}
func decodeRecord(data []byte, r *record) error {
	// Re-reading a newer envelope must replace absent optional fields. Decoding
	// into the previous snapshot would retain its omitted historical result.
	target := r
	var fresh record
	r = &fresh
	var encoding struct {
		JSONNumbers int `json:"json_numbers"`
	}
	if err := json.Unmarshal(data, &encoding); err != nil {
		return err
	}
	if encoding.JSONNumbers != 0 && encoding.JSONNumbers != 1 {
		return errors.New("unsupported retained JSON number encoding")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	// Existing envelopes keep their original float decoding contract. Only newly
	// accepted exact-number records opt into the precise map representation.
	if encoding.JSONNumbers == 1 {
		d.UseNumber()
	}
	d.DisallowUnknownFields()
	if err := d.Decode(r); err != nil {
		return err
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("extra record data")
	}
	if r.PolicyVersion != 0 && r.PolicyVersion != 1 {
		return errors.New("unsupported decision-policy version")
	}
	if (r.PolicyVersion == 1 && !policyDigest.MatchString(r.PolicyDigest)) || (r.PolicyVersion == 0 && r.PolicyDigest != "") {
		return errors.New("missing or damaged decision-policy digest")
	}
	if (r.PolicyVersion == 1) != (r.Input.DecisionPolicies != nil) {
		return errors.New("decision policies lost their admission version")
	}
	if r.PolicyDecisionVersion != 0 && (r.PolicyDecisionVersion != 1 || r.PolicyVersion != 1) {
		return errors.New("unsupported or unbound policy decision-history version")
	}
	if r.ValidationVersion != 0 && r.ValidationVersion != 1 {
		return errors.New("unsupported validation profile version")
	}
	if r.ValidationVersion == 1 {
		if err := r.ValidationProfile.Validate(); err != nil {
			return err
		}
		if r.ValidationProfile.UserRequest != value.Hash([]byte(r.Input.Request)) {
			return errors.New("validation profile lost its original user request")
		}
	} else if r.ValidationProfile != nil || r.Input.Validation != nil {
		return errors.New("validation profile missing its version")
	}
	if err := validateDevelopmentRecord(*r); err != nil {
		return err
	}
	*target = *r
	return nil
}
func validState(s string) bool {
	switch s {
	case "queued", "running", "succeeded", "failed", "canceled", "interrupted", "blocked":
		return true
	}
	return false
}

func (m *Manager) Wait(ctx context.Context, id string, duration time.Duration) (value.Map, error) {
	if duration < 0 || duration > 20*time.Second {
		return nil, errors.New("wait_seconds must be between 0 and 20")
	}
	if duration == 0 {
		return m.status(ctx, id, true)
	}
	return waitWorkflow(ctx, duration, func(ctx context.Context) (value.Map, error) {
		return m.StatusContext(ctx, id)
	})
}

// waitWorkflow preserves the last validated observation on normal poll expiry.
// An actual policy evidence read failure remains distinct from a status call
// entered after its internal wait deadline; caller cancellation always wins.
func waitWorkflow(ctx context.Context, duration time.Duration, observe func(context.Context) (value.Map, error)) (value.Map, error) {
	waiting, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	return waitWorkflowPoll(ctx, waiting, tick.C, observe)
}
func waitWorkflowPoll(ctx, waiting context.Context, polls <-chan time.Time, observe func(context.Context) (value.Map, error)) (value.Map, error) {
	var last value.Map
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := waiting.Err(); err != nil {
			if last != nil {
				return last, nil
			}
			return nil, err
		}
		r, err := observe(waiting)
		if cause := ctx.Err(); cause != nil {
			return nil, cause
		}
		if err != nil {
			var unavailable *policyStatusUnavailable
			if last != nil && waiting.Err() != nil && errors.Is(err, context.DeadlineExceeded) && !errors.As(err, &unavailable) {
				return last, nil
			}
			return nil, err
		}
		if terminal(value.String(r["state"])) {
			return r, nil
		}
		last = r
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waiting.Done():
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return last, nil
		case <-polls:
		}
	}
}
func (m *Manager) Cancel(id string) (value.Map, error) {
	return m.CancelContext(context.Background(), id)
}
func (m *Manager) CancelContext(ctx context.Context, id string) (value.Map, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	m.mu.Lock()
	if j := m.active[id]; j != nil {
		j.mu.Lock()
		completed := j.r.State == "succeeded"
		j.mu.Unlock()
		if completed {
			m.mu.Unlock()
			return m.StatusContext(ctx, id)
		}
		stopping, stop := context.WithTimeout(ctx, 5*time.Second)
		control, err := tasks.OpenWorkflow(m.locations, id, j.r.Input.Directory)
		if err == nil {
			err = control.Transition(stopping, "canceled")
		}
		stop()
		// Loss of persistence must not leave the owning execution running.
		j.cancel()
		// Retain ownership until the last run.json write.
		j.mu.Lock()
		if j.r.State == "queued" || terminal(j.r.State) && j.r.State != "succeeded" && j.r.State != "canceled" {
			if j.r.State == "queued" {
				j.r.Error = "queued workflow canceled before execution"
			}
			j.r.State = "canceled"
			err = errors.Join(err, m.save(j))
		}
		j.mu.Unlock()
		// Only a job still in the FIFO can retire here. The worker owns
		// dequeued jobs even before it saves their running state.
		if i := slices.Index(m.queue, j); i >= 0 {
			m.queue = slices.Delete(m.queue, i, i+1)
			delete(m.active, id)
			j.unlock()
		}
		m.mu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("workflow stopped but cancellation could not be retained; preserve effects for reconciliation: %w", err)
		}
		return m.StatusContext(ctx, id)
	}
	m.mu.Unlock()
	r, err := m.StatusContext(ctx, id)
	if err != nil {
		return nil, err
	}
	if !terminal(value.String(r["state"])) {
		return nil, errors.New("run belongs to another plugin server; cancel it through its owning session")
	}
	if r["state"] != "succeeded" && r["state"] != "canceled" {
		// A private question is normally answered while the workflow is stopped.
		// Cancellation must remain available at that point, across sessions,
		// rather than becoming a no-op merely because no native worker is active.
		unlock, err := storage.TryLockExisting(filepath.Join(m.root, id, ".lock"))
		if err != nil {
			return nil, errors.New("workflow acquired another owner; inspect its status before canceling")
		}
		defer unlock()
		path := filepath.Join(m.root, id, "run.json")
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var stopped record
		if err = decodeRecord(data, &stopped); err != nil || stopped.ID != id || !terminal(stopped.State) {
			return nil, errors.New("workflow changed or became unavailable before cancellation")
		}
		if stopped.Lifecycle != 1 || stopped.State == "succeeded" || stopped.State == "canceled" {
			return m.policyPublic(ctx, stopped, true)
		}
		control, err := tasks.OpenWorkflow(m.locations, id, stopped.Input.Directory)
		if err != nil {
			return nil, err
		}
		if err = control.Transition(ctx, "canceled"); err != nil {
			return nil, err
		}
		stopped.State, stopped.Updated = "canceled", time.Now().UTC()
		if err = storage.Write(path, stopped); err != nil {
			return nil, fmt.Errorf("cancellation retained in workflow control but envelope update failed: %w", err)
		}
		return m.policyPublic(ctx, stopped, true)
	}
	return r, nil
}

// Resume continues the original immutable request under the same run/cycle and
// accepted permissions. The ownership lock prevents concurrent or repeated
// resumes from duplicating execution. Recovery never clears native claims.
func (m *Manager) Resume(ctx context.Context, id string, continuation tasks.Continuation) (value.Map, error) {
	return m.resume(ctx, id, continuation, nil)
}

func (m *Manager) resume(ctx context.Context, id string, continuation tasks.Continuation, binding *configurationBinding) (value.Map, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("invalid workflow run id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.ctx.Err() != nil {
		return nil, errors.New("plugin server is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if j := m.active[id]; j != nil {
		if binding != nil {
			return nil, errors.New("configuration workflow is still active")
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		if err := m.checkServiceRecord(ctx, j.r); err != nil {
			return nil, err
		}
		if j.r.PolicyVersion == 1 {
			if _, err := m.retainedPolicies(ctx, j.r); err != nil {
				return nil, err
			}
		}
		if j.r.State == "succeeded" && j.r.Lifecycle == 1 {
			if j.r.Input.ManagedWorkspace {
				if _, err := m.workspaceInput(ctx, id, j.r.Input); err != nil {
					return nil, err
				}
			}
			control, err := tasks.OpenWorkflow(m.locations, id, j.r.Input.Directory)
			if err != nil {
				return nil, err
			}
			live, err := control.RequiresLiveChecks(ctx)
			if err != nil {
				return nil, err
			}
			if live {
				return nil, errors.New("workflow completion is still being retained; resume again after its owner releases to observe current CI and recheck consumed evidence")
			}
		}
		return m.policyPublic(ctx, j.r, true)
	}
	dir := filepath.Join(m.root, id)
	unlock, err := storage.TryLockExisting(filepath.Join(dir, ".lock"))
	if err != nil {
		if storage.LockHeld(err) {
			return nil, errors.New("workflow is owned by another session; inspect its status")
		}
		return nil, fmt.Errorf("workflow %s ownership unavailable; preserve retained state: %w", id, err)
	}
	retained := false
	defer func() {
		if !retained {
			unlock()
		}
	}()
	data, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return nil, errors.New("workflow run not found or unreadable")
	}
	var r record
	if decodeRecord(data, &r) != nil || r.Schema != 1 || r.ID != id || !validState(r.State) {
		return nil, errors.New("damaged workflow run; retain state for recovery")
	}
	if err := m.checkServiceRecord(ctx, r); err != nil {
		return nil, err
	}
	if binding != nil {
		if err = binding.verify(ctx, m.locations, r); err != nil {
			return nil, err
		}
	}
	if r.Lifecycle != 1 {
		if r.State == "succeeded" {
			return m.policyPublic(ctx, r, true)
		}
		return nil, errors.New("legacy workflow has no lifecycle checkpoints; reconcile retained effects before new work")
	}
	if !terminal(r.State) {
		r.State = "interrupted"
	}
	if len(m.queue) == cap(m.queue) {
		return nil, errors.New("workflow queue is full")
	}
	if err = storage.Outside(m.root, r.Input.Directory); err != nil {
		return nil, err
	}
	// Revalidate only the accepted parameters; resume accepts no replacements.
	if _, err = normalize(r.Input); err != nil {
		return nil, err
	}
	if r.Input.ManagedWorkspace {
		if _, err = m.workspaceInput(ctx, id, r.Input); err != nil {
			return nil, err
		}
	}
	control, err := tasks.OpenWorkflow(m.locations, id, r.Input.Directory)
	if err != nil {
		return nil, err
	}
	if r.Input.Skill == "dk-workflows:dk-config" && r.Input.Inputs["action"] == "request" {
		if err = control.InspectPolicies(ctx, func(state value.Map) error {
			if state[configurationCancellation] != nil {
				return errors.New("configuration request was canceled")
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if r.PolicyVersion == 1 {
		if _, err := m.retainedPolicies(ctx, r); err != nil {
			return nil, err
		}
	}
	live, err := control.RequiresLiveChecks(ctx)
	if err != nil {
		return nil, err
	}
	if r.State == "succeeded" && !live {
		return m.policyPublic(ctx, r, true)
	}
	if err = tasks.WorkflowTransition(r.State, "queued"); err != nil && !(r.State == "succeeded" && live) {
		return nil, err
	}
	completed, err := control.Completed(ctx)
	if err != nil {
		return nil, err
	}
	if completed != nil {
		if err = control.ValidateLocalOriginals(ctx, m.locations); err != nil {
			return nil, err
		}
		var stores []*tasks.Store
		if r.Development != nil {
			// Original comparisons and first-draft tasks stay with the repository
			// even after subsequent tasks are admitted against a linked PR.
			original, err := tasks.NewImplementationStore(m.locations, r.Development.Repository, "", r.Input.Directory)
			if err != nil {
				return nil, err
			}
			stores = append(stores, original)
		}
		pr := r.Input.PR
		if r.DevelopmentPR != nil {
			pr = r.DevelopmentPR.URL
		}
		if pr != "" {
			repository := strings.SplitN(strings.TrimPrefix(pr, "https://"), "/pull/", 2)[0]
			store, err := tasks.New(m.locations, repository, pr, r.Input.Directory)
			if err != nil {
				return nil, err
			}
			stores = append(stores, store)
		}
		if len(stores) != 0 {
			if err = control.ValidateManagedOriginals(ctx, stores...); err != nil {
				return nil, err
			}
		}
	}
	if completed != nil && !live {
		result, err := value.Object(completed)
		if err != nil || result["complete"] != true {
			return nil, errors.New("invalid terminal workflow result")
		}
		r.State, r.Error, r.Result, r.Updated = "succeeded", "", result, time.Now().UTC()
		if err = storage.Write(filepath.Join(dir, "run.json"), r); err != nil {
			return nil, err
		}
		return m.policyPublic(ctx, r, true)
	}
	// A previous process may have vanished at any transition. Mark that active
	// envelope interrupted without replaying its in-flight task checkpoints.
	if err = control.Resume(ctx); err != nil {
		return nil, err
	}
	jobCtx, cancel := context.WithCancel(tasks.WithContinuation(m.ctx, continuation))
	r.State, r.Error = "queued", ""
	j := &job{r: r, ctx: jobCtx, cancel: cancel, unlock: unlock}
	if err = m.save(j); err != nil {
		cancel()
		return nil, err
	}
	m.active[id] = j
	retained = true
	m.queue = append(m.queue, j)
	m.available.Signal()
	return m.policyPublic(ctx, r, false)
}
func (m *Manager) List(directory string) ([]value.Map, error) {
	return m.ListContext(context.Background(), directory)
}
func (m *Manager) ListContext(ctx context.Context, directory string) ([]value.Map, error) {
	return m.ListAdmissionContext(ctx, directory, "")
}

// ListAdmissionContext retains the original first-page interface.
func (m *Manager) ListAdmissionContext(ctx context.Context, directory, admissionKey string) ([]value.Map, error) {
	rows, _, err := m.ListPageContext(ctx, directory, admissionKey, "")
	return rows, err
}

// ListPageContext returns at most 20 validated observations. Its cursor names
// the last observed immutable creation-order boundary, never starts/resumes work,
// and works for unkeyed requests after the original response/ID was lost.
func (m *Manager) ListPageContext(ctx context.Context, directory, admissionKey, before string) ([]value.Map, string, error) {
	return m.listPage(ctx, directory, admissionKey, before, 20, nil)
}

func (m *Manager) listPage(ctx context.Context, directory, admissionKey, before string, limit int, filter *ConfigurationFilter) ([]value.Map, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if before != "" && !runID.MatchString(before) {
		return nil, "", errors.New("invalid workflow listing cursor")
	}
	if directory != "" {
		if !filepath.IsAbs(directory) {
			return nil, "", errors.New("directory must be absolute")
		}
		var err error
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			return nil, "", errors.New("checkout directory is unavailable")
		}
	}
	entries, err := os.ReadDir(m.root)
	if errors.Is(err, os.ErrNotExist) && before == "" {
		return []value.Map{}, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	type candidate struct {
		id      string
		created time.Time
	}
	var page []candidate
	for _, e := range entries {
		if !e.IsDir() || !runID.MatchString(e.Name()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		// Read routing fields only. Other checkouts may use a different schema,
		// and their policy locks and live PR observations are unrelated.
		id := e.Name()
		raw, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
		var route struct {
			Created json.RawMessage `json:"created"`
			Input   struct {
				Skill       json.RawMessage `json:"skill"`
				Directory   string          `json:"directory"`
				Development json.RawMessage `json:"development"`
			} `json:"input"`
		}
		var created time.Time
		if errors.Is(err, os.ErrNotExist) {
			if filter != nil {
				continue
			}
			partial, scope, err := m.partialAdmission(ctx, id)
			if err != nil {
				return nil, "", err
			}
			if directory != "" && scope != nil && scope.Directory != "" && scope.Directory != directory {
				continue
			}
			if admissionKey != "" && (scope == nil || scope.Skill != config.DevelopSkill || scope.AdmissionKey != admissionKey) {
				continue
			}
			created = partial["created"].(time.Time)
		} else {
			if err != nil || json.Unmarshal(raw, &route) != nil || route.Input.Directory == "" {
				return nil, "", fmt.Errorf("unreadable retained admission scope %s", id)
			}
			if directory != "" && route.Input.Directory != directory {
				continue
			}
			var skill string
			if json.Unmarshal(route.Input.Skill, &skill) != nil || skill == "" {
				return nil, "", fmt.Errorf("unreadable retained admission scope %s", id)
			}
			if filter != nil {
				if skill != "dk-workflows:dk-config" {
					continue
				}
				var r record
				if decodeRecord(raw, &r) != nil || r.ID != id || !validState(r.State) {
					return nil, "", errors.New("damaged configuration workflow")
				}
				if !filter.matches(r) {
					continue
				}
			}
			if admissionKey != "" {
				if skill != config.DevelopSkill {
					continue
				}
				var dev *DevelopmentOptions
				if json.Unmarshal(route.Input.Development, &dev) != nil || dev == nil {
					return nil, "", errors.New("damaged development admission scope")
				}
				if dev.AdmissionKey != admissionKey {
					continue
				}
			}
			if len(route.Created) > 0 && json.Unmarshal(route.Created, &created) != nil {
				return nil, "", fmt.Errorf("invalid creation time for retained run %s", id)
			}
		}
		page = append(page, candidate{id, created})
	}
	sort.Slice(page, func(i, j int) bool {
		if page[i].created.Equal(page[j].created) {
			return page[i].id > page[j].id
		}
		return page[i].created.After(page[j].created)
	})
	if before != "" {
		index := slices.IndexFunc(page, func(c candidate) bool { return c.id == before })
		if index < 0 {
			return nil, "", errors.New("workflow listing cursor is unavailable or outside the selected scope")
		}
		page = page[index+1:]
	}
	next := ""
	if len(page) > limit {
		page = page[:limit]
		next = page[limit-1].id
	}
	rows := make([]value.Map, 0, len(page))
	for _, c := range page {
		if filter != nil {
			raw, err := os.ReadFile(filepath.Join(m.root, c.id, "run.json"))
			var r record
			if err != nil || decodeRecord(raw, &r) != nil || r.ID != c.id || r.Input.Directory != directory || !filter.matches(r) || !r.Created.Equal(c.created) {
				return nil, "", errors.New("configuration workflow changed during listing")
			}
			rows = append(rows, value.Map{"id": r.ID, "state": r.State, "pr": r.Input.PR, "created": r.Created, "updated": r.Updated})
			continue
		}
		row, err := m.readRun(ctx, c.id, runReadOptions{})
		if err != nil {
			return nil, "", err
		}
		if directory != "" && row["directory"] != "" && row["directory"] != directory {
			return nil, "", errors.New("workflow directory changed during listing")
		}
		delete(row, "result")
		rows = append(rows, row)
	}
	return rows, next, nil
}
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		m.cancel()
		m.available.Signal()
	}
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Keep the immutable accepted checkout in run.json; only the runtime copy gets
// the controller-owned worktree. Restart derives the same capability and path.
func (m *Manager) workspaceInput(ctx context.Context, id string, in Input) (Input, error) {
	identity := value.MustDigest(in)
	if in.Skill == config.DevelopSkill {
		original, err := RetainedDevelopment(m.locations, id)
		if err != nil {
			return in, err
		}
		in.LinkedPR, in.LinkedRepository = original.LinkedPR, original.LinkedRepository
		in.SelectedDevelopment = original.SelectedDevelopment
	}
	effectivePR := in.PR
	if in.Skill == config.DevelopSkill {
		effectivePR = in.LinkedPR
	}
	workspace, err := gitstate.OpenWorkspace(m.locations, id, in.Directory, identity)
	if err != nil {
		return in, err
	}
	info, err := workspace.Recover(ctx, effectivePR != "")
	// An interrupted source application can precede workspace ownership acceptance.
	// Reconcile its original task intent by observation before admission; never
	// create a replacement task, rewrite files or infer ownership from dirt.
	if info.Directory != "" {
		repository, _, resolveErr := github.RepositoryContext(ctx, in.Directory, "", effectivePR, "")
		if resolveErr != nil {
			return in, errors.Join(err, resolveErr)
		}
		var store *tasks.Store
		if effectivePR != "" {
			store, resolveErr = tasks.New(m.locations, repository, effectivePR, info.Directory)
		} else if in.Skill == config.DevelopSkill {
			if in.SelectedDevelopment != nil {
				repository = in.SelectedDevelopment.Repository
			}
			store, resolveErr = tasks.NewImplementationStore(m.locations, repository, "", info.Directory)
		}
		if resolveErr != nil {
			return in, errors.Join(err, resolveErr)
		}
		if store != nil {
			if reconcileErr := gitstate.ReconcileSourceEdits(ctx, store, workspace, info.Directory); reconcileErr != nil {
				return in, errors.Join(err, reconcileErr)
			}
			info, err = workspace.Recover(ctx, effectivePR != "")
		}
	}
	if err != nil {
		return in, err
	}
	if err = workspace.Check(ctx, "admission"); err != nil && in.PR == "" && in.LinkedPR == "" {
		return in, err
	}
	in.WorkspaceSource, in.WorkspaceIdentity = in.Directory, identity
	in.Directory = info.Directory
	return in, nil
}
