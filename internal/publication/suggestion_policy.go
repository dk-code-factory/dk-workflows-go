package publication

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SuggestionCIValidation admits only explicit CI rounds. It never converts
// caller-supplied test assertions into validation receipts. Configured local
// commands and local test selections require evidence for the remote candidate;
// this entry does not invoke the local validation broker on different bytes.
func SuggestionCIValidation(loader config.Loader, repository, upstream string, options value.Map, invocation ...*config.ValidationOptions) func(context.Context, value.Map) error {
	return func(ctx context.Context, request value.Map) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		settings, err := loader.Effective("dk-workflows:dk-pr-feedback-address", repository, upstream, options)
		if err != nil {
			return err
		}
		var selected *config.ValidationOptions
		if len(invocation) > 0 {
			selected = invocation[0]
		}
		profile, err := loader.Validation(repository, upstream, selected)
		if err != nil {
			return err
		}
		if profile.BroadLocation != "ci" || len(profile.TargetedTests) != 0 {
			return errors.New("suggestion commits require CI validation without pending controlled local tests")
		}
		if request["validation"] != "ci" {
			return errors.New("suggestion commits require explicit CI validation; local validation execution is unavailable")
		}
		if len(value.List(settings.Options["additional_validation_commands"])) != 0 {
			return errors.New("configured additional validation commands require a controlled executor before suggestion publication")
		}
		_, err = loader.Effective("dk-workflows:dk-ci", repository, upstream, nil)
		return err
	}
}
