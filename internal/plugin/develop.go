package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DevelopmentOptions is original scoped authority, never derived from issue prose.
// LinkPR authorizes only local association, not PR creation or publication.
type DevelopmentOptions struct {
	AdmissionKey       string              `json:"admission_key,omitempty"`
	Issue              string              `json:"issue,omitempty"`
	LinkPR             bool                `json:"link_pr,omitempty"`
	ManageReadiness    bool                `json:"manage_readiness,omitempty"`
	InitialPublication *InitialPublication `json:"initial_publication,omitempty"`
}

// InitialPublication is exact original push/create authority. It never authorizes
// ready, replacement, branch recreation, history rewrite or later publication.
type InitialPublication struct {
	Version int    `json:"version"`
	Base    string `json:"base"`
	Title   string `json:"title"`
	Body    string `json:"body"`
}

func (p *InitialPublication) UnmarshalJSON(raw []byte) error {
	m, err := value.Object(raw)
	if err != nil || len(m) != 4 || !value.Equal(m["version"], 1) {
		return errors.New("exact version1 initial publication authority required")
	}
	base, baseOK := m["base"].(string)
	title, titleOK := m["title"].(string)
	body, bodyOK := m["body"].(string)
	if !baseOK || !titleOK || !bodyOK {
		return errors.New("initial publication base/title/body must be explicit strings")
	}
	parsed := InitialPublication{Version: 1, Base: base, Title: title, Body: body}
	if err := parsed.Validate(); err != nil {
		return err
	}
	*p = parsed
	return nil
}

func (p InitialPublication) Validate() error {
	if p.Version != 1 || p.Base == "" || strings.HasPrefix(p.Base, "-") || strings.ContainsAny(p.Base, "\x00\r\n :~^?*[\\") || !value.Text(p.Title) || strings.ContainsAny(p.Title, "\x00\r\n") || len(p.Title) > 256 || len(p.Body) > 64<<10 {
		return errors.New("initial publication requires version1, exact base, bounded title/body")
	}
	return nil
}

type DevelopmentCriterion struct {
	Text   string `json:"text"`
	Source string `json:"source"`
	Line   int    `json:"line"`
}
type DevelopmentAdmission struct {
	Version       int                    `json:"version"`
	InputDigest   string                 `json:"input_digest"`
	Repository    string                 `json:"repository"`
	Upstream      string                 `json:"upstream"`
	Kind          string                 `json:"kind"`
	Source        string                 `json:"source"`
	SourceVersion string                 `json:"source_version"`
	Title         string                 `json:"title,omitempty"`
	Text          string                 `json:"text"`
	Criteria      []DevelopmentCriterion `json:"criteria"`
	Digest        string                 `json:"digest"`
}
type DevelopmentPR struct {
	Repository string    `json:"repository,omitempty"`
	URL        string    `json:"url"`
	Head       string    `json:"head"`
	Base       string    `json:"base"`
	Observed   time.Time `json:"observed"`
}

var issueURL = regexp.MustCompile(`https://[A-Za-z0-9.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/issues/[1-9][0-9]*`)
var checklistLine = regexp.MustCompile(`^\s*[-*] \[[ xX]\] (.+)$`)

