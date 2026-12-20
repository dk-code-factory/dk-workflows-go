package decisions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// KnowledgeCatalog retains opaque histories but never decodes a damaged extension
// as an absent legacy catalog. Absence keeps the original snapshot encoding.
type KnowledgeCatalog map[string][]json.RawMessage

func (k *KnowledgeCatalog) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("damaged knowledge catalog; preserve history")
	}
	type plain KnowledgeCatalog
	return json.Unmarshal(raw, (*plain)(k))
}

// Knowledge is evidence, never a Decision, governing instruction or permission.
// Each kind has one explicit payload; sources retain the original bytes separately.
type Knowledge struct {
	ID            string                  `json:"id"`
	Revision      int                     `json:"revision"`
	Kind          string                  `json:"kind"`
	Summary       string                  `json:"summary"`
	Scope         Scope                   `json:"scope"`
	Sources       []string                `json:"sources"`
	Freshness     KnowledgeFreshness      `json:"freshness"`
	OverlayPR     string                  `json:"overlay_pr,omitempty"`
	MergeCommit   string                  `json:"merge_commit,omitempty"`
	Validation    *ValidationKnowledge    `json:"validation,omitempty"`
	Flake         *FlakeKnowledge         `json:"flake,omitempty"`
	Documentation *DocumentationKnowledge `json:"documentation,omitempty"`
	Integration   *IntegrationKnowledge   `json:"integration,omitempty"`
}
type KnowledgeFreshness struct {
	ObservedAt string `json:"observed_at"`
	ValidUntil string `json:"valid_until"`
	Basis      string `json:"basis"`
}
type ValidationKnowledge struct {
	Profile       string   `json:"profile"`
	ProfileDigest string   `json:"profile_digest"`
	BroadLocation string   `json:"broad_location"`
	Checks        []string `json:"checks"`
}
type FlakeKnowledge struct {
	Test        string         `json:"test"`
	Environment string         `json:"environment"`
	Observation string         `json:"observation"`
	Evidence    *FlakeEvidence `json:"evidence,omitempty"`
}

// FlakeEvidence binds an issue declaration and original Actions results to
// exact scope. Older descriptive records have no Evidence.
type FlakeEvidence struct {
	Workflow   string        `json:"workflow"`
	WorkflowID int           `json:"workflow_id"`
	Job        string        `json:"job"`
	Signature  string        `json:"signature"`
	Issue      int           `json:"issue"`
	Revisions  []string      `json:"revisions,omitempty"`
	Version    *FlakeVersion `json:"version,omitempty"`
	Failure    FlakeRun      `json:"failure"`
	Pass       *FlakeRun     `json:"pass,omitempty"`
}

type FlakeVersion struct {
	Path   string   `json:"path"`
	Values []string `json:"values"`
}

type FlakeRun struct {
	Run         int    `json:"run"`
	Attempt     int    `json:"attempt"`
	Job         int    `json:"job"`
	Step        int    `json:"step"`
	Head        string `json:"head"`
	Repository  string `json:"source_repository"`
	LogDigest   string `json:"log_digest"`
	CompletedAt string `json:"completed_at"`
}

func (p FlakeEvidence) Validate() error {
	if !relative(p.Workflow) || !strings.HasPrefix(p.Workflow, ".github/workflows/") ||
		p.WorkflowID <= 0 || !value.Text(p.Job) || !digest.MatchString(p.Signature) || p.Issue <= 0 ||
		(len(p.Revisions) == 0 && p.Version == nil) || len(p.Revisions) > 32 {
		return errors.New("flake evidence requires a named failure, issue and explicit revision/version scope")
	}
	unique := map[string]bool{}
	for _, rev := range p.Revisions {
		if !validFlakeHead(rev) || unique[rev] {
			return errors.New("invalid flake revision scope")
		}
		unique[rev] = true
	}
	if p.Version != nil {
		if !relative(p.Version.Path) || strings.ContainsAny(p.Version.Path, "?#%") || len(p.Version.Values) == 0 || len(p.Version.Values) > 32 {
			return errors.New("invalid flake version scope")
		}
		unique = map[string]bool{}
		for _, v := range p.Version.Values {
			if !value.Text(v) || len(v) > 128 || strings.TrimSpace(v) != v || strings.ContainsAny(v, "\r\n") || unique[v] {
				return errors.New("invalid flake version value")
			}
			unique[v] = true
		}
	}
	if !p.Failure.valid() {
		return errors.New("invalid flake failure provenance")
	}
	if p.Pass != nil {
		failedAt, _ := time.Parse(time.RFC3339, p.Failure.CompletedAt)
		passedAt, _ := time.Parse(time.RFC3339, p.Pass.CompletedAt)
		if !p.Pass.valid() || p.Pass.Head != p.Failure.Head || !strings.EqualFold(p.Pass.Repository, p.Failure.Repository) || p.Pass.Job == p.Failure.Job || !passedAt.After(failedAt) {
			return errors.New("invalid same-commit named pass provenance")
		}
	}
	return nil
}

