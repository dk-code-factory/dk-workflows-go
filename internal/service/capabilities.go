package service

import (
	"context"
	"database/sql"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (s *Server) capabilities(ctx context.Context) (value.Map, error) {
	observations := value.Map{}
	for _, client := range clients.Catalog() {
		repo := client.Repository()
		dir, err := s.Queue.Checkout(ctx, repo)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, err = s.verify(ctx, repo, dir); err != nil {
			return nil, err
		}
		row, err := clients.Inspect(ctx, client, dir)
		if err != nil {
			return nil, err
		}
		observations[repo] = row
	}
	return clients.Compare(observations), nil
}
