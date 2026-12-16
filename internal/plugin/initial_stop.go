package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func initialPublicationTerminal(code string) bool {
	return code == "pr_closed" || code == "pr_merged" || code == "branch_deleted"
}

// Inspect every joined branch rather than only the first errors.As match.
func initialPublicationTerminalCause(cause error) string {
	if cause == nil {
		return ""
	}
	if lifecycle, ok := cause.(*github.LifecycleError); ok && initialPublicationTerminal(lifecycle.Code) {
		return lifecycle.Code
	}
	if joined, ok := cause.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if code := initialPublicationTerminalCause(child); code != "" {
				return code
			}
		}
	} else if wrapped, ok := cause.(interface{ Unwrap() error }); ok {
		return initialPublicationTerminalCause(wrapped.Unwrap())
	}
	return ""
}

// DevelopmentIterationTerminal classifies wrapped/joined typed observations;
// ordinary optional errors do not cancel a live development iteration.
func DevelopmentIterationTerminal(cause error) bool {
	return initialPublicationTerminalCause(cause) != ""
}

// InitialPublicationStop retains a terminal lifecycle observation in the existing
// workflow control. Reopening/recreation cannot revive this original authority.
func InitialPublicationStop(ctx context.Context, control *tasks.Workflow, id string, publication *InitialPublication, cause error) error {
	if control == nil || publication == nil {
		return cause
	}
	code := initialPublicationTerminalCause(cause)
	if !initialPublicationTerminal(code) {
		return cause
	}
	record := value.Map{"version": 1, "request": id, "publication": value.MustDigest(publication), "code": code}
	err := control.PolicyControl(context.WithoutCancel(ctx), func(m value.Map) error {
		if old, present := m["go_initial_publication_stop"]; present {
			if !value.Equal(old, record) {
				return errors.New("original initial publication stop remains binding")
			}
			return nil
		}
		m["go_initial_publication_stop"] = record
		return nil
	})
	return errors.Join(cause, err)
}
func CheckInitialPublicationStop(ctx context.Context, control *tasks.Workflow, id string, publication *InitialPublication) error {
	if control == nil || publication == nil {
		return errors.New("initial publication control/authority unavailable")
	}
	return control.InspectPolicies(ctx, func(m value.Map) error {
		raw, present := m["go_initial_publication_stop"]
		if !present {
			return nil
		}
		old := value.Obj(raw)
		if len(old) != 4 || !value.Equal(old["version"], 1) || old["request"] != id || old["publication"] != value.MustDigest(publication) || !initialPublicationTerminal(value.String(old["code"])) {
			return errors.New("initial publication stop proof damaged or newer")
		}
		return fmt.Errorf("%s: original initial publication stopped; replacement/reopening needs a new authorized action", old["code"])
	})
}

// Manual association uses the same stop slot, bound to retained admission and
// permissions. It confers no first-push/create authority and never rewrites v1.
func developmentIterationStopRecord(id string, original Input, code string) (value.Map, error) {
	if id == "" || original.Development == nil || !original.Development.LinkPR || original.Development.InitialPublication != nil || original.SelectedDevelopment == nil || original.SelectedDevelopment.Version != 1 || original.SelectedDevelopment.InputDigest == "" || original.LinkedRepository == "" || original.LinkedPR == "" {
		return nil, errors.New("development iteration original association authority unavailable")
	}
	if original.DecisionPolicies != nil && original.SelectedPolicies == nil || original.Validation != nil && original.SelectedValidation == nil {
		return nil, errors.New("development iteration original permission profile unavailable")
	}
	subject, err := tasks.Identity(original.LinkedRepository, original.LinkedPR)
	if err != nil || subject["repository"] != original.LinkedRepository || subject["pr"] != original.LinkedPR {
		return nil, errors.Join(err, errors.New("development iteration canonical association authority unavailable"))
	}
	binding := value.Map{"admission": original.SelectedDevelopment, "development": original.Development, "decision_policies": original.SelectedPolicies, "validation": original.Validation, "validation_profile": original.SelectedValidation, "association": subject}
	return value.Map{"version": 2, "request": id, "association": value.MustDigest(binding), "code": code}, nil
}

