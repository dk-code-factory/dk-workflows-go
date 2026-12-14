package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Store struct {
	Root, Repository string
	// Upstream is transient checkout context resolved by the read adapter. It is
	// not part of catalog identity, snapshots, authority policy or saved settings.
	Upstream string `json:"-"`
	Policy   Policy
	Semantic SemanticMatcher
}

func New(loc storage.Locations, repository, checkout string) (*Store, error) {
	subject, err := tasks.RepositoryIdentity(repository)
	if err != nil {
		return nil, err
	}
	repository = value.String(subject["repository"])
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	root = filepath.Join(root, "repository-decisions", value.MustDigest(subject))
	if checkout != "" {
		if err = storage.Outside(root, checkout); err != nil {
			return nil, err
		}
	}
	root, err = storage.ResolveExisting(root)
	if err != nil {
		return nil, err
	}
	for p := root; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			return nil, errors.New("decision state must remain outside checkouts")
		}
	}
	return &Store{Root: root, Repository: repository, Policy: DefaultPolicy()}, nil
}
func (s *Store) empty() Catalog {
	return Catalog{Contract: Contract, Repository: s.Repository, Areas: map[string][]Area{}, Decisions: map[string][]Decision{}, Sources: map[string]Source{}, Coverage: Coverage{Candidates: map[string]string{}}, Maintenance: map[string]string{}, Assessments: map[string]Assessment{}}
}
func (s *Store) Read(snapshot string) (Catalog, error) {
	if snapshot == "" {
		m, err := storage.Read(filepath.Join(s.Root, "head.json"))
		if errors.Is(err, os.ErrNotExist) {
			return s.empty(), nil
		}
		if err != nil {
			return Catalog{}, err
		}
		snapshot = value.String(m["snapshot"])
	}
	if !digest.MatchString(snapshot) {
		return Catalog{}, errors.New("invalid catalog snapshot")
	}
	b, err := os.ReadFile(filepath.Join(s.Root, "snapshots", snapshot+".json"))
	if err != nil {
		return Catalog{}, err
	}
	if value.Hash(b) != snapshot {
		return Catalog{}, errors.New("damaged decision snapshot; retain recovery evidence")
	}
	var c Catalog
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.Contract != Contract || c.Repository != s.Repository || c.Areas == nil || c.Decisions == nil || c.Sources == nil || c.Maintenance == nil || c.Coverage.Candidates == nil || c.Assessments == nil {
		return c, errors.New("unsupported or damaged decision catalog")
	}
	return c, nil
}
func Snapshot(c Catalog) string { b, _ := value.Canonical(c); return value.Hash(b) }
func (s *Store) Update(ctx context.Context, expected string, fn func(*Catalog) error) (Catalog, error) {
	unlock, err := storage.Lock(ctx, filepath.Join(s.Root, ".lock"))
	if err != nil {
		return Catalog{}, err
	}
	defer unlock()
	c, err := s.Read("")
	if err != nil {
		return c, err
	}
	if expected != "" && expected != Snapshot(c) {
		return c, errors.New("decision catalog changed; reassess against current revision")
	}
	if err = fn(&c); err != nil {
		return c, err
	}
	c.Generation++
	b, err := value.Canonical(c)
	if err != nil {
		return c, err
	}
	hash := value.Hash(b)
	if err = storage.Atomic(filepath.Join(s.Root, "snapshots", hash+".json"), b); err != nil {
		return c, err
	}
	err = storage.Write(filepath.Join(s.Root, "head.json"), value.Map{"contract": Contract, "snapshot": hash})
	return c, err
}

