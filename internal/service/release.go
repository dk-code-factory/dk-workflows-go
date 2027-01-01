package service

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/releases"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (s *Server) release(ctx context.Context, args value.Map) (value.Map, error) {
	var request releases.Request
	if err := decode(args, &request); err != nil {
		return nil, err
	}
	if s.App == nil || s.GitHub == nil {
		return nil, errors.New("release requires verified installation")
	}
	repo := request.Repository
	dir, err := s.Queue.Checkout(ctx, repo)
	if err != nil {
		return nil, err
	}
	gate, err := s.verify(ctx, repo, dir)
	if err != nil {
		return nil, err
	}
	pin, err := s.Queue.Installation(ctx, repo)
	if err != nil {
		return nil, err
	}
	gate, err = s.App.Attach(ctx, repo, gate, pin)
	if err != nil {
		return nil, err
	}
	if err = gate.CheckIntake(); err != nil {
		return nil, err
	}
	journal, err := publication.New(s.Locations, dir)
	if err != nil {
		return nil, err
	}
	ctx = servicepolicy.WithEffectCheck(ctx, func(call context.Context) error {
		status, err := s.Queue.Status(call)
		if err != nil || status.Mode != "active" || status.Stop != "" {
			return errors.New("release dispatch stopped")
		}
		return nil
	})
	controller := releases.Controller{Directory: dir, API: s.GitHub(repo, dir), Journal: journal, Gate: gate}
	return controller.Execute(ctx, request)
}
