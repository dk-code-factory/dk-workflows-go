package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type flakeRunRef struct {
	Run     int `json:"run"`
	Attempt int `json:"attempt"`
	Job     int `json:"job"`
}

type flakeDeclaration struct {
	Workflow  string                  `json:"workflow"`
	Job       string                  `json:"job"`
	Test      string                  `json:"test"`
	Signature string                  `json:"signature"`
	Revisions []string                `json:"revisions,omitempty"`
	Version   *decisions.FlakeVersion `json:"version,omitempty"`
	Flaky     *bool                   `json:"flaky,omitempty"`
	Failure   flakeRunRef             `json:"failure"`
	Pass      *flakeRunRef            `json:"pass,omitempty"`
}

type flakeCollector struct {
	api        github.API
	repository string
	repo       string
	maxJobs    int
	now        time.Time
	jobs       map[flakeRunRef]flakeJobRead
	issues     map[int]flakeIssueRead
	versions   map[[3]string]flakeVersionRead
}

type flakeJobRead struct {
	job github.FlakeJob
	err error
}

type flakeIssueRead struct {
	data         value.Map
	declarations []flakeDeclaration
	err          error
}

type flakeVersionRead struct {
	version string
	digest  string
	err     error
}

func newFlakeCollector(api github.API, repository string, maxJobs int) (*flakeCollector, error) {
	repository = strings.ToLower(strings.TrimPrefix(repository, "remote:"))
	host, repo, ok := strings.Cut(repository, "/")
	root, err := github.RemoteIdentity("https://" + repository + ".git")
	if api == nil || !ok || host == "" || err != nil || root != repository || maxJobs <= 0 {
		return nil, errors.New("flake evidence requires a canonical GitHub repository and bounded native reads")
	}
	return &flakeCollector{api: api, repository: repository, repo: repo, maxJobs: maxJobs, now: time.Now().UTC(),
		jobs: map[flakeRunRef]flakeJobRead{}, issues: map[int]flakeIssueRead{}, versions: map[[3]string]flakeVersionRead{}}, nil
}

func (c *flakeCollector) job(ctx context.Context, ref flakeRunRef) (github.FlakeJob, error) {
	if read, ok := c.jobs[ref]; ok {
		return read.job, read.err
	}
	if len(c.jobs) >= c.maxJobs {
		return github.FlakeJob{}, errors.New("flake attempt job limit reached")
	}
	job, err := github.FlakeAttempt(ctx, c.api, c.repo, ref.Run, ref.Attempt, ref.Job)
	c.jobs[ref] = flakeJobRead{job, err}
	return job, err
}

func (c *flakeCollector) issueEndpoint(n int) string {
	return fmt.Sprintf("repos/%s/issues/%d", c.repo, n)
}

func (c *flakeCollector) issue(ctx context.Context, n int) flakeIssueRead {
	if existing, ok := c.issues[n]; ok {
		return existing
	}
	raw, err := c.api.Call(ctx, "GET", c.issueEndpoint(n), nil)
	m := value.Obj(raw)
	ref := "https://" + c.repository + "/issues/" + strconv.Itoa(n)
	if err == nil && (n <= 0 || !value.Equal(m["number"], n) || !strings.EqualFold(value.String(m["html_url"]), ref) ||
		m["pull_request"] != nil || m["state"] != "open" || !value.Text(m["updated_at"]) || !value.Text(m["created_at"]) ||
		value.Int(value.Obj(m["user"])["id"]) <= 0) {
		err = errors.New("original same-repository issue unavailable, closed, or ambiguous")
	}
	var declarations []flakeDeclaration
	if err == nil {
		declarations, err = decodeFlakeDeclarations(value.String(m["body"]))
	}
	result := flakeIssueRead{data: m, declarations: declarations, err: err}
	c.issues[n] = result
	return result
}