// Capture stores original evidence once. The source's dates and author are
// supplied by the collecting API/Git controller, never inferred by a model.
func (s *Store) Capture(ctx context.Context, source Source, data []byte) (Source, error) {
	if !identifier.MatchString(source.ID) || source.Author == "" || !date(source.CheckedAt) {
		return source, errors.New("source identity, author provenance and collection time required")
	}
	switch source.Kind {
	case "code", "comment", "agreement", "maintainer", "user":
	default:
		return source, errors.New("unsupported evidence kind")
	}
	for _, d := range []string{source.CreatedAt, source.UpdatedAt, source.CommitAuthorAt, source.CommitterAt, source.IntegratedAt, source.MergedAt, source.AttestedAt} {
		if d != "" && !date(d) {
			return source, errors.New("invalid source date")
		}
	}
	if source.AttestedAt != "" && source.Attestation == "" {
		return source, errors.New("attested date requires explicit dated statement")
	}
	if source.AttestedAt != "" && (!strings.Contains(string(data), source.Attestation) || !strings.Contains(source.Attestation, source.AttestedAt[:10])) {
		return source, errors.New("date attestation must quote the original explicitly dated statement")
	}
	source.SHA256 = value.Hash(data)
	if metadata, err := json.Marshal(source); err != nil || len(metadata) > 2048 {
		return source, errors.New("source metadata exceeds 2 KB; retain the statement in paged proof bytes")
	}
	if err := storage.Atomic(filepath.Join(s.Root, "proofs", source.SHA256), data); err != nil {
		return source, err
	}
	_, err := s.Update(ctx, "", func(c *Catalog) error {
		if old, ok := c.Sources[source.ID]; ok {
			if old.SHA256 == source.SHA256 {
				source = old
				return nil
			}
			wasStale := old.Stale
			old.Stale = true
			c.Sources[old.ID] = old
			for id, h := range c.Decisions {
				d := h[len(h)-1]
				if !wasStale && (contains(d.Sources, source.ID) || contains(d.Counterevidence, source.ID)) {
					d.Revision++
					d.Status = "stale"
					c.Decisions[id] = append(h, d)
					c.Coverage.Complete = false
					c.Coverage.Candidates[id] = "origins"
				}
			}
			source.ID = "revision-" + value.MustDigest([]any{source.ID, source.SHA256})[:32]
			if existing, ok := c.Sources[source.ID]; ok {
				source = existing
				return nil
			}
		}
		c.Sources[source.ID] = source
		return nil
	})
	return source, err
}
func (s *Store) PutDecision(ctx context.Context, expected string, d Decision) (Catalog, error) {
	return s.Update(ctx, expected, func(c *Catalog) error {
		if err := ValidateDecision(d, *c, s.Policy); err != nil {
			return err
		}
		if d.RevisionQuote != "" {
			if err := s.checkQuote(c.Sources[d.RevisionSource], d.RevisionQuote); err != nil {
				return err
			}
		}
		if d.SupersessionQuote != "" {
			if err := s.checkQuote(c.Sources[d.SupersessionSource], d.SupersessionQuote); err != nil {
				return err
			}
		}
		c.Decisions[d.ID] = append(c.Decisions[d.ID], d)
		if a, assessed := c.Assessments[d.Verification]; (!assessed || a.Subject != AssessmentSubject(d)) && d.Status != "retired" {
			c.Coverage.Candidates[d.ID] = "origins"
			c.Coverage.Complete = false
		}
		return nil
	})
}
func (s *Store) checkQuote(src Source, quote string) error {
	data, err := os.ReadFile(filepath.Join(s.Root, "proofs", src.SHA256))
	if err != nil {
		return err
	}
	if value.Hash(data) != src.SHA256 {
		return errors.New("damaged statement proof")
	}
	if strings.Contains(string(data), quote) {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(data, &m) == nil {
		if body, ok := m["body"].(string); ok && strings.Contains(body, quote) {
			return nil
		}
	}
	return errors.New("authoritative quotation is absent from captured statement")
}
func (s *Store) PutArea(ctx context.Context, expected string, a Area) (Catalog, error) {
	return s.Update(ctx, expected, func(c *Catalog) error {
		if !identifier.MatchString(a.ID) || a.Revision != len(c.Areas[a.ID])+1 || strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.Description) == "" || len(a.Includes) == 0 || a.ConfusedWith == nil {
			return errors.New("area needs append-only revision, description and explicit boundaries")
		}
		for _, p := range a.Anchors {
			if !relative(p) {
				return errors.New("invalid area anchor")
			}
		}
		c.Areas[a.ID] = append(c.Areas[a.ID], a)
		// A changed boundary forces scope reassessment, never implicit expansion.
		for id, h := range c.Decisions {
			d := h[len(h)-1]
			affected := false
			for _, cl := range d.Scope.Clauses {
				for _, r := range cl.Areas {
					affected = affected || r.ID == a.ID && r.Revision != a.Revision
				}
			}
			if affected {
				d.Revision++
				d.Status = "stale"
				c.Decisions[id] = append(h, d)
				c.Coverage.Complete = false
				c.Coverage.Candidates[id] = "verify"
			}
		}
		return nil
	})
}

type proofCursor struct {
	Snapshot, ID             string
	Revision, Source, Offset int
}