func validFlakeHead(s string) bool { return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == "" }

var flakeRunRepository = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func (r FlakeRun) valid() bool {
	return r.Run > 0 && r.Attempt > 0 && r.Job > 0 && r.Step > 0 && validFlakeHead(r.Head) &&
		flakeRunRepository.MatchString(r.Repository) && digest.MatchString(r.LogDigest) && date(r.CompletedAt)
}

type DocumentationKnowledge struct {
	URL           string `json:"url"`
	Version       string `json:"version"`
	ContentDigest string `json:"content_digest"`
}
type IntegrationKnowledge struct {
	Capability   string `json:"capability"`
	Provider     string `json:"provider"`
	Availability string `json:"availability"`
}

// DecodeKnowledge rejects unknown fields instead of discarding unrecognized evidence.
func DecodeKnowledge(raw []byte) (Knowledge, error) {
	var k Knowledge
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&k); err != nil {
		return k, fmt.Errorf("damaged knowledge: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return k, errors.New("invalid knowledge bytes")
	}
	return k, nil
}
func knowledgeOverlay(repository, pr string) error {
	if pr == "" {
		return nil
	}
	number := strings.TrimPrefix(pr, "https://"+repository+"/pull/")
	if number == pr {
		return errors.New("knowledge overlay must belong to its repository")
	}
	if _, err := ParsePositive(number); err != nil {
		return errors.New("knowledge overlay requires a positive PR identity")
	}
	return nil
}

func documentationURL(raw string) bool {
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	parsed, err := url.Parse(raw)
	return err == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Opaque == "" && parsed.Hostname() != ""
}

func validateKnowledge(k Knowledge, c Catalog) error {
	if !identifier.MatchString(k.ID) || k.Revision < 1 || strings.TrimSpace(k.Summary) == "" || len(k.Sources) == 0 {
		return errors.New("knowledge needs identity, revision, summary and original proof")
	}
	if err := k.Scope.Validate(c); err != nil {
		return err
	}
	f := k.Freshness
	observed, e1 := time.Parse(time.RFC3339, f.ObservedAt)
	until, e2 := time.Parse(time.RFC3339, f.ValidUntil)
	if e1 != nil || e2 != nil || !until.After(observed) || strings.TrimSpace(f.Basis) == "" {
		return errors.New("knowledge needs an explicit observation, expiry and freshness basis")
	}
	for _, id := range k.Sources {
		src, ok := c.Sources[id]
		if !ok || !digest.MatchString(src.SHA256) || src.ID != id || !date(src.CheckedAt) || src.Author == "" {
			return errors.New("knowledge proof provenance missing or damaged")
		}
		switch src.Kind {
		case "code", "comment", "agreement", "maintainer", "user":
		default:
			return errors.New("unsupported knowledge proof type")
		}
	}
	if err := knowledgeOverlay(c.Repository, k.OverlayPR); err != nil {
		return err
	}
	payloads := 0
	for _, present := range []bool{k.Validation != nil, k.Flake != nil, k.Documentation != nil, k.Integration != nil} {
		if present {
			payloads++
		}
	}
	if payloads != 1 {
		return errors.New("knowledge requires exactly one typed payload")
	}
	switch k.Kind {
	case "validation-profile":
		p := k.Validation
		if p == nil || strings.TrimSpace(p.Profile) == "" || !digest.MatchString(p.ProfileDigest) || (p.BroadLocation != "ci" && p.BroadLocation != "local") || len(p.Checks) == 0 {
			return errors.New("invalid validation-profile evidence")
		}
		for _, check := range p.Checks {
			if strings.TrimSpace(check) == "" {
				return errors.New("empty validation check")
			}
		}
	case "flaky-test":
		p := k.Flake
		if p == nil || strings.TrimSpace(p.Test) == "" || strings.TrimSpace(p.Environment) == "" || strings.TrimSpace(p.Observation) == "" {
			return errors.New("invalid flaky-test evidence")
		}
		if p.Evidence != nil {
			if err := p.Evidence.Validate(); err != nil {
				return err
			}
			endpoint := fmt.Sprintf("repos/%s/issues/%d", strings.SplitN(c.Repository, "/", 2)[1], p.Evidence.Issue)
			backed := false
			for _, id := range k.Sources {
				src := c.Sources[id]
				backed = backed || src.Kind == "comment" && src.Endpoint == endpoint
			}
			if !backed {
				return errors.New("flake evidence requires its retained issue proof")
			}
		}
	case "external-documentation":
		p := k.Documentation
		if p == nil || !documentationURL(p.URL) || strings.TrimSpace(p.Version) == "" || !digest.MatchString(p.ContentDigest) {
			return errors.New("invalid external-documentation evidence")
		}
		found := false
		for _, sid := range k.Sources {
			found = found || c.Sources[sid].SHA256 == p.ContentDigest
		}
		if !found {
			return errors.New("documentation digest must identify retained original proof")
		}
	case "integration-capability":
		p := k.Integration
		if p == nil || strings.TrimSpace(p.Capability) == "" || strings.TrimSpace(p.Provider) == "" || (p.Availability != "available" && p.Availability != "unavailable" && p.Availability != "unknown") {
			return errors.New("invalid integration-capability evidence")
		}
	default:
		return fmt.Errorf("unsupported knowledge type %q", k.Kind)
	}
	return nil
}