func normalizeDevelopment(in *Input) error {
	if in.Skill != config.DevelopSkill {
		if in.Development != nil {
			return errors.New("development is only valid for dk-develop")
		}
		return nil
	}
	if strings.TrimSpace(in.Request) == "" || in.PR != "" {
		return errors.New("develop requires an original request before a PR exists; use link_development_pr for eventual association")
	}
	if in.Development == nil {
		in.Development = &DevelopmentOptions{}
	}
	if p := in.Development.InitialPublication; p != nil {
		if err := p.Validate(); err != nil {
			return err
		}
		if !in.ManagedWorkspace || !in.Development.LinkPR {
			return errors.New("initial publication requires owned workspace and original link_pr authority")
		}
	}
	if in.Development.ManageReadiness && (!in.ManagedWorkspace || !in.Development.LinkPR) {
		return errors.New("readiness requires an owned workspace and original link_pr authority")
	}
	if len(in.Development.AdmissionKey) > 128 || strings.ContainsAny(in.Development.AdmissionKey, "\x00\r\n") {
		return errors.New("development admission_key must be at most 128 bytes without NUL or line breaks")
	}
	if in.Development.Issue == "" {
		for _, u := range issueURL.FindAllString(in.Request, -1) {
			if in.Development.Issue != "" && in.Development.Issue != u {
				return errors.New("multiple issue targets; supply development.issue")
			}
			in.Development.Issue = u
		}
	}
	if in.Development.Issue != "" {
		if issueURL.FindString(in.Development.Issue) != in.Development.Issue {
			return errors.New("canonical issue URL required")
		}
		repo := strings.SplitN(strings.TrimPrefix(in.Development.Issue, "https://"), "/issues/", 2)[0]
		u, err := url.Parse(in.Development.Issue)
		n, numberErr := strconv.Atoi(strings.SplitN(in.Development.Issue, "/issues/", 2)[1])
		subject, repoErr := tasks.RepositoryIdentity(repo)
		if err != nil || repoErr != nil || numberErr != nil || n <= 0 || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || !strings.EqualFold(value.String(subject["repository"]), repo) {
			return errors.New("canonical issue URL required")
		}
	}
	return nil
}
func (m *Manager) api(repository, directory string) github.API {
	if m.GitHub != nil {
		return m.GitHub(repository, directory)
	}
	return github.CLI{Host: strings.Split(repository, "/")[0], Directory: directory}
}
func criteria(text, source string) []DevelopmentCriterion {
	rows := []DevelopmentCriterion{}
	for i, line := range strings.Split(text, "\n") {
		if match := checklistLine.FindStringSubmatch(line); match != nil {
			rows = append(rows, DevelopmentCriterion{match[1], source, i + 1})
		}
	}
	if len(rows) == 0 {
		rows = append(rows, DevelopmentCriterion{text, source, 1})
	}
	return rows
}
func developmentCriteria(a DevelopmentAdmission) []DevelopmentCriterion {
	if a.Kind == "request" {
		return criteria(a.Text, a.Source)
	}
	if strings.TrimSpace(a.Text) == "" {
		return criteria(a.Title, a.Source+"#title")
	}
	return criteria(a.Text, a.Source+"#body")
}
func admissionDigest(a DevelopmentAdmission) string { a.Digest = ""; return value.MustDigest(a) }

// RequirementEvidence deliberately excludes GitHub's update timestamp. Changes
// to unrelated issue metadata do not repeat paid purpose/approach analysis.
func RequirementEvidence(a DevelopmentAdmission) value.Map {
	return value.Map{"source": a.Source, "title": a.Title, "text": a.Text, "criteria": a.Criteria}
}

// RetainedDevelopment validates the immutable envelope before a runtime uses
// its original authority. It never creates or reconstructs missing admissions.
func RetainedDevelopment(loc storage.Locations, id string) (Input, error) {
	var r record
	if !runID.MatchString(id) {
		return Input{}, errors.New("invalid development ID")
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return Input{}, err
	}
	b, err := os.ReadFile(filepath.Join(root, "plugin-runs", id, "run.json"))
	if err != nil {
		return Input{}, err
	}
	if err = decodeRecord(b, &r); err != nil {
		return Input{}, err
	}
	if r.ID != id || r.Development == nil {
		return Input{}, errors.New("retained development admission required")
	}
	in := r.Input
	in.SelectedDevelopment = r.Development
	in.SelectedValidation = r.ValidationProfile
	if r.DevelopmentPR != nil {
		in.LinkedPR = r.DevelopmentPR.URL
		in.LinkedRepository = r.DevelopmentPR.Repository
	}
	return in, nil
}

