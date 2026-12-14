package publication

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SuggestionCIValidation admits only explicit CI rounds. It never converts
// caller-supplied test assertions into validation receipts. Configured local
// commands require the future controlled validation executor, not a shell.
func SuggestionCIValidation(loader config.Loader, repository, upstream string, options value.Map) func(context.Context, value.Map) error {
	return func(ctx context.Context, request value.Map) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		settings, err := loader.Effective("dk-workflows:dk-pr-feedback-address", repository, upstream, options)
		if err != nil {
			return err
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
