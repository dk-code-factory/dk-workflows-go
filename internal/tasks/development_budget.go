package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// PR claims always lock the destination before the original repository owner.
// The owner never acquires destination locks. Its runs remain the sole budget
// authority; the destination keeps native results and source-effect journals.
func (s *Store) originalDevelopmentStore(repository string) (*Store, error) {
	if strings.HasPrefix(repository, "path:") {
		source := strings.TrimPrefix(repository, "path:")
		if !filepath.IsAbs(source) {
			return nil, errors.New("invalid original development checkout")
		}
		repository = "local.invalid/development/" + value.Hash([]byte(source))
	}
	subject, err := RepositoryIdentity(repository)
	if err != nil {
		return nil, err
	}
	return &Store{filepath.Join(filepath.Dir(s.Root), value.MustDigest(subject)), subject}, nil
}

func (s *Store) bindDevelopmentBudget(ctx context.Context, m, origin value.Map) error {
	owner, err := s.originalDevelopmentStore(value.String(origin["repository"]))
	if err != nil {
		return err
	}
	binding := value.Map{"request": origin["request"], "subject": owner.Subject}
	if old, exists := m["go_development_budget"]; exists && !value.Equal(old, binding) {
		return errors.New("development budget owner changed")
	}
	if len(value.Obj(m["runs"])) != 0 {
		return errors.New("PR already has independent budgets; preserve original allowances")
	}
	id := value.String(origin["request"])
	link := value.Map{"subject": s.Subject, "repository": origin["repository"]}
	err = owner.transaction(ctx, func(original value.Map) error {
		links := value.Obj(original["go_development_budget_links"])
		if _, exists := original["go_development_budget_links"]; exists && links == nil {
			return errors.New("damaged original development budget links")
		}
		if links == nil {
			links = value.Map{}
			original["go_development_budget_links"] = links
		}
		if old, exists := links[id]; exists && !value.Equal(old, link) {
			return errors.New("original development budget already linked elsewhere")
		}
		links[id] = link
		return nil
	})
	if err == nil {
		m["go_development_budget"] = binding
	}
	return err
}

func (s *Store) developmentBudgetOwner(m value.Map) (*Store, string, error) {
	origin, err := developmentOrigin(m)
	if err != nil {
		return nil, "", err
	}
	raw, exists := m["go_development_budget"]
	if origin == nil && !exists {
		return nil, "", nil
	}
	if origin == nil || !exists || !value.Text(s.Subject["pr"]) {
		return nil, "", errors.New("missing original development budget binding")
	}
	owner, err := s.originalDevelopmentStore(value.String(origin["repository"]))
	if err != nil {
		return nil, "", err
	}
	id := value.String(origin["request"])
	if !value.Equal(raw, value.Map{"request": id, "subject": owner.Subject}) {
		return nil, "", errors.New("damaged original development budget binding")
	}
	return owner, id, nil
}

func (s *Store) readDevelopmentBudget(owner *Store, id string) (value.Map, error) {
	// Absence must never recreate an owner after its reference was retained.
	if _, err := os.Stat(owner.Manifest()); err != nil {
		return nil, err
	}
	m, err := owner.Read()
	if err != nil {
		return nil, err
	}
	link := value.Obj(value.Obj(m["go_development_budget_links"])[id])
	linkedOwner, err := s.originalDevelopmentStore(value.String(link["repository"]))
	if err != nil || len(link) != 2 || !value.Equal(link["subject"], s.Subject) || !value.Equal(linkedOwner.Subject, owner.Subject) {
		return nil, errors.New("original development budget provenance unavailable")
	}
	return m, nil
}

func (s *Store) reserveBudget(ctx context.Context, m value.Map, c Capture, o StartOptions, persist bool) error {
	owner, id, err := s.developmentBudgetOwner(m)
	if err != nil {
		return err
	}
	if owner == nil {
		return reserve(m, c, o)
	}
	apply := func(original value.Map) error { return s.stageDevelopmentBudget(m, original, id, c, o) }
	if !persist {
		original, err := s.readDevelopmentBudget(owner, id)
		if err != nil {
			return err
		}
		return apply(original)
	}
	if _, err := os.Stat(owner.Manifest()); err != nil {
		return err
	}
	return owner.transaction(ctx, apply)
}

func (s *Store) budgetRuns(m value.Map) (value.Map, error) {
	owner, id, err := s.developmentBudgetOwner(m)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return value.Obj(m["runs"]), nil
	}
	original, err := s.readDevelopmentBudget(owner, id)
	if err != nil {
		return nil, err
	}
	return value.Obj(original["runs"]), nil
}

func (s *Store) validateDevelopmentReservations(m value.Map) error {
	raw, exists := m["go_development_reservations"]
	receipts := value.Obj(raw)
	count, counted := m["go_development_reservation_count"]
	if !exists && !counted {
		return nil
	}
	if !exists || !counted || receipts == nil || !value.Equal(count, len(receipts)) || len(receipts) == 0 {
		return errors.New("damaged original development budget reservations")
	}
	for slot, raw := range receipts {
		r := value.Obj(raw)
		o := value.Obj(r["options"])
		link := value.Obj(value.Obj(m["go_development_budget_links"])[value.String(o["Run"])])
		if len(r) != 5 || o == nil || !workflowHash.MatchString(value.String(r["task"])) || !workflowHash.MatchString(value.String(r["fingerprint"])) || !value.Equal(r["attempt"], value.Int(r["attempt"])) || value.Int(r["attempt"]) < 0 || !value.Equal(link["subject"], r["subject"]) || slot != value.MustDigest(value.Map{"subject": r["subject"], "task": r["task"], "attempt": r["attempt"]}) {
			return errors.New("damaged original development budget reservation")
		}
	}
	return nil
}

func (s *Store) checkDevelopmentBudget(m value.Map) error {
	owner, id, err := s.developmentBudgetOwner(m)
	if err != nil {
		return err
	}
	if owner == nil {
		return nil
	}
	if len(value.Obj(m["runs"])) != 0 {
		return errors.New("independent PR development budgets are not permitted")
	}
	_, err = s.readDevelopmentBudget(owner, id)
	return err
}

func (s *Store) stageDevelopmentBudget(m, original value.Map, id string, c Capture, o StartOptions) error {
	if o.Run != id {
		return errors.New("development work must retain original budget run")
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	slot := value.MustDigest(value.Map{"subject": s.Subject, "task": c.Key, "attempt": len(value.List(entry["attempts"]))})
	request := value.Map{"subject": s.Subject, "task": c.Key, "attempt": len(value.List(entry["attempts"])), "fingerprint": c.Fingerprint, "options": value.Clone(o)}

	origin, err := developmentOrigin(m)
	if err != nil {
		return err
	}
	if !value.Equal(value.Obj(original["go_development_budget_links"])[id], value.Map{"subject": s.Subject, "repository": origin["repository"]}) {
		return errors.New("original development budget provenance unavailable")
	}
	receipts := value.Obj(original["go_development_reservations"])
	if _, exists := original["go_development_reservations"]; exists && receipts == nil {
		return errors.New("damaged original budget reservations")
	}
	if old, exists := receipts[slot]; exists {
		if !value.Equal(old, request) {
			return errors.New("unreconciled original budget reservation changed")
		}
		return nil
	}
	if err := reserve(original, c, o); err != nil {
		return err
	}
	if receipts == nil {
		receipts = value.Map{}
		original["go_development_reservations"] = receipts
	}
	receipts[slot] = request
	original["go_development_reservation_count"] = len(receipts)
	return nil
}