// RetainedDevelopmentAuthority follows the original policy digest/control. It
// never re-admits a historical request against newer policy/settings sources.
func RetainedDevelopmentAuthority(ctx context.Context, loc storage.Locations, id string) (Input, error) {
	in, err := RetainedDevelopment(loc, id)
	if err != nil || in.DecisionPolicies == nil {
		return in, err
	}
	manager := Manager{locations: loc}
	root, err := loc.Path("tasks")
	if err != nil {
		return Input{}, err
	}
	manager.root = filepath.Join(root, "plugin-runs")
	record, err := manager.policyRecord(id)
	if err != nil {
		return Input{}, err
	}
	state, err := manager.retainedPolicies(ctx, record)
	if err != nil {
		return Input{}, err
	}
	in.SelectedPolicies = state.Profile
	return in, nil
}

func CurrentDevelopment(ctx context.Context, loc storage.Locations, id string, api github.API) (value.Map, error) {
	in, err := RetainedDevelopment(loc, id)
	if err != nil {
		return nil, err
	}
	m := Manager{locations: loc}
	if api != nil {
		m.GitHub = func(string, string) github.API { return api }
	}
	a, err := m.admitDevelopment(ctx, in, in.SelectedDevelopment.Repository, in.SelectedDevelopment.Upstream)
	if err != nil {
		return nil, err
	}
	return RequirementEvidence(*a), nil
}
func (m *Manager) admitDevelopment(ctx context.Context, in Input, repository, upstream string) (*DevelopmentAdmission, error) {
	if repository == "" {
		return nil, errors.New("develop requires an identifiable repository checkout")
	}
	a := &DevelopmentAdmission{Version: 1, InputDigest: value.MustDigest(in), Repository: repository, Upstream: upstream, Kind: "request", Source: "original-request:" + value.Hash([]byte(in.Request)), Text: in.Request, SourceVersion: value.Hash([]byte(in.Request))}
	if in.Development.Issue != "" {
		issue := in.Development.Issue
		parts := strings.SplitN(strings.TrimPrefix(issue, "https://"), "/issues/", 2)
		if !strings.EqualFold(parts[0], repository) {
			return nil, errors.New("issue repository disagrees with admitted checkout")
		}
		raw, err := m.api(repository, in.Directory).Call(ctx, "GET", "repos/"+strings.SplitN(repository, "/", 2)[1]+"/issues/"+parts[1], nil)
		if err != nil {
			return nil, err
		}
		row := value.Obj(raw)
		if g, bound := servicepolicy.Bound(ctx); bound && g.Issue() != "" {
			if _, err := g.ForIssue(row, g.Issue()); err != nil {
				return nil, err
			}
		}
		number, _ := strconv.Atoi(parts[1])
		bodyRaw, bodyPresent := row["body"]
		body, ok := bodyRaw.(string)
		if bodyPresent && bodyRaw == nil {
			body = ""
			ok = true
		}
		_, versionErr := time.Parse(time.RFC3339, value.String(row["updated_at"]))
		if !bodyPresent || !ok || versionErr != nil || value.Int(row["number"]) != number || !strings.EqualFold(value.String(row["html_url"]), issue) || row["pull_request"] != nil || value.String(row["updated_at"]) == "" || value.String(row["title"]) == "" || len(body) > 1<<20 || strings.ContainsRune(body, 0) {
			return nil, errors.New("incomplete or conflicting GitHub issue source")
		}
		a.Kind, a.Source, a.SourceVersion, a.Title, a.Text = "issue", issue, value.String(row["updated_at"]), value.String(row["title"]), body
	}
	a.Criteria = developmentCriteria(*a)
	a.Digest = admissionDigest(*a)
	return a, nil
}
func validateDevelopmentRecord(r record) error {
	if r.Input.Skill != config.DevelopSkill {
		if r.Development != nil || r.DevelopmentPR != nil || r.Input.Development != nil {
			return errors.New("unexpected development admission")
		}
		return nil
	}
	a := r.Development
	if a == nil || a.Version != 1 || a.Repository == "" || a.InputDigest != value.MustDigest(r.Input) || a.Digest != admissionDigest(*a) || !value.Equal(a.Criteria, developmentCriteria(*a)) {
		return errors.New("missing, damaged or newer development admission; preserve original request")
	}
	if r.Input.Development == nil || a.SourceVersion == "" || a.Source == "" || (a.Kind != "request" && a.Kind != "issue") {
		return errors.New("damaged development source")
	}
	if r.Input.PR != "" {
		return errors.New("development original cannot contain an early PR identity")
	}
	if a.Kind == "request" {
		if r.Input.Development.Issue != "" || a.Text != r.Input.Request || a.SourceVersion != value.Hash([]byte(r.Input.Request)) || a.Source != "original-request:"+a.SourceVersion {
			return errors.New("development source differs from original request")
		}
	} else if a.Source != r.Input.Development.Issue || a.Title == "" {
		return errors.New("development issue source differs from original request")
	}

	if p := r.DevelopmentPR; p != nil {
		if !r.Input.Development.LinkPR || p.Head == "" || p.Base == "" || p.Observed.IsZero() {
			return errors.New("damaged development PR association")
		}
		repository := p.Repository
		if repository == "" {
			repository = a.Repository
		}
		if !strings.HasPrefix(a.Repository, "path:") && repository != a.Repository {
			return errors.New("development association changed original repository")
		}
		if _, err := tasks.Identity(repository, p.URL); err != nil {
			return err
		}
	}
	return nil
}

