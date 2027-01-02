// Package service bridges private local clients to retained plugin workflows.
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type installationApp interface {
	Attach(context.Context, string, servicepolicy.Gate, string) (servicepolicy.Gate, error)
	Verify(context.Context, string, string, servicepolicy.Gate) (github.AppIdentity, error)
	Discover(context.Context, servicepolicy.Source) ([]string, error)
	Changes(context.Context, servicepolicy.Gate, int64) ([]github.Change, error)
}
type Server struct {
	Log          *slog.Logger
	PollInterval time.Duration
	App          installationApp
	Locations    storage.Locations
	Queue        *scheduler.Store
	Policy       servicepolicy.Source
	Runner       plugin.Runner
	GitHub       func(repository, directory string) github.API
}

func decode(m value.Map, dst any) error {
	raw, err := value.Canonical(m)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func (s *Server) verify(ctx context.Context, repo, dir string) (servicepolicy.Gate, error) {
	if !filepath.IsAbs(dir) {
		return servicepolicy.Gate{}, errors.New("absolute checkout required")
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil || root != dir {
		return servicepolicy.Gate{}, errors.New("canonical checkout required")
	}
	gate, err := s.Policy.Admit(repo, dir)
	if err != nil {
		return servicepolicy.Gate{}, err
	}
	top, err := tasks.Git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSuffix(string(top), "\n") != dir {
		return servicepolicy.Gate{}, errors.New("checkout root required")
	}
	current, _, err := github.RepositoryContext(ctx, dir, "", "", "")
	if err != nil || current != repo {
		return servicepolicy.Gate{}, errors.New("checkout origin differs from enrolled repository")
	}
	for _, domain := range []string{"tasks", "config", "operations"} {
		path, err := s.Locations.Path(domain)
		if err != nil {
			return servicepolicy.Gate{}, err
		}
		if err := storage.OutsideCheckout(path, dir); err != nil {
			return servicepolicy.Gate{}, err
		}
		if err := storage.Outside(dir, path); err != nil {
			return servicepolicy.Gate{}, err
		}
	}
	return gate, nil
}

type submission struct {
	Key        string       `json:"key"`
	Repository string       `json:"repository"`
	Workflow   plugin.Input `json:"workflow"`
	Priority   int          `json:"priority"`
	Depends    []string     `json:"depends"`
}

func (s *Server) resolve(ctx context.Context, sub submission) (scheduler.Spec, plugin.Input, servicepolicy.Gate, error) {
	if strings.HasPrefix(sub.Key, "event:") || strings.HasPrefix(sub.Key, "parent:") {
		return scheduler.Spec{}, plugin.Input{}, servicepolicy.Gate{}, errors.New("reserved admission key")
	}
	return s.resolveTriggered(ctx, sub, nil)
}
func (s *Server) resolveTriggered(ctx context.Context, sub submission, trigger *scheduler.Trigger) (scheduler.Spec, plugin.Input, servicepolicy.Gate, error) {
	return s.resolveAdmission(ctx, sub, trigger, false)
}

func (s *Server) resolveAdmission(ctx context.Context, sub submission, trigger *scheduler.Trigger, polling bool) (scheduler.Spec, plugin.Input, servicepolicy.Gate, error) {
	repo := sub.Repository
	var spec scheduler.Spec
	var gate servicepolicy.Gate
	in, err := plugin.Normalize(sub.Workflow)
	if err != nil {
		return spec, in, gate, err
	}
	dir, err := s.Queue.Checkout(ctx, repo)
	if err != nil || dir != in.Directory {
		return spec, in, gate, errors.New("onboard the matching repository checkout first")
	}
	gate, err = s.verify(ctx, repo, dir)
	if err != nil {
		return spec, in, gate, err
	}
	pin, err := s.Queue.Installation(ctx, repo)
	if err != nil {
		return spec, in, gate, err
	}
	if s.App != nil {
		gate, err = s.App.Attach(ctx, repo, gate, pin)
		if err != nil {
			return spec, in, gate, err
		}
	} else if pin != "" {
		return spec, in, gate, errors.New("original GitHub App required")
	}
	if trigger != nil {
		if s.GitHub == nil || s.App == nil {
			return spec, in, gate, errors.New("event admission requires App")
		}
		expected := issueAdmission(repo, dir, trigger.Number)
		if trigger.Kind == "regression" {
			gate, expected, err = regressionAdmission(ctx, s.GitHub(repo, dir), gate, dir, trigger)
		} else if trigger.Kind == "pull" {
			gate, err = currentPull(ctx, s.GitHub(repo, dir), gate, trigger.Number)
			if err != nil {
				return spec, in, gate, err
			}
			var observed *scheduler.Trigger
			expected, observed = pullAdmission(gate, dir, trigger.Updated)
			if !value.Equal(observed, trigger) {
				return spec, in, gate, errors.New("PR event changed")
			}
		} else {
			gate, err = currentIssue(ctx, s.GitHub(repo, dir), gate, trigger, expected)
		}
		if err != nil {
			return spec, in, gate, err
		}
		if polling {
			sub = expected
			in, err = plugin.Normalize(expected.Workflow)
			if err != nil {
				return spec, in, gate, err
			}
		} else if !value.Equal(sub, expected) {
			return spec, in, gate, errors.New("invalid event admission")
		}
	}
	if err = gate.CheckIntake(); err != nil {
		return spec, in, gate, err
	}
	spec = scheduler.Spec{Trigger: trigger, Repository: repo, Policy: gate.Digest(), Key: sub.Key, Priority: sub.Priority, Depends: sub.Depends}
	if in.PR != "" {
		if s.GitHub == nil {
			return spec, in, gate, errors.New("PR jobs require a verified GitHub App installation")
		}
		if _, err = tasks.Identity(repo, in.PR); err != nil {
			return spec, in, gate, err
		}
		pull, err := github.FetchLifecyclePull(gate.Bind(ctx), s.GitHub(repo, dir), repo, in.PR)
		if err != nil {
			return spec, in, gate, err
		}
		spec.PR = pull.Number
		spec.Branch = pull.HeadRef
		spec.BranchRepository = "github.com/" + strings.ToLower(pull.HeadRepository)
	} else {
		ref, err := tasks.Git(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
		if err != nil {
			return spec, in, gate, errors.New("local assignment requires a named checkout branch")
		}
		spec.BranchRepository = repo
		spec.Branch = strings.TrimPrefix(strings.TrimSuffix(string(ref), "\n"), "refs/heads/")
	}
	if in.Skill == config.DevelopSkill {
		if !in.ManagedWorkspace {
			return spec, in, gate, errors.New("service development requires a managed workspace")
		}
		if s.GitHub == nil && (in.Development.Issue != "" || in.Development.InitialPublication != nil) {
			return spec, in, gate, errors.New("remote development requires a verified GitHub App installation")
		}
	}
	raw, err := value.Canonical(in)
	if err != nil {
		return spec, in, gate, err
	}
	spec.Input, err = value.Object(raw)
	return spec, in, gate, err
}

func (s *Server) Handle(ctx context.Context, action string, args value.Map) (value.Map, error) {
	switch action {
	case "release":
		return s.release(ctx, args)
	case "improvements":
		if len(args) != 1 || !value.Text(args["repository"]) {
			return nil, errors.New("expected enrolled repository")
		}
		return s.improvements(ctx, value.String(args["repository"]), false)
	case "capabilities":
		if len(args) != 0 {
			return nil, errors.New("unexpected capability options")
		}
		return s.capabilities(ctx)
	case "report":
		if len(args) != 0 {
			return nil, errors.New("unexpected report options")
		}
		report, err := s.Queue.Report(ctx)
		if err != nil {
			return nil, err
		}
		return value.Map{"report": report}, nil
	case "coordinate":
		return s.coordinate(ctx, args)
	case "submit":
		var sub submission
		if err := decode(args, &sub); err != nil {
			return nil, err
		}
		spec, _, _, err := s.resolve(ctx, sub)
		if err != nil {
			return nil, err
		}
		job, err := s.Queue.Submit(ctx, spec)
		if err != nil {
			return nil, err
		}
		return value.Map{"job": job}, nil
	case "discover":
		if len(args) != 0 || s.App == nil {
			return nil, errors.New("discovery requires a configured GitHub App")
		}
		repos, err := s.App.Discover(ctx, s.Policy)
		if err != nil {
			return nil, err
		}
		return value.Map{"repositories": repos}, nil
	case "onboard":
		repo, dir := value.String(args["repository"]), value.String(args["directory"])
		if len(args) != 2 {
			return nil, errors.New("repository and directory required")
		}
		gate, err := s.verify(ctx, repo, dir)
		if err != nil {
			return nil, err
		}
		if s.App != nil {
			identity, err := s.App.Verify(ctx, repo, dir, gate)
			if err != nil {
				return nil, err
			}
			if err := s.Queue.PinInstallation(ctx, repo, dir, value.MustDigest(identity)); err != nil {
				return nil, err
			}
			return value.Map{"repository": repo, "policy": gate.Digest(), "registered": true, "identity": identity}, nil
		}
		pin, err := s.Queue.Installation(ctx, repo)
		if err == nil && pin != "" {
			return nil, errors.New("original GitHub App required")
		}
		if err := s.Queue.Register(ctx, repo, dir); err != nil {
			return nil, err
		}
		return value.Map{"repository": repo, "policy": gate.Digest(), "registered": true}, nil
	case "queue":
		if args["all"] == true {
			if len(args) != 1 {
				return nil, errors.New("complete queue export cannot use a cursor")
			}
			jobs, err := s.Queue.Snapshot(ctx)
			if err != nil {
				return nil, err
			}
			result := value.Map{"jobs": jobs, "digest": value.MustDigest(jobs)}
			data, err := json.Marshal(value.Map{"result": result})
			if err != nil || len(data)+1 >= maxFrame {
				return nil, errors.New("complete queue export exceeds service frame limit")
			}
			return result, nil
		}
		var page struct {
			After int64 `json:"after"`
			All   bool  `json:"all"`
		}
		if err := decode(args, &page); err != nil {
			return nil, err
		}
		jobs, err := s.Queue.List(ctx, page.After, 100)
		if err != nil {
			return nil, err
		}
		return value.Map{"jobs": jobs}, nil
	case "status":
		if len(args) == 1 && value.Text(args["id"]) {
			if parent, err := s.Queue.Parent(ctx, value.String(args["id"])); err != nil || parent != nil {
				return parent, err
			}
			job, err := s.Queue.Get(ctx, value.String(args["id"]))
			if err != nil {
				return nil, err
			}
			result := value.Map{"job": job}
			if handoff, err := s.Queue.Handoff(ctx, job.ID); err != nil {
				return nil, err
			} else if handoff != nil {
				result["handoff"] = handoff
			}
			if blocker := plugin.ServiceBlocker(s.Locations, job.Workflow); blocker != nil {
				result["blocker"] = blocker
			}
			return result, nil
		}
	case "maintenance", "emergency", "reset-stop", "health", "pause", "drain", "resume":
	default:
		return nil, errors.New("unknown service operation")
	}
	if len(args) != 0 {
		return nil, errors.New("unexpected service arguments")
	}
	if action == "maintenance" || action == "emergency" || action == "reset-stop" {
		if err := s.Queue.Stop(ctx, action); err != nil {
			return nil, err
		}
		if s.Log != nil {
			s.Log.Warn("operator control", "action", action)
		}
	}
	if mode := map[string]string{"pause": "paused", "drain": "draining", "resume": "active"}[action]; mode != "" {
		if err := s.Queue.Mode(ctx, mode); err != nil {
			return nil, err
		}
	}
	if action == "health" {
		if err := s.Policy.Validate(); err != nil {
			return nil, err
		}
	}
	status, err := s.Queue.Status(ctx)
	if err != nil {
		return nil, err
	}
	result := value.Map{"status": status, "healthy": true}
	if s.App != nil {
		polls, err := s.Queue.Polls(ctx)
		if err != nil {
			return nil, err
		}
		result["polls"] = polls
	}
	return result, nil
}

func (s *Server) run(ctx context.Context, c scheduler.Claim) (state string) {
	failure := "blocked"
	if c.Recovering {
		failure = "interrupted"
	}
	var in plugin.Input
	var id, linked string
	reason := "admission"
	defer func() {
		if state == "succeeded" {
			reason = ""
		}
		s.record(c, id, in, linked, reason)
		if s.Log != nil {
			s.Log.Info("workflow stopped", "job", c.ID, "repository", c.Repository, "workflow", id, "state", state, "reason", reason)
		}
	}()
	if err := decode(c.Spec.Input, &in); err != nil {
		return failure
	}
	spec, in, gate, err := s.resolveTriggered(ctx, submission{c.Spec.Key, c.Repository, in, c.Priority, c.Spec.Depends}, c.Spec.Trigger)
	if err != nil || !value.Equal(spec, c.Spec) {
		return failure
	}
	reason = "reservation"
	id, err = s.Queue.Reserve(ctx, c)
	if err != nil {
		return "interrupted"
	}
	reason = "manager"
	gate = gate.WithControls(s.Queue.Controls(c))
	if gate.Regression() != "" {
		origin := gate
		gate = gate.WithRegressionCheck(func(call context.Context) error {
			fresh, _, err := regressionAdmission(call, s.GitHub(c.Repository, in.Directory), origin, in.Directory, c.Spec.Trigger)
			if err != nil || fresh.Digest() != origin.Digest() {
				return errors.Join(err, errors.New("post-merge failure or target changed"))
			}
			return nil
		})
	}
	var prior pending
	runCtx := servicepolicy.WithEffectCheck(gate.Bind(ctx), func(call context.Context) error { return prior.check(call) })
	manager, err := plugin.New(runCtx, s.Locations, s.Runner)
	if err != nil {
		return "interrupted"
	}
	manager.DevelopmentRunner = s.Runner
	manager.GitHub = s.GitHub
	defer func() {
		end, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := manager.Close(end); err != nil {
			state = "interrupted"
		}
	}()
	reason = "retained_attempt"
	_, linked, err = manager.ServiceRecord(ctx, id, in)
	if err != nil || activeAttempt(s.Locations, c.Repository, id, in, linked) != nil {
		return "interrupted"
	}
	reason = "publication"
	prior, err = outstanding(s.Locations, c.Repository, id, in, linked)
	if s.GitHub != nil {
		prior.journal.ReviewAPI = s.GitHub(c.Repository, in.Directory)
	}
	if err != nil {
		return "interrupted"
	}
	reason = "launch"
	if _, err := manager.RunReserved(runCtx, id, in, c.Admitted, func() error { return s.Queue.Bind(ctx, c, id) }); err != nil {
		return "interrupted"
	}
	nextSample := time.Now()
	reason = "wait"
	for ctx.Err() == nil {
		status, err := manager.Wait(runCtx, id, 10*time.Second)
		if err != nil {
			return "interrupted"
		}
		switch state := value.String(status["state"]); state {
		case "running", "queued":
			if time.Now().After(nextSample) {
				s.observe(ctx, c, id, in, linked, "")
				nextSample = time.Now().Add(time.Minute)
			}
			continue
		case "succeeded", "blocked", "failed", "canceled":
			reason = "reconciliation"
			_, linked, err = manager.ServiceRecord(ctx, id, in)
			if err != nil || activeAttempt(s.Locations, c.Repository, id, in, linked) != nil || prior.check(gate.Bind(ctx)) != nil {
				return "interrupted"
			}
			reason = "publication"
			fresh, err := outstanding(s.Locations, c.Repository, id, in, linked)
			fresh.journal.ReviewAPI = prior.journal.ReviewAPI
			if err != nil || fresh.check(gate.Bind(ctx)) != nil {
				return "interrupted"
			}
			if t := c.Spec.Trigger; t != nil && (t.Kind == "pull" || (t.Kind == "issue" || t.Kind == "regression") && linked != "") || strings.HasPrefix(c.Spec.Key, "parent:") && (linked != "" || c.Spec.PR != 0) {
				reason = "pr_handoff"
				n := c.Spec.PR
				if linked != "" {
					if _, err = fmt.Sscanf(linked, "https://"+c.Repository+"/pull/%d", &n); err != nil || linked != fmt.Sprintf("https://%s/pull/%d", c.Repository, n) {
						return "interrupted"
					}
				}
				if err = s.Queue.TrackPull(ctx, c, n); err != nil {
					return "interrupted"
				}
			}
			reason = "workflow_" + state
			return state
		default:
			return "interrupted"
		}
	}
	return "interrupted"
}

func (s *Server) dispatch(ctx context.Context) error {
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer workers.Wait()
	defer cancel()
	failed := make(chan error, 1)
	if s.App != nil {
		workers.Go(func() {
			if err := s.poll(ctx); err != nil {
				select {
				case failed <- err:
				case <-ctx.Done():
				}
			}
		})
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		c, err := s.Queue.Claim(ctx)
		if err == nil {
			workers.Go(func() {
				if s.Log != nil {
					s.Log.Info("workflow claimed", "job", c.ID, "repository", c.Repository, "recovery", c.Recovering, "policy", c.Spec.Policy)
				}
				jobCtx, stop := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() {
					defer close(done)
					ticker := time.NewTicker(250 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-jobCtx.Done():
							return
						case <-ticker.C:
							if err := s.Queue.Controls(c).Check(jobCtx); err != nil {
								stop()
								return
							}
						}
					}
				}()
				state := s.run(jobCtx, c)
				stop()
				<-done
				end, stop := context.WithTimeout(context.Background(), 10*time.Second)
				defer stop()
				if err := s.Queue.Finish(end, c, state); err != nil {
					select {
					case failed <- fmt.Errorf("retire service job: %w", err):
					default:
					}
				}
			})
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		if !errors.Is(err, scheduler.ErrIdle) {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-tick.C:
		}
	}
}