// PutKnowledge appends to the existing locked catalog; it cannot modify decisions,
// policy, budgets or prior knowledge revisions. There is no automatic promotion.
func (s *Store) PutKnowledge(ctx context.Context, expected string, k Knowledge) (Catalog, error) {
	return s.Update(ctx, expected, func(c *Catalog) error {
		if err := validateKnowledge(k, *c); err != nil {
			return err
		}
		h := c.Knowledge[k.ID]
		if k.Revision != len(h)+1 {
			return errors.New("knowledge revision must append to history")
		}
		for i, raw := range h {
			old, err := DecodeKnowledge(raw)
			if err != nil {
				return err
			}
			if err = validateKnowledge(old, *c); err != nil {
				return err
			}
			if old.ID != k.ID || old.Revision != i+1 || old.Kind != k.Kind || old.OverlayPR != k.OverlayPR {
				return errors.New("knowledge history identity/type/overlay mismatch")
			}
		}
		for _, sid := range k.Sources {
			src := c.Sources[sid]
			if src.Stale || src.ReplacedBy != "" {
				return errors.New("cannot admit stale knowledge proof")
			}
			if err := s.checkQuote(src, ""); err != nil {
				return err
			}
		}
		raw, err := value.Canonical(k)
		if len(raw) > TargetContext {
			return errors.New("knowledge record exceeds 48 KB; retain details in paged source proofs")
		}
		if err != nil {
			return err
		}
		if c.Knowledge == nil {
			c.Knowledge = map[string][]json.RawMessage{}
		}
		c.Knowledge[k.ID] = append(h, json.RawMessage(raw))
		return nil
	})
}

func knowledgeDecision(k Knowledge) Decision {
	return Decision{ID: k.ID, Scope: k.Scope, OverlayPR: k.OverlayPR, MergeCommit: k.MergeCommit}
}

// Directory queries establish possible path overlap, not actual task paths.
// Evaluate each overlapping clause separately so its condition/branch/version
// exclusions cannot be revived by another clause's unrelated path selectors.
func knowledgeApplicability(d Decision, q Query, c Catalog) (string, []string, []string) {
	if len(q.Paths)+len(q.OldPaths) > 0 || len(q.Directories) == 0 {
		return evaluate(d, q, c)
	}
	var uncertain, exclusions []string
	for _, clause := range d.Scope.Clauses {
		one := d
		one.Scope.Clauses = []Clause{clause}
		if !pathSignal(one, q) {
			continue
		}
		app, u, ex := evaluate(one, q, c)
		exclusions = append(exclusions, ex...)
		if app == "applicable" {
			return app, nil, exclusions
		}
		if app == "uncertain" {
			uncertain = append(uncertain, u...)
		}
	}
	if len(uncertain) > 0 {
		return "uncertain", uncertain, exclusions
	}
	return "excluded", nil, exclusions
}