// findDevelopment deliberately examines all records, not the newest status page.
// The admission lock is held through the durable run write; no reservation/index
// can get ahead of the actual accepted request after an uncertain response.
func (m *Manager) findDevelopment(ctx context.Context, in Input) (value.Map, error) {
	entries, err := os.ReadDir(m.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !runID.MatchString(entry.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.root, entry.Name(), "run.json"))
		if errors.Is(err, os.ErrNotExist) {
			_, scope, scopeErr := m.partialAdmission(ctx, entry.Name())
			if scopeErr != nil {
				return nil, scopeErr
			}
			if scope == nil {
				return nil, fmt.Errorf("workflow admission %s has no accepted envelope or proven scope; reconcile retained history before new admission", entry.Name())
			}
			if scope != nil && scope.Directory == in.Directory && (scope.Skill == "" || scope.Skill == config.DevelopSkill) {
				if scope.Version == 0 || scope.InputDigest == "" || scope.InputDigest == value.MustDigest(in) || (in.Development.AdmissionKey != "" && scope.AdmissionKey == in.Development.AdmissionKey) {
					return nil, fmt.Errorf("workflow admission %s has no accepted envelope; reconcile retained preparation before submitting this intent", entry.Name())
				}
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("unreadable prior admission %s; inspect retained state before submitting", entry.Name())
		}
		var route struct {
			Input struct {
				Skill     string `json:"skill"`
				Directory string `json:"directory"`
			} `json:"input"`
		}
		if json.Unmarshal(b, &route) != nil || route.Input.Skill == "" || route.Input.Directory == "" {
			return nil, errors.New("unreadable prior admission scope; inspect retained state")
		}
		if route.Input.Skill != config.DevelopSkill || route.Input.Directory != in.Directory {
			continue
		}
		var r record
		if err = decodeRecord(b, &r); err != nil {
			return nil, fmt.Errorf("damaged prior admission %s: %w", entry.Name(), err)
		}
		if r.Development != nil {
			if in.Development.AdmissionKey != "" && r.Input.Directory == in.Directory && r.Input.Development.AdmissionKey == in.Development.AdmissionKey && r.Development.InputDigest != value.MustDigest(in) {
				return nil, errors.New("development admission_key already binds different instructions or permissions; inspect the original request")
			}
			if r.Development.InputDigest == value.MustDigest(in) {
				if err := m.checkServiceRecord(ctx, r); err != nil {
					return nil, err
				}
				return m.StatusContext(ctx, r.ID)
			}
		}
	}
	return nil, nil
}

