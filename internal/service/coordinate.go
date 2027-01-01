package service

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (s *Server) coordinate(ctx context.Context, args value.Map) (value.Map, error) {
	var group struct {
		Key      string `json:"key"`
		Children []struct {
			Repository   string       `json:"repository"`
			Workflow     plugin.Input `json:"workflow"`
			After        []string     `json:"after"`
			RequireMerge bool         `json:"require_merge"`
			Priority     int          `json:"priority"`
		} `json:"children"`
	}
	if err := decode(args, &group); err != nil {
		return nil, err
	}
	if len(group.Children) > 64 {
		return nil, errors.New("too many children")
	}
	var children []scheduler.Child
	for _, child := range group.Children {
		spec, in, gate, err := s.resolve(ctx, submission{Key: group.Key, Repository: child.Repository, Workflow: child.Workflow, Priority: child.Priority})
		if err != nil {
			return nil, err
		}
		if child.RequireMerge {
			policy, err := gate.Current()
			if err != nil || s.App == nil || !policy.Permissions["monitor_merges"] || in.PR == "" && (in.Development == nil || in.Development.InitialPublication == nil) {
				return nil, errors.New("merge tracking requires an App, monitoring and a PR or initial publication")
			}
		}
		children = append(children, scheduler.Child{Spec: spec, After: child.After, RequireMerge: child.RequireMerge})
	}
	id, err := s.Queue.Coordinate(ctx, group.Key, children)
	if err != nil {
		return nil, err
	}
	return s.Queue.Parent(ctx, id)
}