// Retained external documentation has an explicit digest/version/window, not a
// GitHub discussion-refresh contract. Code and API-bound sources retain their
// existing live checks even when a documentation record references them.
func knowledgeNeedsLiveSource(k Knowledge, src Source, repository string) bool {
	if k.Kind != "external-documentation" || src.Kind == "code" || src.Endpoint != "" {
		return true
	}
	if src.URL == "" {
		return false
	}
	parsed, err := url.Parse(src.URL)
	if err != nil || parsed.Hostname() == "" {
		return true
	}
	host := strings.ToLower(parsed.Hostname())
	repositoryHost := strings.ToLower(strings.Split(repository, "/")[0])
	return host == repositoryHost || host == "github.com" || host == "api.github.com" || host == "www.github.com"
}

// Routing is decoded before payload validation so unknown unrelated types stay
// retained and do not break another scope. A damaged routing boundary fails closed.
func selectedKnowledge(c Catalog, q Query) ([]string, error) {
	ids := []string{}
	for id, h := range c.Knowledge {
		if len(h) == 0 {
			return nil, fmt.Errorf("damaged knowledge history %s", id)
		}
		var route struct {
			Scope       json.RawMessage `json:"scope"`
			OverlayPR   string          `json:"overlay_pr"`
			MergeCommit string          `json:"merge_commit"`
		}
		if err := json.Unmarshal(h[len(h)-1], &route); err != nil {
			return nil, fmt.Errorf("damaged knowledge routing %s: %w", id, err)
		}
		if err := knowledgeOverlay(c.Repository, route.OverlayPR); err != nil {
			return nil, err
		}
		if route.OverlayPR != "" && route.OverlayPR != q.PR {
			continue
		}
		var scope Scope
		decoder := json.NewDecoder(bytes.NewReader(route.Scope))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&scope); err != nil {
			return nil, fmt.Errorf("damaged knowledge routing %s: %w", id, err)
		}
		if err := scope.Validate(c); err != nil {
			return nil, fmt.Errorf("damaged knowledge scope %s: %w", id, err)
		}
		app, _, _ := knowledgeApplicability(Decision{Scope: scope, OverlayPR: route.OverlayPR, MergeCommit: route.MergeCommit}, q, c)
		if app != "excluded" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}
func knowledgeHistory(c Catalog, id string) ([]Knowledge, error) {
	h := c.Knowledge[id]
	if len(h) == 0 {
		return nil, errors.New("unknown knowledge")
	}
	out := make([]Knowledge, 0, len(h))
	for i, raw := range h {
		k, err := DecodeKnowledge(raw)
		if err != nil {
			return nil, err
		}
		if err = validateKnowledge(k, c); err != nil {
			return nil, err
		}
		if k.ID != id || k.Revision != i+1 || len(out) > 0 && (k.Kind != out[0].Kind || k.OverlayPR != out[0].OverlayPR) {
			return nil, errors.New("damaged knowledge history identity")
		}
		out = append(out, k)
	}
	return out, nil
}

// GetKnowledge pages immutable revision and proof bytes using the catalog's
// existing cursor/snapshot and proof store. Foreign overlays are never readable.
func (s *Store) GetKnowledge(id, snapshot, cursor, pr string) (value.Map, error) {
	id = strings.TrimPrefix(id, "knowledge:")
	p := proofCursor{ID: id, Snapshot: snapshot}
	if cursor != "" {
		if err := decodeCursor(cursor, &p); err != nil {
			return nil, err
		}
		if id != "" && id != p.ID || snapshot != "" && snapshot != p.Snapshot {
			return nil, errors.New("knowledge continuation mismatch")
		}
	}
	c, err := s.Read(p.Snapshot)
	if err != nil {
		return nil, err
	}
	p.Snapshot = Snapshot(c)
	h, err := knowledgeHistory(c, p.ID)
	if err != nil {
		return nil, err
	}
	if h[len(h)-1].OverlayPR != "" && h[len(h)-1].OverlayPR != pr {
		return nil, errors.New("knowledge belongs to another PR overlay")
	}
	if cursor == "" {
		p.Revision = len(h) - 1
	}
	if p.Revision < 0 || p.Revision >= len(h) || p.Source < 0 || p.Offset < 0 || p.Source > len(h[p.Revision].Sources) {
		return nil, errors.New("invalid knowledge cursor")
	}
	var data []byte
	var source *Source
	kind := "knowledge_revision"
	if p.Source == 0 {
		data, _ = value.Canonical(h[p.Revision])
	} else {
		src := c.Sources[h[p.Revision].Sources[p.Source-1]]
		source = &src
		kind = "proof"
		data, err = os.ReadFile(filepath.Join(s.Root, "proofs", src.SHA256))
		if err != nil {
			return nil, err
		}
		if value.Hash(data) != src.SHA256 {
			return nil, errors.New("damaged knowledge proof bytes")
		}
	}
	if p.Offset > len(data) {
		return nil, errors.New("invalid knowledge byte offset")
	}
	end := p.Offset + 3072
	if end > len(data) {
		end = len(data)
	}
	r := value.Map{"snapshot": p.Snapshot, "id": "knowledge:" + p.ID, "revision": p.Revision + 1, "kind": kind, "sha256": value.Hash(data), "offset": p.Offset, "total_bytes": len(data), "encoding": "base64", "data": base64.StdEncoding.EncodeToString(data[p.Offset:end])}
	if source != nil {
		r["source"] = source
	}
	p.Offset = end
	if end == len(data) {
		p.Offset = 0
		p.Source++
		if p.Source > len(h[p.Revision].Sources) {
			p.Source = 0
			p.Revision--
		}
	}
	if p.Revision >= 0 {
		r["continuation"] = encodeCursor(p)
	}
	return bounded(r)
}