// developmentRepository permits a one-time, explicit local association from an
// originally originless checkout. An unrelated current origin/upstream or a
// changed bound repository cannot acquire that authorization by implication.
func developmentRepository(a DevelopmentAdmission, p *DevelopmentPR, current, upstream, explicit string) (string, error) {
	if upstream != a.Upstream {
		return "", errors.New("development upstream scope changed")
	}
	if !strings.HasPrefix(a.Repository, "path:") {
		if current != a.Repository || (explicit != "" && explicit != a.Repository) || (p != nil && p.Repository != "" && p.Repository != a.Repository) {
			return "", errors.New("development repository scope changed")
		}
		return a.Repository, nil
	}
	if p == nil && explicit == "" {
		if current == a.Repository {
			return a.Repository, nil
		}
		return "", errors.New("originless development request needs an explicit repository binding with its actual PR link")
	}
	bound := explicit
	if p != nil {
		bound = p.Repository
		if explicit != "" && explicit != bound {
			return "", errors.New("development repository is already bound; replacement requires a new authorized request")
		}
	}
	subject, err := tasks.RepositoryIdentity(bound)
	if err != nil || value.String(subject["repository"]) != bound {
		return "", errors.New("explicit canonical repository binding required for originless development request")
	}
	if current != a.Repository && current != bound {
		return "", errors.New("current origin disagrees with the authorized development repository binding")
	}
	return bound, nil
}
func (m *Manager) runDevelopment(ctx context.Context, id string, in Input) (value.Map, error) {
	a := in.SelectedDevelopment
	sourceDirectory := in.Directory
	if in.WorkspaceSource != "" {
		sourceDirectory = in.WorkspaceSource
	}
	repository, upstream, err := github.RepositoryContext(ctx, sourceDirectory, "", "", "")
	if err != nil {
		return nil, err
	}
	var association *DevelopmentPR
	if in.LinkedPR != "" {
		association = &DevelopmentPR{URL: in.LinkedPR, Repository: in.LinkedRepository}
	}
	repository, err = developmentRepository(*a, association, repository, upstream, "")
	if err != nil {
		return nil, err
	}
	control, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err != nil {
		return nil, err
	}
	// The identity intentionally excludes the later PR association. No task or
	// historical assignment is renamed when a real PR becomes available.
	if err = control.Admit(ctx, value.MustDigest(value.Map{"input": in, "admission": a.Digest})); err != nil {
		return nil, err
	}
	report := value.Map{"workflow_state": "blocked", "request_id": id, "pr": in.LinkedPR, "prerequisite": "dk-workflows:dk-issue-alternatives", "reason": "development request admitted; this transport has no native prerequisite runner"}
	if in.SelectedPolicies != nil {
		if gateErr := policies.CheckAdmission(ctx, control, in.SelectedPolicies, policies.Resolver{Locations: m.locations, Repository: a.Repository, Upstream: a.Upstream, Directory: in.Directory}, policies.Context{Task: id, Paths: []string{}, ChangeKinds: []string{}}); gateErr != nil {
			report["reason"] = gateErr.Error()
			report["prerequisite"] = "decision-policy"
		}
	}
	if report["prerequisite"] == "dk-workflows:dk-issue-alternatives" {
		scopes := []string{a.Repository}
		if repository != a.Repository {
			scopes = append(scopes, repository)
		}
		for _, scope := range scopes {
			setup, setupErr := (config.Loader{Locations: m.locations}).InspectGoverningSetup(ctx, in.Directory, scope, a.Upstream, in.Validation)
			if setupErr != nil {
				return nil, setupErr
			}
			if !setup.Complete {
				report["reason"] = "repository setup has unresolved requirements"
				report["prerequisite"] = "setup"
				report["unresolved"] = setup.Unresolved
				break
			}
		}
	}
	if in.LinkedPR != "" {
		if err = CheckDevelopmentIterationStop(ctx, control, id, in); err != nil {
			return nil, err
		}
	} else if in.Development.InitialPublication != nil {
		if err = CheckInitialPublicationStop(ctx, control, id, in.Development.InitialPublication); err != nil {
			return nil, err
		}
	}
	setupReconciliation := report["prerequisite"] == "setup" && in.LinkedPR != "" && in.Development.ManageReadiness
	if in.LinkedPR != "" && (report["prerequisite"] == "dk-workflows:dk-issue-alternatives" || setupReconciliation) {
		if _, err = github.ObserveLifecycle(ctx, m.api(repository, in.Directory), repository, in.LinkedPR); err != nil {
			if in.Development.InitialPublication != nil && !DevelopmentIterationTerminal(err) {
				// The native exact-ref read distinguishes a previously observed deletion
				// from unavailable GitHub metadata. Failure remains uncertainty.
				remote := "https://" + repository + ".git"
				branch := "refs/heads/dk-workflows/" + id
				raw, readErr := tasks.ControllerGit(ctx, in.Directory, "", nil, "ls-remote", "--heads", remote, branch)
				if readErr == nil && len(strings.TrimSpace(string(raw))) == 0 {
					err = &github.LifecycleError{Code: "branch_deleted", Recovery: "original observed branch cannot be recreated", Err: err}
				}
			}
			return nil, DevelopmentIterationStop(ctx, control, id, in, err)
		}
	}
	if report["prerequisite"] == "dk-workflows:dk-issue-alternatives" && m.DevelopmentRunner != nil {
		result, runErr := m.DevelopmentRunner(ctx, id, in)
		if result != nil {
			report := value.Obj(result["report"])
			if report != nil {
				if report["pr"] == nil {
					report["pr"] = in.LinkedPR
				}
				report["request_id"] = id
			}
		}
		return result, runErr
	}
	var reconcileErr error
	if setupReconciliation && m.DevelopmentRunner != nil {
		_, reconcileErr = m.DevelopmentRunner(context.WithValue(ctx, developmentSetupBlockedKey{}, true), id, in)
		report["ready"] = false
	}
	err = control.Transition(ctx, "blocked")
	return value.Map{"complete": false, "report": report}, errors.Join(reconcileErr, err)
}