// Get returns bounded metadata/history pages or exact proof-byte pages. A
// continuation pins immutable evidence even after a comment is edited/deleted.
func (s *Store) Get(id, snapshot, cursor string) (value.Map, error) {
	id = strings.TrimPrefix(id, "decision:")
	p := proofCursor{ID: id, Snapshot: snapshot}
	if cursor != "" {
		if err := decodeCursor(cursor, &p); err != nil {
			return nil, err
		}
		if id != "" && id != p.ID {
			return nil, errors.New("cursor decision mismatch")
		}
		if snapshot != "" && snapshot != p.Snapshot {
			return nil, errors.New("continuation snapshot mismatch")
		}
	}
	c, err := s.Read(p.Snapshot)
	if err != nil {
		return nil, err
	}
	p.Snapshot = Snapshot(c)
	if strings.HasPrefix(p.ID, "area:") {
		h := c.Areas[strings.TrimPrefix(p.ID, "area:")]
		if cursor == "" {
			p.Revision = len(h) - 1
		}
		if p.Revision < 0 || p.Revision >= len(h) || p.Offset < 0 || p.Source != 0 {
			return nil, errors.New("unknown area revision or invalid area cursor")
		}
		data, _ := value.Canonical(h[p.Revision])
		if p.Offset > len(data) {
			return nil, errors.New("invalid area offset")
		}
		end := p.Offset + 3072
		if end > len(data) {
			end = len(data)
		}
		r := value.Map{"snapshot": p.Snapshot, "id": p.ID, "kind": "area_revision", "revision": p.Revision + 1, "encoding": "base64", "data": base64.StdEncoding.EncodeToString(data[p.Offset:end]), "offset": p.Offset, "total_bytes": len(data), "sha256": value.Hash(data)}
		p.Offset = end
		if end == len(data) {
			p.Offset = 0
			p.Revision--
		}
		if p.Revision >= 0 {
			r["continuation"] = encodeCursor(p)
		}
		return bounded(r)
	}
	h := c.Decisions[p.ID]
	if len(h) == 0 {
		return nil, errors.New("unknown decision")
	}
	if cursor == "" {
		p.Revision = len(h) - 1
	}
	// Page each revision as raw JSON bytes so even a huge single scope remains bounded.
	if p.Revision < 0 || p.Revision >= len(h) || p.Source < 0 || p.Offset < 0 {
		return nil, errors.New("invalid proof cursor")
	}
	var data []byte
	var source *Source
	kind := "revision"
	handle := ""
	if p.Source == 0 {
		data, _ = value.Canonical(h[p.Revision])
	} else {
		ids := proofIDs(h[p.Revision])
		if p.Source > len(ids) {
			return nil, errors.New("invalid proof index")
		}
		src := c.Sources[ids[p.Source-1]]
		source = &src
		handle = src.SHA256
		kind = "proof"
		data, err = os.ReadFile(filepath.Join(s.Root, "proofs", handle))
		if err != nil {
			return nil, err
		}
		if value.Hash(data) != handle {
			return nil, errors.New("damaged proof bytes")
		}
	}
	if p.Offset > len(data) {
		return nil, errors.New("invalid proof offset")
	}
	end := p.Offset + 3072
	if end > len(data) {
		end = len(data)
	}
	r := value.Map{"snapshot": p.Snapshot, "id": p.ID, "revision": p.Revision + 1, "kind": kind, "sha256": value.Hash(data), "offset": p.Offset, "total_bytes": len(data), "encoding": "base64", "data": base64.StdEncoding.EncodeToString(data[p.Offset:end])}
	if source != nil {
		r["source"] = source
	}
	p.Offset = end
	if end == len(data) {
		p.Offset = 0
		p.Source++
		if p.Source > len(proofIDs(h[p.Revision])) {
			p.Source = 0
			p.Revision--
		}
	}
	if p.Revision >= 0 {
		r["continuation"] = encodeCursor(p)
	}
	return bounded(r)
}
func bounded(m value.Map) (value.Map, error) {
	b, err := json.Marshal(m)
	if err == nil && len(b) > PageBytes {
		err = errors.New("response exceeds 8 KB page admission")
	}
	return m, err
}
func encodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}
func decodeCursor(s string, v any) error {
	if len(s) > 4096 {
		return errors.New("oversized cursor")
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(s)
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, v); e != nil {
		return fmt.Errorf("invalid continuation: %w", e)
	}
	return nil
}

// PolicyEvidence validates an existing commitment for human-gate admission.
// Proof handles alone do not establish current authoritative intent.
func (s *Store) PolicyEvidence(id string) (Decision, value.Map, error) {
	c, err := s.Read("")
	if err != nil {
		return Decision{}, nil, err
	}
	history := c.Decisions[id]
	if len(history) == 0 {
		return Decision{}, nil, errors.New("missing policy decision")
	}
	d := history[len(history)-1]
	if d.Status != "confirmed" {
		return d, nil, errors.New("policy decision is not confirmed")
	}
	c.Decisions[id] = history[:len(history)-1]
	if err = ValidateDecision(d, c, s.Policy); err != nil {
		return d, nil, err
	}
	proofs := value.Map{}
	for _, sid := range proofIDs(d) {
		src, ok := c.Sources[sid]
		if !ok || src.Stale || src.ReplacedBy != "" {
			return d, nil, errors.New("policy proof unavailable or stale")
		}
		if err = s.checkQuote(src, ""); err != nil {
			return d, nil, err
		}
		proofs[sid] = value.Map{"sha256": src.SHA256, "kind": src.Kind, "author": src.Author}
	}
	a := c.Assessments[d.Verification]
	if err = s.checkQuote(c.Sources[a.AuthoritySource], a.AuthorityQuote); err != nil {
		return d, nil, err
	}
	return d, proofs, nil
}