type knowledgeSearchCursor struct {
	Snapshot, Query string
	Offset          int
}

func (s *Store) SearchKnowledge(q Query) (value.Map, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	p := knowledgeSearchCursor{Snapshot: q.Snapshot, Query: queryHash(q)}
	if q.Continuation != "" {
		if err := decodeCursor(q.Continuation, &p); err != nil {
			return nil, err
		}
		if p.Query != queryHash(q) || q.Snapshot != "" && q.Snapshot != p.Snapshot {
			return nil, errors.New("knowledge query continuation mismatch")
		}
	}
	c, err := s.Read(p.Snapshot)
	if err != nil {
		return nil, err
	}
	p.Snapshot = Snapshot(c)
	ids, err := selectedKnowledge(c, q)
	if err != nil {
		return nil, err
	}
	if p.Offset < 0 || p.Offset > len(ids) {
		return nil, errors.New("invalid knowledge search offset")
	}
	r := value.Map{"snapshot": p.Snapshot, "matches": []any{}, "authority": "evidence only; no decision, instruction or permission"}
	for p.Offset < len(ids) {
		id := ids[p.Offset]
		h, err := knowledgeHistory(c, id)
		if err != nil {
			return nil, fmt.Errorf("knowledge %s: %w", id, err)
		}
		k := h[len(h)-1]
		app, u, _ := knowledgeApplicability(knowledgeDecision(k), q, c)
		m := value.Map{"id": id, "revision": k.Revision, "kind": k.Kind, "summary": clip(k.Summary, 250), "applicability": app, "uncertain": conciseWithGetter(u, "get_knowledge"), "proof": "knowledge:" + id}
		old := r["matches"].([]any)
		r["matches"] = append(old, m)
		b, _ := value.Canonical(r)
		if len(b) > PageBytes-1200 {
			r["matches"] = old
			break
		}
		p.Offset++
	}
	if p.Offset < len(ids) {
		r["continuation"] = encodeCursor(p)
	}
	return bounded(r)
}