// Only bounded standalone fenced JSON declarations are admissible. Issue prose
// does not supply a scope, current test result, or permission.
func decodeFlakeDeclarations(body string) ([]flakeDeclaration, error) {
	if len(body) > 64<<10 {
		return nil, errors.New("flake issue body exceeds limit")
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var out []flakeDeclaration
	for i := 0; i < len(lines); i++ {
		if lines[i] != "```dk-flaky" {
			continue
		}
		end := i + 1
		for end < len(lines) && lines[end] != "```" {
			end++
		}
		if len(out) >= 16 || end == len(lines) {
			return nil, errors.New("incomplete or oversized flake declaration list")
		}
		raw := strings.Join(lines[i+1:end], "\n")
		var d flakeDeclaration
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if len(raw) > 8<<10 || decoder.Decode(&d) != nil || decoder.Decode(new(any)) != io.EOF ||
			!value.Text(d.Test) || len(d.Test) > 512 || len(d.Job) > 512 {
			return nil, errors.New("malformed flake declaration")
		}
		if slices.ContainsFunc(out, func(e flakeDeclaration) bool {
			return d.Workflow == e.Workflow && d.Job == e.Job && d.Test == e.Test && d.Signature == e.Signature
		}) {
			return nil, errors.New("ambiguous duplicate flake declaration")
		}
		out = append(out, d)
		i = end
	}
	return out, nil
}

func (c *flakeCollector) readVersion(ctx context.Context, repo, head, name string) flakeVersionRead {
	key := [3]string{repo, head, name}
	if read, ok := c.versions[key]; ok {
		return read
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	endpoint := "repos/" + repo + "/contents/" + strings.Join(parts, "/") + "?ref=" + head
	raw, err := c.api.Call(ctx, "GET", endpoint, nil)
	m := value.Obj(raw)
	read := flakeVersionRead{err: err}
	if err == nil {
		data, decodeErr := base64.StdEncoding.DecodeString(value.String(m["content"]))
		version := strings.TrimSpace(string(data))
		if decodeErr != nil || m["type"] != "file" || m["path"] != name || m["encoding"] != "base64" || !value.Equal(m["size"], len(data)) ||
			len(data) > 256 || version == "" || strings.ContainsAny(version, "\r\n\x00") {
			read.err = errors.New("affected version file unavailable or not a bounded single version")
		} else {
			read.version, read.digest = version, value.Hash(data)
		}
	}
	c.versions[key] = read
	return read
}

func (c *flakeCollector) applies(ctx context.Context, e decisions.FlakeEvidence, repo, head string) (value.Map, error) {
	if len(e.Revisions) != 0 && !slices.Contains(e.Revisions, head) {
		return nil, errors.New("flake evidence does not cover this commit")
	}
	if e.Version == nil {
		return value.Map{"head": head, "source_repository": repo}, nil
	}
	read := c.readVersion(ctx, repo, head, e.Version.Path)
	if read.err != nil || !slices.Contains(e.Version.Values, read.version) {
		return nil, errors.Join(read.err, errors.New("flake evidence does not cover this version"))
	}
	return value.Map{"head": head, "source_repository": repo, "version": read.version, "path": e.Version.Path, "sha256": read.digest}, nil
}

func (c *flakeCollector) exactFlakeRun(ctx context.Context, job github.FlakeJob, d flakeDeclaration, outcome string) (decisions.FlakeRun, error) {
	if job.Workflow != d.Workflow || job.Job != d.Job || outcome == "fail" && job.Conclusion != "failure" || outcome == "pass" && job.Conclusion != "success" {
		return decisions.FlakeRun{}, errors.New("flake supporting workflow, job, or conclusion differs")
	}
	var selected decisions.FlakeRun
	for _, step := range job.Steps {
		report, digest, err := c.namedTests(ctx, job, step, d.Test)
		if err != nil {
			if outcome == "fail" {
				return decisions.FlakeRun{}, err
			}
			continue
		}
		for _, test := range report {
			if test.Test != d.Test || test.Outcome != outcome || outcome == "fail" && test.Signature != d.Signature {
				continue
			}
			if selected.Step != 0 {
				return decisions.FlakeRun{}, errors.New("flake test appears in several supporting steps")
			}
			selected = flakeRunProof(job, step, digest)
		}
	}
	if selected.Step == 0 {
		return selected, errors.New("named test outcome absent from supporting attempt")
	}
	return selected, nil
}

func flakeRunProof(job github.FlakeJob, step github.FlakeStep, digest string) decisions.FlakeRun {
	return decisions.FlakeRun{Run: job.Run, Attempt: job.Attempt, Job: job.JobID, Step: step.Number,
		Head: job.Head, Repository: job.HeadRepository, LogDigest: digest, CompletedAt: job.CompletedAt}
}

func flakeMaintainer(issue value.Map) bool {
	return slices.Contains([]string{"OWNER", "MEMBER", "COLLABORATOR"}, value.String(issue["author_association"]))
}

func (c *flakeCollector) prove(ctx context.Context, issue int, d flakeDeclaration, raw value.Map) (decisions.FlakeEvidence, error) {
	if d.Flaky != nil && !*d.Flaky {
		return decisions.FlakeEvidence{}, errors.New("issue explicitly withdraws the named flake")
	}
	failJob, err := c.job(ctx, d.Failure)
	if err != nil {
		return decisions.FlakeEvidence{}, err
	}
	failure, err := c.exactFlakeRun(ctx, failJob, d, "fail")
	e := decisions.FlakeEvidence{Workflow: d.Workflow, WorkflowID: failJob.WorkflowID, Job: d.Job, Signature: d.Signature,
		Issue: issue, Revisions: d.Revisions, Version: d.Version, Failure: failure}
	if err != nil {
		return e, err
	}
	if d.Pass != nil {
		pass, err := c.job(ctx, *d.Pass)
		if err != nil {
			return e, err
		}
		r, err := c.exactFlakeRun(ctx, pass, d, "pass")
		if err != nil || pass.WorkflowID != failJob.WorkflowID {
			return e, errors.Join(err, errors.New("supporting pass workflow identity changed"))
		}
		e.Pass = &r
	} else if d.Flaky == nil || !flakeMaintainer(raw) {
		return e, errors.New("flake needs an affirmative maintainer declaration or named same-commit pass evidence")
	}
	if err := e.Validate(); err != nil {
		return e, err
	}
	_, err = c.applies(ctx, e, failure.Repository, failure.Head)
	return e, err
}

func flakeScopeClause(proof decisions.FlakeEvidence) decisions.Clause {
	clause := decisions.Clause{RepositoryWide: true}
	if proof.Version != nil {
		clause.Versions = proof.Version.Values
	}
	return clause
}

// CI verifies revision and version scope from the issue and the Actions job.
// Only that scope may contribute a classification or a live withdrawal. The
// store separately filters PR overlays.
func supportedFlakeScope(k decisions.Knowledge) bool {
	return k.Flake != nil && k.Flake.Evidence != nil && k.MergeCommit == "" && len(k.Scope.Clauses) == 1 &&
		value.Equal(k.Scope.Clauses[0], flakeScopeClause(*k.Flake.Evidence))
}

var errFlakeScopeCollision = errors.New("flake evidence identity is unavailable in the discovery scope")

type flakeDiscoveryStore interface {
	Read(string) (decisions.Catalog, error)
	Capture(context.Context, decisions.Source, []byte) (decisions.Source, error)
	PutKnowledge(context.Context, string, decisions.Knowledge) (decisions.Catalog, error)
}

func flakeHistoryOverlay(history []json.RawMessage) (string, error) {
	if len(history) == 0 {
		return "", nil
	}
	// Inspect routing metadata before decoding any retained evidence.
	var route struct {
		OverlayPR string `json:"overlay_pr"`
	}
	err := json.Unmarshal(history[len(history)-1], &route)
	return route.OverlayPR, err
}

func flakeDiscoveryRoute(catalog decisions.Catalog, key, selectedPR string) (id, overlay string, err error) {
	id = "flake-" + key
	overlay, err = flakeHistoryOverlay(catalog.Knowledge[id])
	if err != nil || overlay == "" || overlay == selectedPR {
		return id, overlay, err
	}
	id = "flake-repository-" + key
	overlay, err = flakeHistoryOverlay(catalog.Knowledge[id])
	if err != nil {
		return "", "", err
	}
	if overlay != "" {
		return "", "", errFlakeScopeCollision
	}
	return id, "", nil
}

func flakeEvidenceKey(test string, proof decisions.FlakeEvidence) string {
	return value.MustDigest([]any{proof.Issue, proof.Workflow, proof.Job, test, proof.Signature})[:32]
}

func (c *flakeCollector) persist(ctx context.Context, store flakeDiscoveryStore, selectedPR string, d flakeDeclaration, proof decisions.FlakeEvidence, issue value.Map, freshFor time.Duration) (decisions.Knowledge, error) {
	raw, err := value.Canonical(issue)
	if err != nil || len(raw) > 128<<10 {
		return decisions.Knowledge{}, errors.Join(err, errors.New("original flake issue exceeds evidence limit"))
	}
	endpoint := c.issueEndpoint(proof.Issue)
	digest := value.Hash(raw)
	sid := "flake-issue-" + value.MustDigest([]any{endpoint, digest})[:32]
	key := flakeEvidenceKey(d.Test, proof)
	source := decisions.Source{ID: sid, Kind: "comment", Endpoint: endpoint, URL: value.String(issue["html_url"]), Author: fmt.Sprintf("github:%d", value.Int(value.Obj(issue["user"])["id"])),
		CreatedAt: value.String(issue["created_at"]), UpdatedAt: value.String(issue["updated_at"]), CheckedAt: c.now.Format(time.RFC3339)}
	catalog, err := store.Read("")
	if err != nil {
		return decisions.Knowledge{}, err
	}
	if old := catalog.Sources[sid]; old.SHA256 != digest {
		if _, _, err = flakeDiscoveryRoute(catalog, key, selectedPR); err != nil {
			return decisions.Knowledge{}, err
		}
		if _, err = store.Capture(ctx, source, raw); err != nil {
			return decisions.Knowledge{}, err
		}
	}
	for range 4 {
		catalog, err = store.Read("")
		if err != nil {
			return decisions.Knowledge{}, err
		}
		id, overlay, err := flakeDiscoveryRoute(catalog, key, selectedPR)
		if err != nil {
			return decisions.Knowledge{}, err
		}
		old := catalog.Knowledge[id]
		if len(old) != 0 {
			last, err := decisions.DecodeKnowledge(old[len(old)-1])
			if err != nil {
				return decisions.Knowledge{}, err
			}
			expiry, err := time.Parse(time.RFC3339, last.Freshness.ValidUntil)
			if last.Flake == nil || last.Flake.Evidence == nil || flakeEvidenceKey(last.Flake.Test, *last.Flake.Evidence) != key {
				return decisions.Knowledge{}, errFlakeScopeCollision
			}
			encoded, _ := value.Canonical(last.Flake.Evidence)
			current, _ := value.Canonical(proof)
			if err == nil && supportedFlakeScope(last) && c.now.Add(freshFor/2).Before(expiry) && slices.Equal(last.Sources, []string{sid}) && bytes.Equal(encoded, current) {
				return last, nil
			}
		}
		record := decisions.Knowledge{ID: id, Revision: len(old) + 1, Kind: "flaky-test", Summary: "Scoped named-test flake evidence",
			Scope:     decisions.Scope{Statement: "Same repository, workflow, job, named test, signature and affected source", Clauses: []decisions.Clause{flakeScopeClause(proof)}},
			OverlayPR: overlay,
			Sources:   []string{sid}, Freshness: decisions.KnowledgeFreshness{ObservedAt: c.now.Format(time.RFC3339),
				ValidUntil: c.now.Add(freshFor).Format(time.RFC3339), Basis: "Open issue and exact original Actions attempt logs verified"},
			Flake: &decisions.FlakeKnowledge{Test: d.Test, Environment: proof.Workflow + " / " + proof.Job,
				Observation: "Named failure observed in the recorded Actions job", Evidence: &proof}}
		snapshot := decisions.Snapshot(catalog)
		if updated, err := store.PutKnowledge(ctx, snapshot, record); err == nil {
			return record, nil
		} else if decisions.Snapshot(updated) == snapshot {
			return decisions.Knowledge{}, err
		}
	}
	return decisions.Knowledge{}, errors.New("flake catalog changed repeatedly")
}
