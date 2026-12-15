package tasks

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// BindDevelopment retains a compact origin reference in the existing PR
// manifest. Original workflow tasks/outcomes stay under their original identity.
// The PR route consumes this reference rather than starting another comparison.
func (s *Store) BindDevelopment(ctx context.Context, id, repository string) error {
	if !workflowID.MatchString(id) || repository == "" {
		return errors.New("invalid development origin")
	}
	return s.transaction(ctx, func(m value.Map) error {
		origin := value.Map{"request": id, "repository": repository}
		if old := m["go_development_origin"]; old != nil && !value.Equal(old, origin) {
			return errors.New("PR already binds another development origin")
		}
		m["go_development_origin"] = origin
		return nil
	})
}

func (s *Store) DevelopmentOrigin() (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	if m["go_development_origin"] == nil {
		return nil, nil
	}
	origin := value.Obj(m["go_development_origin"])
	if len(origin) != 2 || !workflowID.MatchString(value.String(origin["request"])) || !value.Text(origin["repository"]) {
		return nil, errors.New("damaged PR development origin")
	}
	return origin, nil
}