func (m *Manager) answerDevelopment(ctx context.Context, id string, a policies.Answer) (value.Map, error) {
	in, err := RetainedDevelopment(m.locations, id)
	if err != nil {
		return nil, err
	}
	repository, upstream, err := github.RepositoryContext(ctx, in.Directory, "", "", "")
	if err != nil {
		return nil, err
	}
	var bound *DevelopmentPR
	if in.LinkedPR != "" {
		bound = &DevelopmentPR{Repository: in.LinkedRepository, URL: in.LinkedPR}
	}
	if _, err = developmentRepository(*in.SelectedDevelopment, bound, repository, upstream, ""); err != nil {
		return nil, err
	}
	current, err := CurrentDevelopment(ctx, m.locations, id, m.api(in.SelectedDevelopment.Repository, in.Directory))
	if err != nil {
		return nil, err
	}
	w, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err != nil {
		return nil, err
	}
	if err = alternatives.AnswerSelection(ctx, w, value.MustDigest(current), a); err != nil {
		return nil, err
	}
	return m.StatusContext(ctx, id)
}

// LinkDevelopmentPR changes local association only, under the same ownership lock
// used by resume. GitHub is read twice through the existing lifecycle observer.
// There is no PR creation/mutation and no task manifest relocation.
func (m *Manager) LinkDevelopmentPR(ctx context.Context, id, pr string) (value.Map, error) {
	return m.LinkDevelopmentPRToRepository(ctx, id, pr, "")
}

