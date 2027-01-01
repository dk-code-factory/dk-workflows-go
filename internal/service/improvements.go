package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/issues"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func relatedWork(ctx context.Context, api github.API, repo, topic string) ([]string, error) {
	root := "repos/" + strings.TrimPrefix(repo, "github.com/")
	rows, err := github.Pages(ctx, api, root+"/issues?state=all", "")
	if err != nil {
		return nil, err
	}
	branches, err := github.Pages(ctx, api, root+"/branches", "")
	if err != nil {
		return nil, err
	}
	return clients.Related(topic, rows, branches)
}

func (s *Server) improvements(ctx context.Context, repo string, apply bool) (value.Map, error) {
	if s.App == nil || s.GitHub == nil || !strings.HasPrefix(repo, clients.Prefix) {
		return nil, errors.New("verified client installation required")
	}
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
	gate, err = gate.ForEvent("propose_improvements", nil)
	if err != nil {
		return nil, err
	}
	policy, err := gate.Current()
	if err != nil {
		return nil, err
	}
	matrix, err := s.capabilities(ctx)
	if err != nil {
		return nil, err
	}
	candidates := clients.Candidates(matrix, repo)
	api := s.GitHub(repo, dir)
	ctx = gate.Bind(ctx)
	for _, topic := range slices.Sorted(maps.Keys(candidates)) {
		row := value.Obj(candidates[topic])
		matches, err := relatedWork(ctx, api, repo, topic)
		if err != nil {
			return nil, err
		}
		row["related"] = matches
		mode := policy.Improvements[topic]
		if !apply || mode == "" || len(matches) > 0 || row["intentional_difference"] == true {
			continue
		}
		receipt, err := s.publishImprovement(ctx, gate, api, dir, row, topic, mode)
		if err != nil {
			return nil, err
		}
		row["issue"] = receipt
	}
	return value.Map{"candidates": candidates, "matrix": matrix["digest"]}, nil
}

func (s *Server) publishImprovement(ctx context.Context, g servicepolicy.Gate, api github.API, dir string, row value.Map, topic, mode string) (value.Map, error) {
	repo := g.Repository()
	policy, err := g.Current()
	if err != nil {
		return nil, err
	}
	if policy.Improvements[topic] != mode || mode != "issue" && mode != "implement" || !policy.Intake["propose_improvements"] {
		return nil, errors.New("missing improvement policy")
	}
	if err := servicepolicy.Check(ctx, repo, "manage_backlog", "create_issues"); err != nil {
		return nil, err
	}
	labels := []any{}
	if mode == "implement" {
		if !policy.Intake["initiate_improvements"] || policy.Issues == "disabled" || !policy.Permissions["edit_code"] || !policy.Permissions["validate"] {
			return nil, errors.New("unattended improvement disabled")
		}
		if policy.Issues == "labeled" {
			labels = append(labels, policy.IssueLabel)
		}
	} else if policy.Issues == "all" {
		return nil, errors.New("issue-only improvement conflicts with all-issue implementation")
	}
	selector := value.Map{"labels": labels, "assignees": []any{}}
	controller := issues.Controller{Loader: config.Loader{Locations: s.Locations}, API: api, Repository: repo, Directory: dir}
	fields := value.Map{"title": "[coverage/" + topic + "] Verify regression coverage for " + topic, "body": "## Problem\n\nThe source and documentation scan identified " + topic + " at revision " + value.String(row["revision"]) + ". The test scan found no matching reference. Existing coverage may use different terminology.\n\n## Expected behavior\n\n" + value.String(row["recommendation"])}
	draft, err := controller.Context(ctx, selector, nil)
	if err != nil {
		return nil, err
	}
	if value.Obj(draft["source"])["template"] != nil || value.Obj(draft["source"])["head"] != row["revision"] {
		return nil, errors.New("template or revision requires manual improvement assessment")
	}
	journal, err := publication.New(s.Locations, dir)
	if err != nil {
		return nil, err
	}
	prior, err := journal.Operations(repo)
	if err != nil {
		return nil, err
	}
	for _, op := range prior {
		req := value.Obj(op["request"])
		if req["kind"] == "create-issue" && value.Obj(value.Obj(req["approved"])["fields"])["title"] == fields["title"] && op["status"] != "prepared" {
			return controller.Execute(ctx, value.String(op["operation"]), nil, true)
		}
	}
	op, err := controller.Prepare(ctx, value.Map{"issue": selector, "context": draft["context"], "fields": fields}, nil)
	if err != nil {
		return nil, err
	}
	ctx = servicepolicy.WithEffectCheck(ctx, func(call context.Context) error {
		status, err := s.Queue.Status(call)
		if err != nil || status.Mode != "active" || status.Stop != "" {
			return errors.New("service stopped")
		}
		matches, err := relatedWork(call, api, repo, topic)
		if err != nil || len(matches) > 0 {
			return errors.Join(err, errors.New("related work changed"))
		}
		head, err := tasks.Git(call, dir, "rev-parse", "HEAD")
		if err != nil || strings.TrimSpace(string(head)) != row["revision"] {
			return errors.New("improvement source changed")
		}
		return servicepolicy.Check(call, repo, "manage_backlog", "create_issues")
	})
	return controller.Execute(ctx, value.String(op["operation"]), value.Map{"approved": true, "action": "create-issue", "request_hash": op["request_hash"], "source": "operator improvement policy " + g.Digest() + " " + topic + " " + mode}, false)
}
