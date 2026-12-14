package main

import (
	"context"
	"errors"
	"io"
	"net/url"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func suggestionCommand(ctx context.Context, sub, owner, repository, pr, directory, upstream, operation string, input, options value.Map, out io.Writer, loc storage.Locations) error {
	j, err := publication.New(loc, directory)
	if err != nil {
		return err
	}
	if sub == "commit" || sub == "reconcile" || ((sub == "dismiss" || sub == "prepare-dismiss") && operation != "") {
		retained, err := j.Load(operation)
		if err != nil {
			return err
		}
		kind := value.Obj(retained["request"])["kind"]
		if kind != "commit-suggestion" && kind != "dismiss-suggestion" {
			return errors.New("operation is not a suggestion commit")
		}
		retainedPR := value.String(value.Obj(retained["request"])["target"])
		if pr != "" && pr != retainedPR {
			return errors.New("operation PR disagrees with requested PR")
		}
		pr = retainedPR
	}
	repository, upstream, err = github.RepositoryContext(ctx, directory, repository, pr, upstream)
	if err != nil {
		return err
	}
	u, err := url.Parse(pr)
	if err != nil || u.Host == "" {
		return errors.New("canonical PR URL required")
	}
	loader := config.Loader{Locations: loc}
	p := publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: github.CLI{Host: u.Host, Directory: directory}, Authorize: publication.ConfigAuthorization(loader, owner, repository, upstream, nil)}, Web: github.WebSessionFromEnvironment(), Validate: publication.SuggestionCIValidation(loader, repository, upstream, options)}
	if operation != "" {
		input = value.Merge(input, value.Map{"operation": operation})
	}
	result, err := (publication.SuggestionActions{Publisher: p, Journal: j}).Execute(ctx, sub, pr, input)
	if err != nil {
		return err
	}
	if (sub == "commit" || sub == "reconcile") && value.Text(value.Obj(result["receipt"])["commit"]) {
		r := workflow.Runtime{Engine: &workflow.Engine{Config: loader, Repository: repository, Upstream: upstream}, API: p.API, Locations: loc, Repository: repository, PR: pr, Directory: directory}
		result, err = r.ValidateSuggestion(ctx, result)
	}
	if emitErr := emit(out, result); emitErr != nil {
		return emitErr
	}
	return err
}