// LinkDevelopmentPRToRepository requires an explicit canonical binding when the
// original admission knew only its physical checkout. The original admission,
// policy/validation subjects and task history are never rewritten.
func (m *Manager) LinkDevelopmentPRToRepository(ctx context.Context, id, pr, explicitRepository string) (value.Map, error) {
	if !runID.MatchString(id) {
		return nil, errors.New("invalid workflow run id")
	}
	unlock, err := storage.TryLockExisting(filepath.Join(m.root, id, ".lock"))
	if err != nil {
		if storage.LockHeld(err) {
			return nil, errors.New("workflow is owned; wait for terminal status before linking")
		}
		return nil, fmt.Errorf("workflow %s ownership unavailable; preserve retained state: %w", id, err)
	}
	defer unlock()
	b, err := os.ReadFile(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		return nil, err
	}
	var r record
	if err = decodeRecord(b, &r); err != nil || r.ID != id || r.Schema != 1 || !validState(r.State) {
		return nil, errors.New("damaged retained workflow")
	}
	if err := m.checkServiceRecord(ctx, r); err != nil {
		return nil, err
	}
	if r.Development == nil || !r.Input.Development.LinkPR {
		return nil, errors.New("original development request did not authorize PR association")
	}
	if !terminal(r.State) {
		return nil, errors.New("inspect interrupted workflow before linking")
	}
	if r.State == "canceled" {
		return nil, errors.New("workflow canceled; explicit resume is required before association")
	}
	control, err := tasks.OpenWorkflow(m.locations, id, r.Input.Directory)
	if err != nil {
		return nil, err
	}
	if err = control.InspectPolicies(ctx, func(state value.Map) error {
		if state["state"] == "canceled" {
			return errors.New("whole-workflow stop prevents association")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if initial := r.Input.Development.InitialPublication; initial != nil {
		if err := CheckInitialPublicationStop(ctx, control, id, initial); err != nil {
			return nil, err
		}
	}
	repository, upstream, err := github.RepositoryContext(ctx, r.Input.Directory, "", "", "")
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Development.Repository, "path:") && r.DevelopmentPR == nil && explicitRepository == "" {
		return nil, errors.New("explicit canonical repository binding required for originless development request")
	}
	repository, err = developmentRepository(*r.Development, r.DevelopmentPR, repository, upstream, explicitRepository)
	if err != nil {
		return nil, err
	}
	subject, identityErr := tasks.Identity(repository, pr)
	if identityErr != nil {
		return nil, identityErr
	}
	pr = value.String(subject["pr"])
	if r.DevelopmentPR != nil && r.DevelopmentPR.URL != pr {
		return nil, errors.New("request already linked; replacement requires a new authorized request")
	}

	if r.PolicyVersion == 1 {
		state, policyErr := m.retainedPolicies(ctx, r)
		if policyErr != nil {
			return nil, policyErr
		}
		if policyErr = policies.CheckAdmission(ctx, control, state.Profile, policies.Resolver{Locations: m.locations, Repository: r.Development.Repository, Upstream: r.Development.Upstream, Directory: r.Input.Directory}, policies.Context{Task: id, Paths: []string{}, ChangeKinds: []string{}}); policyErr != nil {
			return nil, policyErr
		}
	}
	pin, err := github.ObserveLifecycle(ctx, m.api(repository, r.Input.Directory), repository, pr)
	if err != nil {
		return nil, err
	}
	store, err := tasks.New(m.locations, repository, pr, r.Input.Directory)
	if err != nil {
		return nil, err
	}
	// Bind before saving the receipt: competing development requests cannot both
	// claim this PR. A lost local receipt reconciles to this same retained ID.
	if err = store.BindDevelopment(ctx, id, r.Development.Repository); err != nil {
		return nil, err
	}
	if r.DevelopmentPR == nil {
		r.DevelopmentPR = &DevelopmentPR{Repository: repository, URL: pin.Pull.URL, Head: pin.Pull.Head, Base: pin.Pull.Base, Observed: time.Now().UTC()}
		r.Updated = time.Now().UTC()
		if err = storage.Write(filepath.Join(m.root, id, "run.json"), r); err != nil {
			return nil, err
		}
	}
	return m.public(ctx, r, true), nil
}

func DevelopmentSchema() value.Map {
	return value.Map{"type": "object", "properties": value.Map{"admission_key": value.Map{"type": "string", "maxLength": 128}, "issue": value.Map{"type": "string"}, "link_pr": value.Map{"type": "boolean"}, "manage_readiness": value.Map{"type": "boolean"}, "initial_publication": value.Map{"type": "object", "properties": value.Map{"version": value.Map{"type": "integer", "enum": []any{1}}, "base": value.Map{"type": "string"}, "title": value.Map{"type": "string", "maxLength": 256}, "body": value.Map{"type": "string", "maxLength": 65536}}, "required": []any{"version", "base", "title", "body"}, "additionalProperties": false}}, "additionalProperties": false}
}
