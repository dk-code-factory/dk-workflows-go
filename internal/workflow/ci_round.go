package workflow

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) developmentCIRound(ctx context.Context, request Request) (bool, error) {
	if r.PR == "" || request.development == nil {
		return false, nil
	}
	profile := request.ValidationProfile
	if profile == nil {
		selected, err := r.Engine.Config.Validation(r.Repository, r.Engine.Upstream, request.Validation)
		if err != nil {
			return false, err
		}
		profile = &selected
	}
	if err := profile.Validate(); err != nil {
		return false, err
	}
	original := request.development.Original.SelectedValidation
	if err := original.Validate(); err != nil {
		return false, err
	}
	if gate, ok := servicepolicy.Bound(ctx); ok {
		policy, err := gate.Current()
		if err != nil {
			return false, err
		}
		if policy.Validation != "isolated" {
			return true, nil
		}
	}
	return profile.BroadLocation == "ci" || original.BroadLocation == "ci", nil
}

func (r *Runtime) openCIObservation(request Request, p github.Pull, rerun string) (*ci.Observation, ci.WaitOptions, error) {
	var options value.Map
	if request.Invocation.Skill == "dk-workflows:dk-ci" {
		options = request.Invocation.Options
	}
	settings, err := r.Engine.Config.Effective("dk-workflows:dk-ci", r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, ci.WaitOptions{}, err
	}
	extension := value.Int(settings.Options["pending_extension_seconds"])
	if value.Int(settings.Options["max_pending_extensions"]) == 0 {
		extension = 0
	}
	opts := ci.Options{Timeout: time.Duration(value.Int(settings.Options["timeout_seconds"])) * time.Second, Extension: time.Duration(extension) * time.Second, RetryDenied: value.Bool(request.Inputs["retry_denied"]), Rerun: rerun}
	if rerun != "" {
		opts.Journal, err = r.publicationJournal()
		if err != nil {
			return nil, ci.WaitOptions{}, err
		}
	}
	observation, err := ci.Open(r.Locations, r.Directory, p.URL, p.Head, opts)
	return observation, ci.WaitOptions{ClassificationTimeout: time.Duration(value.Int(settings.Options["classification_timeout_seconds"])) * time.Second, Poll: time.Duration(value.Int(settings.Options["poll_interval_seconds"])) * time.Second, NoChecksGrace: time.Duration(value.Int(settings.Options["no_checks_grace_seconds"])) * time.Second}, err
}

// requireCIRound gates implementation admission and each owned source effect.
// It never sleeps, schedules repairs/reruns or consumes/reset their allowances.
// The ordinary dk-ci observer remains the polling owner. Targeted test recipes
// do not call this source-write gate and remain usable while CI is pending.
func (r *Runtime) requireCIRound(ctx context.Context, request Request) error {
	return r.checkCIRound(ctx, request, (*ci.Observation).AdmitImplementation)
}

// Integration incorporates external work under its existing controller identity;
// it must recheck CI without consuming a later implementation assignment's slot.
func (r *Runtime) inspectCIRound(ctx context.Context, request Request) error {
	return r.checkCIRound(ctx, request, nil)
}

func (r *Runtime) checkCIRound(ctx context.Context, request Request, checkOwner func(*ci.Observation, string) error) (err error) {
	defer func() {
		if a := request.development; a != nil {
			err = plugin.DevelopmentIterationStop(ctx, a.Control, a.ID, a.Original, err)
		}
		err = observeDevelopmentStop(ctx, err)
	}()
	selected, err := r.developmentCIRound(ctx, request)
	if err != nil || !selected {
		return err
	}
	if err = checkDevelopmentStop(ctx, request); err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pin, err := ci.ReadMetadata(r.Locations, r.Directory, r.Repository, r.PR, value.Bool(request.Inputs["retry_denied"]), func() (github.LifecyclePin, error) {
		return github.ObserveLifecycle(call, r.API, r.Repository, r.PR)
	})
	if err != nil {
		return err
	}
	o, _, err := r.openCIObservation(request, pin.Pull, "")
	if err != nil {
		return err
	}
	defer o.Close()
	defer func() {
		if errors.Is(err, github.ErrAccessDenied) {
			err = errors.Join(err, o.Denied())
		}
	}()
	snapshot, err := github.RoundSnapshot(call, r.API, pin.Pull)
	if err != nil {
		return err
	}
	fresh, err := github.ObserveLifecycle(call, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	if err = pin.Check(fresh, true, true, true); err != nil {
		return err
	}
	if expected := request.ciFailureRound; expected != nil && (expected["head"] != snapshot["head"] || !value.Equal(expected["workflows"], snapshot["workflows"])) {
		return errors.New("CI repair failure attempt changed; needs-refresh")
	}
	if _, err = o.Update(snapshot, nil); err != nil {
		return err
	}
	if !o.RepairAllowed() {
		return errors.New("published CI head/attempt is incomplete; wait for all round checks before another implementation round")
	}
	if checkOwner != nil {
		return checkOwner(o, request.ID)
	}
	return nil
}
