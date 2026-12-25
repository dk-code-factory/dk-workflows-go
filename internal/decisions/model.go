// Package decisions owns private, sourced repository constraints. Evidence
// locations and applicability are deliberately different types.
package decisions

import (
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"path"
	"reflect"
	"regexp"
	"strings"
	"time"
)

const Contract = 1
const PageBytes = 8 * 1024
const TargetContext = 48 * 1024
const MaxContext = 60 * 1024

type Area struct {
	ID           string   `json:"id"`
	Revision     int      `json:"revision"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Aliases      []string `json:"aliases,omitempty"`
	Includes     []string `json:"includes"`
	ConfusedWith []string `json:"commonly_confused_behavior"`
	Anchors      []string `json:"anchors,omitempty"`
	Related      []string `json:"related,omitempty"`
}
type AreaRef struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
}
type Selector struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

// Selectors within a dimension are alternatives; all nonempty dimensions in a
// clause must hold. Clauses are alternatives. Area membership needs a separate
// task assertion and never makes a candidate an applicable commitment by itself.
type Clause struct {
	RepositoryWide     bool       `json:"repository_wide,omitempty"`
	Paths              []Selector `json:"paths,omitempty"`
	Areas              []AreaRef  `json:"areas,omitempty"`
	Conditions         []string   `json:"conditions,omitempty"`
	Exclusions         []Selector `json:"exclusions,omitempty"`
	ExcludedConditions []string   `json:"excluded_conditions,omitempty"`
	Branches           []string   `json:"branches,omitempty"`
	Versions           []string   `json:"versions,omitempty"`
}
type Scope struct {
	Statement string   `json:"statement"`
	Clauses   []Clause `json:"clauses"`
}
type Source struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"` // code, comment, agreement, maintainer, user
	URL            string `json:"url,omitempty"`
	CommentID      string `json:"comment_id,omitempty"`
	Endpoint       string `json:"endpoint,omitempty"`
	Commit         string `json:"commit,omitempty"`
	Path           string `json:"path,omitempty"`
	Start          int    `json:"start,omitempty"`
	End            int    `json:"end,omitempty"`
	SHA256         string `json:"sha256"` // immutable captured bytes, paged separately
	Author         string `json:"author"`
	CreatedAt      string `json:"created_at,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	CommitAuthorAt string `json:"commit_author_at,omitempty"`
	CommitterAt    string `json:"commit_committer_at,omitempty"`
	IntegratedAt   string `json:"commit_integration_at,omitempty"`
	MergedAt       string `json:"merged_at,omitempty"`
	AttestedAt     string `json:"attested_at,omitempty"`
	Attestation    string `json:"attestation,omitempty"`
	CheckedAt      string `json:"checked_at"`
	Stale          bool   `json:"stale,omitempty"`
	ReplacedBy     string `json:"replaced_by,omitempty"`
}
type Decision struct {
	ID                   string   `json:"id"`
	Revision             int      `json:"revision"`
	Constraint           string   `json:"constraint"`
	Rationale            string   `json:"rationale"`
	UnsafeSimplification string   `json:"unsafe_simplification"`
	Consequence          string   `json:"consequence"`
	Scope                Scope    `json:"scope"`
	Status               string   `json:"status"`
	Sources              []string `json:"sources"`
	Counterevidence      []string `json:"counterevidence,omitempty"`
	HistoricalSources    []string `json:"historical_sources,omitempty"`
	DecisionDate         string   `json:"decision_date,omitempty"`
	DateSource           string   `json:"date_source,omitempty"`
	DiscoveredAt         string   `json:"discovered_at"`
	VerifiedAt           string   `json:"verified_at,omitempty"`
	Verification         string   `json:"verification,omitempty"`
	Supersedes           []string `json:"supersedes,omitempty"`
	SupersessionSource   string   `json:"supersession_source,omitempty"`
	SupersessionQuote    string   `json:"supersession_quote,omitempty"`
	Conflicts            []string `json:"conflicts,omitempty"`
	OverlayPR            string   `json:"overlay_pr,omitempty"`
	MergeCommit          string   `json:"merge_commit,omitempty"`
	RevisionSource       string   `json:"revision_source,omitempty"`
	RevisionQuote        string   `json:"revision_quote,omitempty"`
}
type Policy struct {
	Kinds   []string `json:"kinds"`
	Authors []string `json:"authors,omitempty"`
}

func DefaultPolicy() Policy { return Policy{Kinds: []string{"agreement", "maintainer", "user"}} }

type Interval struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Blob        string `json:"blob"`
	Start       int    `json:"start"`
	End         int    `json:"end"`
	SHA256      string `json:"sha256"`
	Disposition string `json:"disposition,omitempty"`
	Reason      string `json:"reason,omitempty"`
}
type Question struct {
	Kind        string   `json:"kind,omitempty"`
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Decisions   []string `json:"decisions"`
	Proofs      []string `json:"proofs"`
	Rounds      int      `json:"rounds"`
	Disposition string   `json:"disposition,omitempty"`
	Answer      string   `json:"answer,omitempty"`
	Scope       *Scope   `json:"scope,omitempty"`
	Source      string   `json:"source,omitempty"`
	Governing   string   `json:"governing,omitempty"`
}
type Coverage struct {
	PlanPages  int               `json:"plan_pages"`
	TopicPages map[string]int    `json:"topic_pages,omitempty"`
	Commit     string            `json:"commit"`
	Intervals  []Interval        `json:"intervals"`
	Candidates map[string]string `json:"candidates"`
	Questions  []Question        `json:"questions"`
	Complete   bool              `json:"complete"`

	// AssessmentGenerations identifies a new verify/reconcile sequence after
	// accepted reconciliation changed the independently assessed decision.
	AssessmentGenerations map[string]string `json:"assessment_generations,omitempty"`
}
type Catalog struct {
	// Raw histories preserve unknown types until their scoped consumption is checked.
	Knowledge   KnowledgeCatalog      `json:"knowledge,omitempty"`
	Contract    int                   `json:"contract"`
	Repository  string                `json:"repository"`
	Generation  int                   `json:"generation"`
	Areas       map[string][]Area     `json:"areas"`
	Decisions   map[string][]Decision `json:"decisions"`
	Sources     map[string]Source     `json:"sources"`
	Coverage    Coverage              `json:"coverage"`
	Maintenance map[string]string     `json:"maintenance"`
	Assessments map[string]Assessment `json:"assessments"`
}
type Assessment struct {
	Decision        string `json:"decision"`
	Supported       bool   `json:"supported"`
	Explanation     string `json:"explanation"`
	Execution       string `json:"execution"`
	At              string `json:"at"`
	AuthoritySource string `json:"authority_source,omitempty"`
	AuthorityQuote  string `json:"authority_quote,omitempty"`
	Subject         string `json:"subject"`
}

// SourceIDPattern is the identifier grammar used for captured source IDs.
const SourceIDPattern = `^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`

var identifier = regexp.MustCompile(SourceIDPattern)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func date(s string) bool { _, e := time.Parse(time.RFC3339, s); return e == nil }
func now() string        { return time.Now().UTC().Format(time.RFC3339) }
func relative(s string) bool {
	return s != "" && s != "." && !strings.ContainsAny(s, "\\\x00") && !strings.HasPrefix(s, "/") && path.Clean(s) == s && s != ".." && !strings.HasPrefix(s, "../")
}

// Validate checks area fields before planning results are retained or applied.
func (a Area) Validate() error {
	if !identifier.MatchString(a.ID) || a.Revision < 1 || !value.Text(a.Name) || !value.Text(a.Description) || len(a.Includes) == 0 || a.ConfusedWith == nil {
		return errors.New("area needs positive revision, description and explicit boundaries")
	}
	for _, p := range a.Anchors {
		if !relative(p) {
			return errors.New("invalid area anchor")
		}
	}
	return nil
}

func (s Scope) Validate(c Catalog) error {
	if strings.TrimSpace(s.Statement) == "" || len(s.Clauses) == 0 {
		return errors.New("explicit scope statement and clauses required")
	}
	for _, cl := range s.Clauses {
		if !cl.RepositoryWide && len(cl.Paths)+len(cl.Areas)+len(cl.Conditions) == 0 {
			return errors.New("scope needs selectors or explicit repository-wide authority")
		}
		for _, p := range append(append([]Selector{}, cl.Paths...), cl.Exclusions...) {
			if !relative(p.Path) || (p.Kind != "file" && p.Kind != "directory" && p.Kind != "glob") {
				return errors.New("invalid repository-relative selector")
			}
			if p.Kind == "glob" {
				if _, e := path.Match(p.Path, ""); e != nil {
					return e
				}
			}
		}
		for _, a := range cl.Areas {
			h := c.Areas[a.ID]
			if a.Revision < 1 || a.Revision > len(h) {
				return fmt.Errorf("unknown area revision %s/%d", a.ID, a.Revision)
			}
		}
		for _, condition := range append(append([]string{}, cl.Conditions...), cl.ExcludedConditions...) {
			if strings.TrimSpace(condition) == "" {
				return errors.New("empty condition")
			}
		}
	}
	return nil
}
func (p Policy) Authoritative(s Source) bool {
	if s.Stale || s.Kind == "code" || s.Kind == "comment" {
		return false
	}
	kind, author := false, len(p.Authors) == 0
	for _, k := range p.Kinds {
		kind = kind || k == s.Kind
	}
	for _, a := range p.Authors {
		author = author || a == s.Author
	}
	return kind && author
}
func ValidateDecision(d Decision, c Catalog, p Policy) error {
	if !identifier.MatchString(d.ID) || d.Revision != len(c.Decisions[d.ID])+1 {
		return errors.New("decision identity/revision must append to history")
	}
	for _, s := range []string{d.Constraint, d.Rationale, d.UnsafeSimplification, d.Consequence} {
		if strings.TrimSpace(s) == "" {
			return errors.New("non-obvious constraint, rationale, tempting simplification and concrete consequence required")
		}
	}
	if err := d.Scope.Validate(c); err != nil {
		return err
	}
	if !date(d.DiscoveredAt) {
		return errors.New("explicit discovery date required")
	}
	authority := false
	for _, id := range proofIDs(d) {
		s, ok := c.Sources[id]
		if !ok {
			return fmt.Errorf("missing proof %s", id)
		}
		authority = authority || (contains(d.Sources, id) && p.Authoritative(s))
	}
	if len(d.Sources) == 0 {
		return errors.New("retained decision requires original proof")
	}
	if history := c.Decisions[d.ID]; len(history) > 0 {
		old := history[len(history)-1]
		confirmed := false
		for _, v := range history {
			confirmed = confirmed || v.Status == "confirmed"
		}
		if confirmed && (d.Status == "retired" || d.Constraint != old.Constraint || d.Rationale != old.Rationale || !reflect.DeepEqual(d.Scope, old.Scope)) {
			if d.RevisionQuote == "" || !contains(d.Sources, d.RevisionSource) || !p.Authoritative(c.Sources[d.RevisionSource]) {
				return errors.New("changing recorded intent or scope requires explicit authoritative revision evidence")
			}
		}
	}
	if d.DecisionDate != "" {
		s, ok := c.Sources[d.DateSource]
		if !ok || !contains(d.Sources, d.DateSource) || s.AttestedAt != d.DecisionDate || s.Attestation == "" || !date(d.DecisionDate) {
			return errors.New("decision date requires exact sourced attestation; source creation is insufficient")
		}
	}
	switch d.Status {
	case "confirmed":
		if !authority || d.Verification == "" || !date(d.VerifiedAt) {
			return errors.New("confirmation requires authoritative proof and independent verification")
		}
		a, ok := c.Assessments[d.Verification]
		if !ok || a.Decision != d.ID || a.Subject != AssessmentSubject(d) || !a.Supported || a.Execution == "" || a.Explanation == "" || !contains(d.Sources, a.AuthoritySource) || !p.Authoritative(c.Sources[a.AuthoritySource]) || a.AuthorityQuote == "" {
			return errors.New("confirmation requires retained independent assessment evidence")
		}
	case "provisional", "conflicting", "stale", "retired":
	default:
		return errors.New("invalid decision status")
	}
	if len(d.Supersedes) > 0 {
		if !contains(d.Sources, d.SupersessionSource) || !p.Authoritative(c.Sources[d.SupersessionSource]) || d.SupersessionQuote == "" {
			return errors.New("supersession requires explicit authoritative revision evidence")
		}
		for _, id := range d.Supersedes {
			if id == d.ID || len(c.Decisions[id]) == 0 {
				return errors.New("unknown/self supersession")
			}
			seen := map[string]bool{}
			var reachesSelf func(string) bool
			reachesSelf = func(next string) bool {
				if next == d.ID {
					return true
				}
				if seen[next] || len(c.Decisions[next]) == 0 {
					return false
				}
				seen[next] = true
				history := c.Decisions[next]
				for _, parent := range history[len(history)-1].Supersedes {
					if reachesSelf(parent) {
						return true
					}
				}
				return false
			}
			if reachesSelf(id) {
				return errors.New("cyclic supersession")
			}
			for _, sid := range c.Decisions[id][len(c.Decisions[id])-1].Sources {
				if c.Sources[sid].Kind == "user" && c.Sources[d.SupersessionSource].Kind != "user" {
					return errors.New("superseding a user choice requires an explicit sourced user resolution")
				}
			}
		}
		if d.Status == "confirmed" {
			a := c.Assessments[d.Verification]
			if a.AuthoritySource != d.SupersessionSource || !strings.Contains(a.AuthorityQuote, d.SupersessionQuote) {
				return errors.New("supersession must be covered by the independently verified explicit statement")
			}
		}
	}
	return nil
}
func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
func activeProofIDs(d Decision) []string {
	return append(append([]string{}, d.Sources...), d.Counterevidence...)
}
func proofIDs(d Decision) []string {
	return append(activeProofIDs(d), d.HistoricalSources...)
}
func AssessmentSubject(d Decision) string {
	return value.MustDigest(value.Map{"id": d.ID, "constraint": d.Constraint, "rationale": d.Rationale, "unsafe_simplification": d.UnsafeSimplification, "consequence": d.Consequence, "scope": d.Scope, "sources": d.Sources, "counterevidence": d.Counterevidence, "supersedes": d.Supersedes, "supersession_source": d.SupersessionSource, "supersession_quote": d.SupersessionQuote})
}