// ConsumeKnowledge is the normal controller's fresh-session read path. It follows
// bounded immutable record pages and verifies original proof bytes. Only compact
// record/proof/area references enter freshness; no transcript/settings are copied.
// Returned source IDs need the existing live Git/GitHub checks; retained external
// documentation still validates its captured proof, provenance and explicit window.
func (s *Store) ConsumeKnowledge(q Query) (value.Map, []string, error) {
	if err := q.validate(); err != nil {
		return nil, nil, err
	}
	c, err := s.Read(q.Snapshot)
	if err != nil {
		return nil, nil, err
	}
	snapshot := Snapshot(c)
	ids, err := selectedKnowledge(c, q)
	if err != nil {
		return nil, nil, err
	}
	entries := []any{}
	references := []any{}
	sources := []string{}
	checkedProofs := map[string]bool{}
	at := time.Now().UTC()
	for _, id := range ids {
		page, err := s.GetKnowledge(id, snapshot, "", q.PR)
		if err != nil {
			return nil, nil, fmt.Errorf("knowledge %s: %w", id, err)
		}
		data := []byte{}
		// The first revision may span many pages. History stays in the existing store.
		for {
			chunk, err := base64.StdEncoding.DecodeString(value.String(page["data"]))
			if err != nil {
				return nil, nil, err
			}
			data = append(data, chunk...)
			if len(data) == value.Int(page["total_bytes"]) {
				break
			}
			page, err = s.GetKnowledge(id, snapshot, value.String(page["continuation"]), q.PR)
			if err != nil {
				return nil, nil, err
			}
		}
		if value.Hash(data) != value.String(page["sha256"]) {
			return nil, nil, errors.New("damaged knowledge revision pages")
		}
		k, err := DecodeKnowledge(data)
		if err != nil {
			return nil, nil, err
		}
		if k.Flake != nil && k.Flake.Evidence != nil {
			continue
		}
		until, _ := time.Parse(time.RFC3339, k.Freshness.ValidUntil)
		observed, _ := time.Parse(time.RFC3339, k.Freshness.ObservedAt)
		if !at.Before(until) || at.Before(observed) {
			return nil, nil, fmt.Errorf("knowledge %s is outside its freshness window", id)
		}
		refs := []any{}
		for _, sid := range k.Sources {
			src := c.Sources[sid]
			if src.Stale || src.ReplacedBy != "" {
				return nil, nil, fmt.Errorf("knowledge %s has stale proof %s", id, sid)
			}
			if !checkedProofs[src.SHA256] {
				if err := s.checkQuote(src, ""); err != nil {
					return nil, nil, err
				}
				checkedProofs[src.SHA256] = true
			}
			refs = append(refs, src)
			if knowledgeNeedsLiveSource(k, src, c.Repository) {
				sources = append(sources, sid)
			}
		}
		areas := map[string]string{}
		for _, cl := range k.Scope.Clauses {
			one := knowledgeDecision(k)
			one.Scope.Clauses = []Clause{cl}
			if applicability, _, _ := knowledgeApplicability(one, q, c); applicability == "excluded" {
				continue
			}
			for _, a := range cl.Areas {
				areas[a.ID] = value.MustDigest(c.Areas[a.ID])
			}
		}
		app, u, _ := knowledgeApplicability(knowledgeDecision(k), q, c)
		entries = append(entries, value.Map{"record": k, "applicability": app, "uncertain": u, "proof": "knowledge:" + id})
		references = append(references, value.Map{"id": id, "revision": k.Revision, "sha256": value.Hash(data), "sources": refs, "areas": areas, "applicability": app, "uncertain": u})
		if b, _ := value.Canonical([]any{entries, references}); len(b) > PageBytes-256 {
			return nil, nil, errors.New("selected knowledge exceeds assignment limit; narrow the task scope and use paged knowledge reads")
		}
	}
	r := value.Map{"selection_fingerprint": value.MustDigest(value.Map{"query": queryHash(q), "records": references}), "entries": entries, "consumed_records": references, "authority": "evidence only; no decision, instruction or permission"}
	if b, _ := value.Canonical(r); len(b) > PageBytes {
		return nil, nil, errors.New("selected knowledge exceeds assignment limit; narrow the task scope and use paged knowledge reads")
	}
	return r, sources, nil
}

// CurrentFlakes exposes the latest typed attempts to the CI controller. It
// does not establish freshness or authorize a retry. Legacy descriptive
// records remain available through the ordinary knowledge readers.
func (s *Store) CurrentFlakes(pr string) ([]Knowledge, error) {
	catalog, err := s.Read("")
	if err != nil {
		return nil, err
	}
	var flakes []Knowledge
	for id := range catalog.Knowledge {
		if !strings.HasPrefix(id, "flake-") {
			continue
		}
		history, err := knowledgeHistory(catalog, id)
		if err != nil {
			return nil, err
		}
		k := history[len(history)-1]
		if k.Flake != nil && k.Flake.Evidence != nil && (k.OverlayPR == "" || k.OverlayPR == pr) {
			flakes = append(flakes, k)
		}
	}
	sort.Slice(flakes, func(i, j int) bool { return flakes[i].ID < flakes[j].ID })
	return flakes, nil
}

// VerifyOriginalSource checks the private content-addressed source bytes.
func (s *Store) VerifyOriginalSource(src Source) error {
	if !digest.MatchString(src.SHA256) {
		return errors.New("invalid retained source digest")
	}
	return s.checkQuote(src, "")
}
