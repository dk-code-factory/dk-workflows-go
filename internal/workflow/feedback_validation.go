package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const addressSkill = "dk-workflows:dk-pr-feedback-address"

// Match complete argument arrays against the same controller-owned recipes
// that execution uses. Only operation IDs cross the broker boundary.
func (r *Runtime) feedbackOperations(ctx context.Context, request Request, commands []any) ([]string, error) {
	if len(commands) == 0 {
		return nil, nil
	}
	ciMode, err := r.developmentCIRound(ctx, request)
	if err != nil || ciMode || request.ValidationProfile == nil || request.ValidationProfile.BroadLocation != "local" {
		return nil, errors.Join(err, errors.New("additional feedback validation requires a local validation profile"))
	}
	candidates := map[string]string{}
	add := func(id string, kind ValidationKind, cmd projectCommand) {
		tool, args, err := cmd.arguments()
		if err != nil || admitValidation(request.ValidationProfile, kind) != nil {
			return
		}
		key := value.MustDigest(append([]string{tool}, args...))
		if prior, ok := candidates[key]; ok && prior != id {
			candidates[key] = ""
			return
		}
		candidates[key] = id
	}
	for _, test := range request.ValidationProfile.TargetedTests {
		add(GoTestOperationID(test), TargetedTest, projectCommand{recipe: "go-test", test: test})
	}
	profile, err := clientFor(ctx, r.Directory)
	if err != nil {
		return nil, err
	}
	if profile != nil {
		for _, recipe := range profile.recipes {
			add(recipe.id, recipe.kind, projectCommand{client: &recipe, recipe: recipe.id})
		}
	} else {
		ids, err := projectRecipeIDs(ctx, r.Directory)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			kind, ok := projectOperationKind(id)
			if !ok {
				continue
			}
			cmd := projectCommand{recipe: id}
			if id == "go-format" {
				tree, err := projectInputTree(ctx, r.Directory)
				if err != nil {
					return nil, err
				}
				for _, path := range tree.Files {
					if strings.HasSuffix(path, ".go") {
						cmd.files = append(cmd.files, path)
					}
				}
			}
			add(id, kind, cmd)
		}
	}
	operations := []string{}
	for _, raw := range commands {
		id := candidates[value.MustDigest(raw)]
		if id == "" {
			return nil, errors.New("feedback command must identify one permitted registered validation recipe")
		}
		if !slices.Contains(operations, id) {
			operations = append(operations, id)
		}
	}
	return operations, nil
}

func (r *Runtime) selectedFeedbackOperations(ctx context.Context, request Request) ([]string, error) {
	if request.Invocation.Skill == "dk-workflows:dk-pr-iter" {
		settings, err := r.Engine.Config.Effective(request.Invocation.Skill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
		if err != nil {
			return nil, err
		}
		request.Invocation, err = config.ParseInvocation(value.Obj(settings.Options["routes"])["own_pr"])
		if err != nil {
			return nil, err
		}
	}
	if request.Invocation.Skill != "dk-workflows:dk-pr-fix" {
		return nil, nil
	}
	groups, _, err := r.Engine.Config.Plan(request.Invocation.Skill, "tasks", r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return nil, err
	}
	var commands []any
	for _, group := range groups {
		for _, call := range group {
			if call.Skill != addressSkill {
				continue
			}
			settings, err := r.Engine.Config.Effective(call.Skill, r.Repository, r.Engine.Upstream, call.Options)
			if err != nil {
				return nil, err
			}
			commands = append(commands, value.List(settings.Options["additional_validation_commands"])...)
		}
	}
	return r.feedbackOperations(ctx, request, commands)
}

// Only the owning fix round can attest to completion of its validation stages.
type feedbackValidationKey struct{}

func (r *Runtime) requireFeedbackValidation(ctx context.Context, request Request) error {
	settings, err := r.Engine.Config.Effective(addressSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return err
	}
	required, err := r.feedbackOperations(ctx, request, value.List(settings.Options["additional_validation_commands"]))
	if err != nil {
		return err
	}
	completed, _ := ctx.Value(feedbackValidationKey{}).([]string)
	for _, id := range required {
		if !slices.Contains(completed, id) {
			return errors.New("additional feedback validation requires successful owning fix stages")
		}
	}
	return nil
}