func DevelopmentIterationStop(ctx context.Context, control *tasks.Workflow, id string, original Input, cause error) error {
	if original.Development != nil && original.Development.InitialPublication != nil {
		return InitialPublicationStop(ctx, control, id, original.Development.InitialPublication, cause)
	}
	code := initialPublicationTerminalCause(cause)
	if !initialPublicationTerminal(code) {
		return cause
	}
	record, err := developmentIterationStopRecord(id, original, code)
	if err != nil || control == nil {
		return errors.Join(cause, err, errors.New("development iteration stop control/authority unavailable"))
	}
	err = control.PolicyControl(context.WithoutCancel(ctx), func(m value.Map) error {
		if old, present := m["go_initial_publication_stop"]; present {
			if !value.Equal(old, record) {
				return errors.New("original development iteration stop remains binding")
			}
			return nil
		}
		m["go_initial_publication_stop"] = record
		return nil
	})
	return errors.Join(cause, err)
}

func CheckDevelopmentIterationStop(ctx context.Context, control *tasks.Workflow, id string, original Input) error {
	if original.Development != nil && original.Development.InitialPublication != nil {
		return CheckInitialPublicationStop(ctx, control, id, original.Development.InitialPublication)
	}
	expected, err := developmentIterationStopRecord(id, original, "")
	if err != nil || control == nil {
		return errors.Join(err, errors.New("development iteration stop control/authority unavailable"))
	}
	return control.InspectPolicies(ctx, func(m value.Map) error {
		raw, present := m["go_initial_publication_stop"]
		if !present {
			return nil
		}
		old := value.Obj(raw)
		if len(old) != 4 || !initialPublicationTerminal(value.String(old["code"])) {
			return errors.New("development iteration stop proof damaged or newer")
		}
		expected["code"] = old["code"]
		if !value.Equal(old, expected) {
			return errors.New("development iteration stop proof damaged or authority changed")
		}
		return fmt.Errorf("%s: original development iteration stopped; replacement/reopening needs a new authorized action", old["code"])
	})
}

// ObserveInitialPublicationBranch retains first observed existence in the same
// original workflow control. It grants no ownership or publication permission.
func ObserveInitialPublicationBranch(ctx context.Context, control *tasks.Workflow, id string, publication *InitialPublication, repository, branch, head string) (bool, error) {
	if control == nil || publication == nil || id == "" || repository == "" || branch == "" {
		return false, errors.New("initial branch observation authority unavailable")
	}
	expected := value.Map{"version": 1, "request": id, "publication": value.MustDigest(publication), "repository": repository, "branch": branch}
	known := false
	inspect := func(m value.Map) error {
		raw, present := m["go_initial_publication_branch"]
		if !present {
			return nil
		}
		old := value.Obj(raw)
		if len(old) != 6 {
			return errors.New("initial branch observation damaged or newer")
		}
		for key, want := range expected {
			if !value.Equal(old[key], want) {
				return errors.New("initial branch observation authority changed")
			}
		}
		prior := value.String(old["head"])
		if len(prior) != 40 || strings.Trim(prior, "0123456789abcdef") != "" {
			return errors.New("initial branch observation identity damaged")
		}
		known = true
		return nil
	}
	if err := control.InspectPolicies(ctx, inspect); err != nil {
		return false, err
	}
	if known || head == "" {
		return known, nil
	}
	if len(head) != 40 || strings.Trim(head, "0123456789abcdef") != "" {
		return false, errors.New("invalid initial observed branch identity")
	}
	err := control.PolicyControl(context.WithoutCancel(ctx), func(m value.Map) error {
		if err := inspect(m); err != nil {
			return err
		}
		if !known {
			m["go_initial_publication_branch"] = value.Merge(expected, value.Map{"head": head})
			known = true
		}
		return nil
	})
	return known, err
}
