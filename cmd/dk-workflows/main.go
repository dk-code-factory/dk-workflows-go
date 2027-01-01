// dk-workflows executes the deterministic Go runtime. No interpreter is used.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/issues"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Only the separately built, opt-in acceptance executable registers this hook.
var configureLiveExercise func(context.Context, *workflow.Runtime, *workflow.SDKWorker, workflow.Request) error
var validateLiveExerciseLaunch func([]string) error
var validateLiveExerciseAdmission func(plugin.Input) error

func main() {
	if validateLiveExerciseLaunch != nil {
		if err := validateLiveExerciseLaunch(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	args := os.Args[1:]
	structured := len(args) > 0 && args[0] == "--diagnostics-json"
	if structured {
		args = args[1:]
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := runCLI(ctx, args, os.Stdout, os.Stderr, storage.Default(), structured); e != nil {
		os.Exit(cliExitCode(args, e))
	}
}
func runCLI(ctx context.Context, args []string, out, stderr io.Writer, loc storage.Locations, structured bool) error {
	log := stderr
	if structured {
		log = io.Discard
	}
	err := command(ctx, args, out, log, loc)
	if err == nil {
		return nil
	}
	switch {
	case structured && len(args) >= 2 && args[0] == "publication" && args[1] == "prepare":
		_ = emit(stderr, diagnostics.Preparation(err, args))
	case structured || len(args) >= 2 && args[0] == "task" && (args[1] == "next-actions" || args[1] == "spending"):
		_ = emit(stderr, diagnostics.CLI(err, args))
	case isCIWait(args):
		if cliExitCode(args, err) == 2 {
			_ = json.NewEncoder(stderr).Encode(value.Map{"result": "error", "message": err.Error()})
		}
	default:
		fmt.Fprintln(stderr, err)
	}
	return err
}
func emit(out io.Writer, v any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(v)
}
func read(path string) (value.Map, error) {
	if path == "" {
		return value.Map{}, nil
	}
	return storage.Read(path)
}
func taskStore(loc storage.Locations, repo, pr, dir string) (*tasks.Store, error) {
	if pr == "" {
		return tasks.NewRepository(loc, repo, dir)
	}
	return tasks.New(loc, repo, pr, dir)
}
func command(ctx context.Context, args []string, out, diagnostics io.Writer, loc storage.Locations) error {
	if len(args) > 0 && (args[0] == "serve" || args[0] == "service") {
		return serviceCommand(ctx, args, os.Stdin, out, diagnostics, loc)
	}
	if len(args) > 0 && args[0] == "develop" {
		return developCommand(ctx, args[1:], out, diagnostics, loc)
	}
	if len(args) > 0 && args[0] == "plugin" {
		return pluginCommand(ctx, args[1:], os.Stdin, out, diagnostics, loc)
	}
	if len(args) == 0 {
		return errors.New("usage: dk-workflows catalog|features|config|setup|plan|state|task|instructions|preferences|decisions|publication|suggestion|issue|pr|feedback|commit|ci|runtime|run|develop|plugin|serve|service")
	}
	op := args[0]
	args = args[1:]
	sub := ""
	if op == "instructions" || op == "issue" || op == "pr" || op == "task" || op == "preferences" || op == "publication" || op == "commit" || op == "feedback" || op == "suggestion" || op == "ci" || op == "runtime" || op == "decisions" {
		if len(args) == 0 {
			return fmt.Errorf("%s subcommand required", op)
		}
		sub = args[0]
		args = args[1:]
	}
	if op == "task" {
		switch sub {
		case "spec", "hook-spec", "skill-spec", "finalizer-plan", "finalizer-spec", "invocation-spec":
			return taskSpecCommand(ctx, sub, args, out, diagnostics, loc)
		}
	}
	if op == "commit" && sub == "policy" {
		return commitPolicyCommand(ctx, args, out, diagnostics, loc)
	}
	if op == "pr" && sub == "approver-handoff" {
		return approverHandoff(ctx, args, out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && (args[0] == "show" || args[0] == "preflight" || args[0] == "skill-show" || args[0] == "skill-plan" || args[0] == "skill-preflight") {
		return skillCommand(ctx, args[0], args[1:], out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && (args[0] == "history" || args[0] == "request-show") {
		return configHistoryCommand(ctx, args[0], args[1:], out, diagnostics, loc)
	}
	if op == "setup" && len(args) > 0 && args[0] == "report" {
		return nativeInspection(ctx, "setup report", args[1:], out, diagnostics, loc)
	}
	if op == "commit" && sub == "draft" {
		return nativeInspection(ctx, "commit draft", args, out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && args[0] == "inspect" {
		return nativeInspection(ctx, "config inspect", args[1:], out, diagnostics, loc)
	}
	if op == "config" && len(args) > 1 && args[0] == "request" {
		return configRequestCommand(ctx, args[1], args[2:], out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && args[0] == "apply" {
		return configRequestCommand(ctx, "apply", args[1:], out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && args[0] == "scope" {
		return scopeCommand(ctx, args[1:], out, diagnostics, loc)
	}
	if op == "config" && len(args) > 0 && args[0] == "behavior-show" {
		return behaviorCommand(ctx, args[1:], out, diagnostics, loc)
	}
	if op == "ci" && sub == "flakes" {
		return flakesCommand(ctx, args, out, diagnostics, loc)
	}
	if op == "ci" && sub == "retry" {
		return retryCommand(ctx, args, out, diagnostics, loc)
	}
	if op == "ci" && sub == "wait" {
		return waitCommand(ctx, args, out, diagnostics, loc)
	}
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	repo := flags.String("repository", "", "canonical HOST/OWNER/REPO or preference remote:/path: identity")
	pr := flags.String("pr", "", "canonical PR URL")
	directory := flags.String("directory", ".", "checkout directory")
	skill := flags.String("skill", "dk-workflows:dk-pr-review", "fully qualified skill")
	upstream := flags.String("upstream", "", "upstream repository configuration identity")
	analysisOnly := flags.Bool("analysis-only", false, "withhold assessed rejection handoff")
	optionsPath := flags.String("options", "", "invocation options JSON file")
	kind := flags.String("kind", "tasks", "plan kind or publication kind")
	outputPath := flags.String("output", "", "private preference handoff file")
	inputPath := flags.String("input", "", "request/spec/proposal JSON file")
	specPath := flags.String("spec", "", "task specification JSON file")
	mode := flags.String("mode", "review", "preference application mode")
	runtimeDir := flags.String("runtime", "", "prepared native SDK runtime directory")
	provider := flags.String("provider", "codex", "native provider: codex or claude")
	model := flags.String("model", "", "native model")
	concurrency := flags.Int("concurrency", 4, "global native leaf concurrency")
	write := flags.Bool("write", false, "allow Go source editing tools for assigned implementation leaves")
	headless := flags.Bool("headless", false, "use the provider-supported native headless login flow")
	run := flags.String("run", "", "retained process run identity")
	cycle := flags.String("cycle", "", "retained review cycle identity")
	recoverID := flags.String("recover", "", "explicit active claim to recover")
	repairCI := flags.Bool("ci-repair", false, "reserve a CI repair in the retained run")
	rerunCI := flags.Bool("ci-rerun", false, "reserve a CI rerun for the exact head")
	targetRef := flags.String("target", "", "target revision for commit inspection or issue evaluation")
	taskHead := flags.String("head", "", "commit series head or exact head for a CI rerun reservation")
	retry := flags.Bool("retry", false, "reserve one task retry")
	fresh := flags.Bool("fresh", false, "bypass completed task reuse; retain claims and budgets")
	reuseContract := flags.String("reuse-contract", "", "assert pinned external runtime/profile/plugins/backend/tools/callback inputs by version or digest; empty disables run reuse")
	compact := flags.Bool("compact", false, "omit repeated task assignments and expanded findings")
	explain := flags.Bool("explain", false, "explain task reuse blockers with hashed input changes")
	progressPath := flags.String("progress", "", "progress JSON file to retain with the primary report")
	after := flags.Int("after", 0, "progress offset")
	limit := flags.Int("limit", 20, "maximum progress records")
	section := flags.String("section", "findings", "retained result section")
	taskKey := flags.String("task-key", "", "retained task identity for historical completion")
	expectedState := flags.String("expected", "", "observed historical task digest")
	round := flags.String("round", "", "reserved task checklist round")
	claim := flags.String("claim", "", "task claim identity")
	originalPath := flags.String("original", "", "exact original result bytes")
	evidencePath := flags.String("evidence", "", "native host observation JSON")
	status := flags.String("status", "complete", "explicit task terminal status")
	sourcePath := flags.String("source", "", "repository-relative instruction path")
	discovery := flags.Bool("discovery", false, "inspect an unselected instruction source as evidence only")
	preferenceRequest := flags.String("request-id", "", "retained preference workflow ID")
	preferenceID := flags.String("preference-id", "", "saved preference identity")
	operation := flags.String("operation", "", "private publication operation path")
	if op == "instructions" || op == "commit" && (sub == "changes" || sub == "series") {
		flags.StringVar(directory, "checkout", ".", "checkout directory")
	}
	if op == "task" && sub == "prose" {
		flags.StringVar(inputPath, "descriptor", "", "managed prose descriptor")
		flags.StringVar(taskKey, "key", "", "retained prose task")
		flags.StringVar(directory, "checkout", ".", "checkout directory")
	}
	var distributionRoot *string
	if op == "task" && sub == "convert-descriptor" {
		distributionRoot = flags.String("distribution-root", "", "absolute root of the original dk-workflows distribution")
	}
	var policyScope string
	if op == "pr" && sub == "size" || op == "ci" && sub == "exceptions" {
		flags.StringVar(&policyScope, "scope", "effective", "policy scope")
	}
	var draft, base string
	var maximum int
	if op == "commit" && sub == "check" {
		flags.StringVar(directory, "cwd", ".", "checkout directory")
		flags.StringVar(&draft, "file", "", "UTF-8 draft message")
		flags.StringVar(&base, "base", "", "exclusive ancestor of HEAD")
		flags.IntVar(&maximum, "max-length", 0, "override maximum characters per line")
	}
	if e := flags.Parse(args); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if op == "task" && sub == "prose" {
		if (*inputPath == "") == (*taskKey == "") || (*taskKey == "") != (*taskHead == "") {
			return errors.New("prose requires either --descriptor or --key with --head")
		}
	}
	loader := config.Loader{Locations: loc}
	var configInput value.Map
	if op == "config" && *inputPath != "" {
		raw, err := read(*inputPath)
		if err != nil {
			return err
		}
		if strings.HasPrefix(value.String(raw["action"]), "upgrade-") {
			owner, err := upgradeOwner(ctx, *directory, *repo, *upstream, *pr)
			if err != nil {
				return err
			}
			result, err := loader.Upgrade(ctx, owner, raw)
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		configInput = raw
	}
	var runInput value.Map
	var managedWorkspace *gitstate.Workspace
	contextDirectory := *directory
	if op == "run" {
		if *runtimeDir == "" || *inputPath == "" {
			return errors.New("run requires --runtime and --input request JSON")
		}
		if *concurrency < 1 || *concurrency > 64 {
			return errors.New("concurrency must be 1..64")
		}
		var err error
		runInput, err = read(*inputPath)
		if err != nil {
			return err
		}
		managedWorkspace, contextDirectory, err = runWorkspace(ctx, loc, runInput, *run, *directory, *repo, *pr)
		if err != nil {
			return err
		}
	}
	if op == "preferences" && sub == "render" && *inputPath != "" {
		if *preferenceID != "" {
			return errors.New("choose either --input or --preference-id")
		}
		saved, err := read(*inputPath)
		if err != nil {
			return err
		}
		return renderPreferences(out, saved)
	}
	var feedbackAnchor string
	if op == "feedback" && sub == "threads" {
		canonical, anchor, err := github.ResolveThreadURL(ctx, *directory, *repo, *pr)
		if err != nil {
			return err
		}
		*pr, feedbackAnchor = canonical, anchor
	}
	switch op {
	case "instructions", "issue", "pr", "feedback", "setup", "config", "plan", "state", "preferences", "run", "decisions":
		resolvedRepo, resolvedUpstream, e := github.RepositoryContext(ctx, contextDirectory, *repo, *pr, *upstream)
		if e != nil {
			return e
		}
		*repo, *upstream = resolvedRepo, resolvedUpstream
	}
	switch op {
	case "instructions":
		listing := sub == "list" || sub == "show"
		if listing && (*sourcePath != "" || *discovery) || !listing && (sub != "read" || *sourcePath == "") {
			return errors.New("instructions show, list or read --source PATH [--discovery] required")
		}
		result, err := loader.Instructions(ctx, *directory, *repo, *sourcePath, *discovery)
		if err != nil {
			return err
		}
		if err := emit(out, result); err != nil {
			return err
		}
		if sub == "show" && result["status"] == "blocked" {
			return errors.New("instruction selection is incomplete")
		}
		return nil
	case "issue":
		if *pr != "" {
			return errors.New("issue commands require repository scope without PR authority")
		}
		identity, err := tasks.RepositoryIdentity(*repo)
		if err != nil {
			return err
		}
		repository := value.String(identity["repository"])
		host, _, _ := strings.Cut(repository, "/")
		controller := issues.Controller{Loader: loader, API: github.CLI{Host: host, Directory: *directory}, Repository: repository, Upstream: *upstream, Directory: *directory}
		input, err := read(*inputPath)
		if err != nil {
			return err
		}
		var result value.Map
		switch sub {
		case "alternatives-policy", "evaluate":
			if *optionsPath != "" {
				if _, exists := input["options"]; exists {
					return errors.New("supply owner options only once")
				}
				owner, e := read(*optionsPath)
				if e != nil {
					return e
				}
				input = value.Merge(input, value.Map{"options": owner})
			}
			if sub == "alternatives-policy" {
				result, err = alternatives.Policy(loader, repository, *upstream, input)
			} else {
				result, err = alternatives.EvaluateIssue(ctx, loader, repository, *upstream, *directory, *targetRef, input)
			}
		case "context", "prepare":
			options, e := read(*optionsPath)
			if e != nil {
				return e
			}
			if sub == "context" {
				result, err = controller.Context(ctx, input, options)
			} else {
				result, err = controller.Prepare(ctx, input, options)
			}
		case "publish", "reconcile":
			if *optionsPath != "" || sub == "reconcile" && *inputPath != "" {
				return errors.New("issue operation uses retained options and read-only reconciliation")
			}
			result, err = controller.Execute(ctx, *operation, input, sub == "reconcile")
		default:
			return errors.New("issue alternatives-policy|evaluate|context|prepare|publish|reconcile")
		}
		if err != nil {
			return err
		}
		return emit(out, result)
	case "commit":
		var result value.Map
		var err error
		switch sub {
		case "check":
			repository, parent, err := github.RepositoryContext(ctx, *directory, *repo, *pr, *upstream)
			if err != nil {
				return err
			}
			options, err := read(*optionsPath)
			if err != nil {
				return err
			}
			flags.Visit(func(f *flag.Flag) {
				if f.Name == "max-length" {
					options["max_line_length"] = maximum
				}
			})
			settings, err := loader.Effective("dk-workflows:dk-commit-message", repository, parent, options)
			if err != nil {
				return err
			}
			maximum = value.Int(settings.Options["max_line_length"])
			count, err := gitstate.CheckMessages(ctx, *directory, draft, base, maximum)
			if err != nil {
				return err
			}
			noun := "message"
			if count != 1 {
				noun = "messages"
			}
			_, err = fmt.Fprintf(out, "validated %d commit %s; all lines are at most %d characters\n", count, noun, maximum)
			return err
		case "changes":
			result, err = gitstate.InspectChanges(ctx, *directory)
		case "series":
			result, err = gitstate.InspectSeries(ctx, *directory, *targetRef, *taskHead)
		default:
			return errors.New("commit requires changes, series, policy, draft or check")
		}
		if err != nil {
			return err
		}
		return emit(out, result)
	case "pr", "feedback":
		if op == "pr" && sub == "partition-policy" {
			result, err := loader.Partition(*repo, *upstream, *pr)
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		if op == "pr" && sub == "size" {
			report, err := loader.PRSize(*repo, *upstream, policyScope)
			if err != nil {
				return err
			}
			if *targetRef != "" || *taskHead != "" {
				if *targetRef == "" || *taskHead == "" {
					return errors.New("final diff requires both --target and --head")
				}
				base, err := gitstate.Resolve(ctx, *directory, *targetRef, "commit")
				if err != nil {
					return err
				}
				head, err := gitstate.Resolve(ctx, *directory, *taskHead, "commit")
				if err != nil {
					return err
				}
				added, err := gitstate.AddedLines(ctx, *directory, base, head)
				if err != nil {
					return err
				}
				report["diff"] = value.Map{"base": base, "head": head, "added_lines": added}
			}
			return emit(out, report)
		}
		input, err := read(*inputPath)
		if err != nil {
			return err
		}
		u, err := url.Parse(*pr)
		if err != nil || u.Host == "" || u.Scheme != "https" {
			return errors.New("canonical PR URL required")
		}
		r := workflow.Runtime{Engine: &workflow.Engine{Config: loader, Repository: *repo, Upstream: *upstream}, API: github.CLI{Host: u.Host, Directory: *directory}, Locations: loc, Repository: *repo, PR: *pr, Directory: *directory}
		if op == "pr" {
			if sub != "route" && sub != "approvers" && sub != "partition" && sub != "prepare-partition" {
				return errors.New("pr requires partition-policy, size, route, approvers, partition or prepare-partition")
			}
			options, err := read(*optionsPath)
			if err != nil {
				return err
			}
			var report value.Map
			if sub == "route" {
				report, err = r.InspectRoute(ctx, options)
			} else if sub == "prepare-partition" {
				report, err = r.PreparePartition(ctx, options, input)
			} else if sub == "partition" {
				report, err = r.Partition(ctx, options, input)
			} else {
				report, err = r.Approvers(ctx, *taskHead, options)
			}
			if report != nil {
				if e := emit(out, report); e != nil {
					return e
				}
			}
			return err
		}
		if feedbackAnchor != "" {
			if _, exists := input["anchor"]; exists {
				return errors.New("provide one thread selection")
			}
			input["anchor"] = feedbackAnchor
		}
		result, err := r.Followups(ctx, sub, input)
		if err != nil {
			return err
		}
		return emit(out, result)
	case "suggestion":
		input, e := read(*inputPath)
		if e != nil {
			return e
		}
		options, e := read(*optionsPath)
		if e != nil {
			return e
		}
		owner := "dk-workflows:dk-pr-fix"
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "skill" {
				owner = *skill
			}
		})
		return suggestionCommand(ctx, sub, owner, *repo, *pr, *directory, *upstream, *operation, input, options, out, loc)
	case "decisions":
		input, e := read(*inputPath)
		if e != nil {
			return e
		}
		s, e := decisions.New(loc, *repo, *directory)
		if e != nil {
			return e
		}
		settings, e := loader.Effective(config.RepoDecisions, *repo, *upstream, nil)
		if e != nil {
			return e
		}
		b, _ := json.Marshal(settings.Options["authority"])
		if e = json.Unmarshal(b, &s.Policy); e != nil {
			return e
		}
		if *runtimeDir != "" {
			base := &workflow.SDKWorker{Backend: &agents.SDKRuntime{Directory: *runtimeDir}, Provider: agents.Provider(*provider), Model: *model, Config: loader, Repository: *repo, Upstream: *upstream}
			investigator := &workflow.DecisionInvestigator{Base: base, Store: s, Locations: loc, Directory: *directory, Start: tasks.StartOptions{Run: *run, Cycle: *cycle, Recover: *recoverID, Retry: *retry, Fresh: *fresh, Limits: value.Map{}}}
			s.Semantic = investigator.Match
		}
		var result value.Map
		switch sub {
		case "configure":
			scope := *repo
			if value.String(input["scope"]) == "user" {
				scope = ""
			} else if value.String(input["scope"]) != "repository" {
				return errors.New("decision configuration scope must be user or repository")
			}
			result, e = loader.ConfigureDecisionOptions(ctx, scope, value.String(input["expected"]), value.Obj(input["options"]))
		case "search", "resolve", "knowledge-search", "knowledge-resolve":
			var q decisions.Query
			b, _ := json.Marshal(input)
			if e = json.Unmarshal(b, &q); e != nil {
				return e
			}
			q.Directory = *directory
			if sub == "knowledge-search" {
				result, e = s.SearchKnowledge(q)
			} else if sub == "search" {
				result, e = s.SearchContext(ctx, q)
			} else {
				q, e = s.PopulateCommitContext(ctx, *directory, q)
				if e != nil {
					return e
				}
				if sub == "knowledge-resolve" {
					result, _, e = s.ConsumeKnowledge(q)
				} else {
					result, e = s.ResolveContext(ctx, q)
				}
			}
		case "knowledge-get":
			result, e = s.GetKnowledge(value.String(input["id"]), value.String(input["snapshot"]), value.String(input["continuation"]), value.String(input["pr"]))
		case "documentation-proof":
			// Local history remains available even when the remote is down. No
			// worker or MCP method can use it as current source access.
			offset := value.Int(input["offset"])
			if raw, supplied := input["offset"]; supplied && !value.Equal(raw, offset) {
				return errors.New("documentation byte offset must be an integer")
			}
			result, e = s.HistoricalDocumentation(value.String(input["id"]), *pr, offset)
		case "knowledge-record":
			var k decisions.Knowledge
			b, _ := json.Marshal(input["knowledge"])
			k, e = decisions.DecodeKnowledge(b)
			if e != nil {
				return e
			}
			c, err := s.PutKnowledge(ctx, value.String(input["snapshot"]), k)
			e = err
			result = value.Map{"snapshot": decisions.Snapshot(c)}
		case "get":
			result, e = s.Get(value.String(input["id"]), value.String(input["snapshot"]), value.String(input["continuation"]))
		case "area":
			var a decisions.Area
			b, _ := json.Marshal(input["area"])
			if e = json.Unmarshal(b, &a); e != nil {
				return e
			}
			c, err := s.PutArea(ctx, value.String(input["snapshot"]), a)
			e = err
			result = value.Map{"snapshot": decisions.Snapshot(c)}
		case "capture":
			var source decisions.Source
			b, _ := json.Marshal(input["source"])
			if e = json.Unmarshal(b, &source); e != nil {
				return e
			}
			src, err := s.Capture(ctx, source, []byte(value.String(input["content"])))
			e = err
			result = value.Map{"source": src}
		case "record":
			var d decisions.Decision
			b, _ := json.Marshal(input["decision"])
			if e = json.Unmarshal(b, &d); e != nil {
				return e
			}
			c, err := s.PutDecision(ctx, value.String(input["snapshot"]), d)
			e = err
			result = value.Map{"snapshot": decisions.Snapshot(c)}
		case "answer":
			var scope decisions.Scope
			b, _ := json.Marshal(input["scope"])
			if e = json.Unmarshal(b, &scope); e != nil {
				return e
			}
			c, err := s.ResolveQuestion(ctx, value.String(input["id"]), value.String(input["answer"]), value.String(input["source"]), scope)
			e = err
			result = value.Map{"snapshot": decisions.Snapshot(c)}
		default:
			return errors.New("decisions subcommand: search|resolve|get|area|capture|record|answer|configure|knowledge-search|knowledge-resolve|knowledge-get|knowledge-record|documentation-proof; bootstrap/maintenance use run with invocation.skill dk-workflows:dk-repo-decisions")
		}
		if e != nil {
			return e
		}
		return emit(out, result)
	case "runtime":
		if *runtimeDir == "" {
			return errors.New("runtime requires --runtime directory")
		}
		switch sub {
		case "prepare":
			if e := agents.PrepareRuntime(*runtimeDir); e != nil {
				return e
			}
		case "install":
			if e := agents.InstallRuntime(ctx, *runtimeDir, agents.Provider(*provider)); e != nil {
				return e
			}
		case "login":
			mode := agents.LoginAutomatic
			if *headless {
				mode = agents.LoginHeadless
			}
			backend := &agents.SDKRuntime{Directory: *runtimeDir}
			if e := backend.Login(ctx, agents.Provider(*provider), agents.LoginOptions{Mode: mode}); e != nil {
				return e
			}
		default:
			return errors.New("runtime subcommand: prepare|install|login")
		}
		return emit(out, value.Map{"runtime": *runtimeDir, "provider": *provider, "operation": sub, "complete": true})
	case "catalog":
		return emit(out, config.Catalog())
	case "features":
		b, e := workflows.Assets.ReadFile("upstream/inventory.json")
		if e != nil {
			return e
		}
		v, e := value.Decode(b)
		if e != nil {
			return e
		}
		return emit(out, v)
	case "setup":
		inventory, err := loader.InspectSetup(ctx, *directory, *repo, *upstream, nil)
		if err != nil {
			return err
		}
		return emit(out, inventory)
	case "config":
		if *inputPath != "" {
			raw := configInput
			admission, err := config.DecodeAdmission(raw["admission"])
			if err != nil {
				return err
			}
			if admission.Scope != "" && admission.Scope != *repo && admission.Scope != *upstream {
				return errors.New("configuration admission scope is outside selected user/repository/upstream context")
			}
			switch raw["action"] {
			case "admit":
				if err = loader.CheckAdmissionForPR(admission, *repo, *upstream, *directory, *pr); err != nil {
					return err
				}
				result, err := loader.Admit(ctx, admission)
				if err != nil {
					return err
				}
				return emit(out, result)
			case "history":
				result, err := loader.AdmissionHistory(admission.Scope, admission.Domain, admission.ID)
				if err != nil {
					return err
				}
				return emit(out, result)
			default:
				return errors.New("config --input requires admit or history action")
			}
		}
		options, e := read(*optionsPath)
		if e != nil {
			return e
		}
		resolved, e := loader.Effective(*skill, *repo, *upstream, options)
		if e != nil {
			return e
		}
		return emit(out, resolved)
	case "plan":
		options, e := read(*optionsPath)
		if e != nil {
			return e
		}
		groups, settings, e := loader.Plan(*skill, *kind, *repo, *upstream, options)
		if e != nil {
			return e
		}
		return emit(out, value.Map{"kind": *kind, "groups": groups, "configuration": settings})
	case "state":
		s, e := tasks.New(loc, *repo, *pr, *directory)
		if e != nil {
			return e
		}
		m, e := s.Read()
		if e != nil {
			return e
		}
		return emit(out, m)
	case "task":
		if sub == "convert-descriptor" {
			input, err := read(*inputPath)
			if err != nil {
				return err
			}
			converted, err := tasks.CompatibleDescriptor(input, *distributionRoot)
			if err != nil {
				return err
			}
			return emit(out, converted)
		}
		if sub == "preflight" {
			input, err := read(*inputPath)
			if err != nil {
				return err
			}
			report, err := tasks.InvocationPreflight(input)
			if err != nil {
				return err
			}
			return emit(out, report)
		}
		ctx = tasks.WithTaskPolicy(ctx, loader, *directory)
		ctx = tasks.WithAssessedController(ctx, alternatives.Controller{ReviewJournal: func(store *tasks.Store) (publication.Journal, error) {
			u, err := url.Parse(value.String(store.Subject["pr"]))
			if err != nil || u.Host == "" {
				return publication.Journal{}, errors.New("review requires a PR")
			}
			j, err := publication.New(loc, *directory)
			j.ReviewAPI = github.CLI{Host: u.Host, Directory: *directory}
			return j, err
		}})
		var spec value.Map
		var e error
		if *specPath == "" && (sub == "continue" || sub == "invalidate" || sub == "reconcile-hooks") {
			store, err := taskStore(loc, *repo, *pr, *directory)
			if err != nil {
				return err
			}
			request, err := read(*inputPath)
			if err != nil {
				return err
			}
			var result value.Map
			switch sub {
			case "continue":
				result, err = store.ContinueRun(ctx, *run, request)
			case "invalidate":
				keys := []string{*taskKey}
				if raw, provided := request["keys"]; provided {
					if *taskKey != "" || len(value.List(raw)) == 0 {
						return errors.New("supply either a task key or a nonempty keys array")
					}
					keys = nil
					for _, key := range value.List(raw) {
						if !value.Text(key) {
							return errors.New("nonempty invalidation key required")
						}
						keys = append(keys, value.String(key))
					}
				}
				err = store.Invalidate(ctx, keys, value.String(request["reason"]), *recoverID)
				result = value.Map{"invalidated": keys}
			case "reconcile-hooks":
				result, err = store.ReconcileHooks(ctx, value.Obj(request["phase"]), value.String(request["expected"]), value.String(request["reason"]))
			}
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		switch sub {
		case "next-actions", "spending", "original", "check-original", "progress", "result", "status", "prose", "prepare", "resume", "saved-spec", "alternatives-history", "legacy-alternatives-plan", "alternatives-impact", "alternatives-gate", "alternatives-decision", "alternatives-governing-body", "assessed-plan":
			store, err := taskStore(loc, *repo, *pr, *directory)
			if err != nil {
				return err
			}
			var result value.Map
			switch sub {
			case "next-actions":
				req, e := read(*inputPath)
				if e != nil {
					return e
				}
				journal, e := publication.New(loc, *directory)
				if e != nil {
					return e
				}
				target := value.String(store.Subject["pr"])
				if target == "" {
					target = value.String(store.Subject["repository"])
				}
				recoveries, e := journal.RecoveryReport(target, value.List(req["publications"]))
				if e != nil {
					return e
				}
				result, err = store.NextActions(ctx, req, recoveries, *after, *limit)
			case "spending":
				result, err = store.Spending(ctx, *run)
			case "status":
				if *specPath == "" && *inputPath == "" {
					result, err = store.Status(*run)
					break
				}
				path := *specPath
				if *inputPath != "" {
					if path != "" {
						return errors.New("supply one task status batch")
					}
					path = *inputPath
				}
				batch, e := read(path)
				if e != nil {
					return e
				}
				result, err = store.BatchStatus(ctx, batch, *run, *compact, *explain)
			case "progress":
				result, err = store.Progress(*run, *after, *limit)
			case "result":
				result, err = store.Result(*taskKey, *section)
			case "alternatives-impact", "alternatives-gate":
				options, errRead := read(*optionsPath)
				if errRead != nil {
					return errRead
				}
				u, errParse := url.Parse(value.String(store.Subject["pr"]))
				if errParse != nil || u.Host == "" {
					return errors.New("impact requires a PR")
				}
				if sub == "alternatives-gate" {
					refs, e := read(*inputPath)
					if e != nil {
						return e
					}
					journal, e := publication.New(loc, *directory)
					if e != nil {
						return e
					}
					settings, e := loader.Effective("dk-workflows:dk-pr-review", value.String(store.Subject["repository"]), *upstream, options)
					if e != nil {
						return e
					}
					result, err = alternatives.IncomingGate(ctx, store, settings.Options, refs, *analysisOnly, journal, github.CLI{Host: u.Host, Directory: *directory})
					break
				}
				result, err = alternatives.ImpactPlan(ctx, store, loader, *upstream, options, github.CLI{Host: u.Host, Directory: *directory})
			case "assessed-plan", "legacy-alternatives-plan":
				if *operation != "" {
					if *skill != "dk-workflows:dk-pr-review" || *optionsPath != "" {
						return errors.New("rejection reconciliation requires the incoming PR review owner without overrides")
					}
					journal, e := publication.New(loc, *directory)
					if e != nil {
						return e
					}
					u, e := url.Parse(value.String(store.Subject["pr"]))
					if e != nil || u.Host == "" {
						return errors.New("PR required for rejection reconciliation")
					}
					api := github.CLI{Host: u.Host, Directory: *directory}
					if sub == "assessed-plan" {
						result, err = alternatives.ReconcileAssessedRejection(ctx, store, journal, *operation, api, *inputPath)
					} else {
						if *inputPath != "" {
							return errors.New("manual request requires assessed-plan")
						}
						result, err = alternatives.ReconcileRejection(ctx, store, journal, *operation, api)
					}
					break
				}
				options, readErr := read(*optionsPath)
				if readErr != nil {
					return readErr
				}
				settings, loadErr := loader.Effective(*skill, value.String(store.Subject["repository"]), *upstream, options)
				if loadErr != nil {
					return loadErr
				}
				if sub == "assessed-plan" {
					u, e := url.Parse(value.String(store.Subject["pr"]))
					if e != nil || u.Host == "" {
						return errors.New("PR required for assessed planning")
					}
					result, err = alternatives.CheckedAssessedPlan(ctx, store, *skill, *inputPath, settings.Options, *analysisOnly, github.CLI{Host: u.Host, Directory: *directory})
					break
				}
				result, err = alternatives.CheckedLegacyPlan(ctx, store, *skill, value.Obj(settings.Options["alternatives"]))
			case "alternatives-history":
				result, err = store.AlternativeHistory(*taskKey, *skill)
			case "saved-spec":
				result, err = store.SavedTaskSpec(ctx, *taskKey)
			default:
				request, readErr := read(*inputPath)
				if readErr != nil {
					return readErr
				}
				switch sub {
				case "alternatives-governing-body":
					body, ok := request["body"].(string)
					if !ok || *operation == "" || !value.Text(store.Subject["pr"]) {
						return errors.New("body, PR and verified edit operation required")
					}
					settings, e := loader.Effective("dk-workflows:dk-pr-decisions", value.String(store.Subject["repository"]), *upstream, nil)
					if e != nil {
						return e
					}
					journal, e := publication.New(loc, *directory)
					if e != nil {
						return e
					}
					original, e := alternatives.GoverningBody(journal, value.String(store.Subject["pr"]), *operation, body, value.String(settings.Options["section_heading"]))
					if e != nil {
						return e
					}
					result = value.Map{"body": original}
				case "alternatives-decision":
					u, e := url.Parse(value.String(store.Subject["pr"]))
					if e != nil || u.Host == "" {
						return errors.New("PR required for decision draft")
					}
					result, err = alternatives.DraftDecision(ctx, store, loader, *upstream, request, github.CLI{Host: u.Host, Directory: *directory})
				case "prose":
					result, err = store.ProseHandoff(ctx, request, *taskKey, *taskHead)
				case "prepare":
					result, err = store.PrepareTasks(ctx, request)
					if err == nil && *compact {
						for _, raw := range value.List(result["tasks"]) {
							row := value.Obj(raw)
							if row["action"] != "invoke" {
								delete(row, "assignment")
							}
							if findings := value.List(row["findings"]); findings != nil {
								row["finding_count"] = len(findings)
								delete(row, "findings")
							}
						}
					}
				case "resume":
					if raw, exists := request["keys"]; exists && value.List(raw) == nil {
						return errors.New("task keys array required")
					}
					result, err = store.ResumeTasks(ctx, value.List(request["keys"]), *run, *explain)
				case "original":
					result, err = store.OriginalChecks(value.List(request["keys"]))
				case "check-original":
					if *evidencePath != "" || *progressPath != "" {
						return errors.New("historical completion cannot replace native evidence or progress")
					}
					original, readErr := os.ReadFile(*originalPath)
					if readErr != nil {
						return readErr
					}
					result, err = store.SubmitOriginalCheck(ctx, *taskKey, *expectedState, *claim, *round, original, request)
				}
			}
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		explicitStatus := false
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "status" {
				explicitStatus = true
			}
		})
		var followUp value.Map
		var response []byte
		if (sub == "check" || sub == "finish" && *round != "") && (*progressPath != "" || *evidencePath != "" || explicitStatus) {
			return errors.New("checklist responses cannot change primary status, progress or evidence")
		}
		if *taskKey != "" && *specPath == "" {
			store, err := taskStore(loc, *repo, *pr, *directory)
			if err != nil {
				return err
			}
			if sub == "finish" && *round != "" {
				followUp, err = read(*inputPath)
				if err != nil {
					return err
				}
				response, err = os.ReadFile(*originalPath)
				if err != nil {
					return err
				}
				reply, handled, err := store.FinishHistorical(ctx, *taskKey, *claim, *round, response, followUp)
				if err != nil {
					return err
				}
				if handled {
					if *compact {
						delete(reply, "assignment")
					}
					return emit(out, reply)
				}
			}
			spec, e = store.SavedTaskSpec(ctx, *taskKey)
		} else {
			spec, e = read(*specPath)
		}
		if e != nil {
			return e
		}
		if len(spec) == 0 {
			return errors.New("--spec required")
		}
		if _, external := spec["go_external_review"]; external {
			return errors.New("external review evidence requires the managed reviewer controller")
		}
		if sub == "bind" {
			bound, err := tasks.BindTaskGuidance(ctx, spec)
			if err != nil {
				return err
			}
			return emit(out, bound)
		}
		specs := []any{spec}
		if sub == "start-batch" {
			specs = value.List(spec["specs"])
			if len(specs) == 0 || *recoverID != "" {
				return errors.New("batch needs specs and per-key recovery in the batch file")
			}
			for k := range spec {
				if k != "specs" && k != "recover" {
					return errors.New("unexpected batch option")
				}
			}
			if raw, ok := spec["recover"]; ok && value.Obj(raw) == nil {
				return errors.New("batch recovery must be a map")
			}
		}
		captures := make([]tasks.Capture, 0, len(specs))
		for _, raw := range specs {
			assignment := value.Obj(raw)
			if _, external := assignment["go_external_review"]; external {
				return errors.New("external review evidence requires the managed reviewer controller")
			}
			captured, err := tasks.CaptureSpec(ctx, assignment)
			if err != nil {
				return err
			}
			captures = append(captures, captured)
		}
		c := captures[0]
		if sub == "capture" {
			return emit(out, c)
		}
		s, e := taskStore(loc, value.String(c.Subject["repository"]), value.String(c.Subject["pr"]), *directory)
		if e != nil {
			return e
		}
		switch sub {
		case "native-binding":
			reply, err := s.ActiveBinding(c, *claim)
			if err != nil {
				return err
			}
			return emit(out, reply)
		case "inspect":
			m, e := s.Read()
			if e != nil {
				return e
			}
			description := s.InspectTask(c, value.Obj(value.Obj(m["entries"])[c.Key]), *explain)
			if c.HookPhase != nil {
				key := value.MustDigest(c.HookPhase["occurrence"])
				if phase := value.Obj(value.Obj(m["hook_phases"])[key]); phase != nil {
					description["hook_snapshot"] = value.MustDigest(phase)
					if !value.Equal(phase, c.HookPhase) {
						description["reusable"], description["reason"] = false, "hook_phase_changed"
					}
				}
			}
			return emit(out, description)
		case "reassess":
			request, err := read(*inputPath)
			if err != nil {
				return err
			}
			bound, err := s.PrepareReassessment(ctx, spec, request)
			if err != nil {
				return err
			}
			return emit(out, bound)
		case "reconcile-hooks":
			request, err := read(*inputPath)
			if err != nil {
				return err
			}
			phase := value.Obj(request["phase"])
			if phase == nil {
				phase = c.HookPhase
			}
			reply, err := s.ReconcileHooks(ctx, phase, value.String(request["expected"]), value.String(request["reason"]))
			if err != nil {
				return err
			}
			return emit(out, reply)
		case "invalidate":
			request, err := read(*inputPath)
			if err != nil {
				return err
			}
			if err = s.Invalidate(ctx, []string{c.Key}, value.String(request["reason"]), *recoverID); err != nil {
				return err
			}
			return emit(out, value.Map{"invalidated": []any{c.Key}})
		case "continue":
			request, err := read(*inputPath)
			if err != nil {
				return err
			}
			reply, err := s.ContinueRun(ctx, *run, request)
			if err != nil {
				return err
			}
			return emit(out, reply)
		case "start", "start-batch":
			options := tasks.StartOptions{Run: *run, Cycle: *cycle, Recover: *recoverID, Retry: *retry, Fresh: *fresh, CIRepair: *repairCI, CIRerun: *rerunCI, Head: *taskHead}
			var started value.Map
			if sub == "start-batch" {
				started, e = s.StartBatch(ctx, captures, options, value.Obj(spec["recover"]))
			} else {
				started, e = s.Start(ctx, c, options)
			}
			if e != nil {
				return e
			}
			return emit(out, started)
		case "record", "check", "finish":
			report, original := followUp, response
			if report == nil {
				report, e = read(*inputPath)
				if e != nil {
					return e
				}
				original, e = os.ReadFile(*originalPath)
				if e != nil {
					return e
				}
			}
			if sub == "finish" && (*taskKey == "" || *specPath != "") {
				return errors.New("finish requires a saved task key")
			}
			if sub == "check" || sub == "finish" && *round != "" {
				reply, err := s.SubmitChecklist(ctx, c, *claim, *round, original, report)
				if err != nil {
					return err
				}
				if sub == "finish" && !*compact && reply["action"] == "recheck" {
					reply["assignment"] = spec
				}
				return emit(out, reply)
			}
			var evidence []byte
			if *evidencePath != "" {
				evidence, e = os.ReadFile(*evidencePath)
				if e != nil {
					return e
				}
			}
			var progress any
			if *progressPath != "" {
				data, err := os.ReadFile(*progressPath)
				if err != nil {
					return err
				}
				progress, err = value.Decode(data)
				if err != nil {
					return err
				}
				if progress == nil {
					return errors.New("non-null progress required")
				}
			}
			terminal := *status
			if sub == "finish" && report["complete"] == false && !explicitStatus {
				terminal = "incomplete"
			}
			finished, e := s.FinishWithProgress(ctx, c, *claim, original, report, terminal, evidence, progress)
			if e != nil {
				return e
			}
			if sub == "finish" && !*compact && finished["action"] == "recheck" {
				finished["assignment"] = spec
			}
			return emit(out, finished)
		default:
			return errors.New("task subcommand: convert-descriptor|preflight|prose|prepare|finish|resume|saved-spec|alternatives-history|legacy-alternatives-plan|alternatives-impact|alternatives-gate|alternatives-decision|alternatives-governing-body|assessed-plan|bind|capture|inspect|start|start-batch|native-binding|record|status|next-actions|spending|progress|result|check|original|check-original|continue|reconcile-hooks|invalidate|reassess")
		}
	case "preferences":
		preferenceRepo := *repo
		if preferenceRepo != "" && !strings.HasPrefix(preferenceRepo, "remote:") && !strings.HasPrefix(preferenceRepo, "path:") {
			preferenceRepo = "remote:" + preferenceRepo
		}
		s, e := preferences.New(loc, *directory, preferenceRepo)
		if e != nil {
			return e
		}
		settings, e := loader.Effective("dk-workflows:dk-preferences", *repo, *upstream, nil)
		if e != nil {
			return e
		}
		s.Defaults = value.List(settings.Options["default_applies_to"])
		switch sub {
		case "show", "render":
			var result value.Map
			if *preferenceID != "" {
				result, e = s.Show(*preferenceID)
			} else if sub == "render" {
				result, e = s.List()
			} else {
				return errors.New("show requires --preference-id")
			}
			if e != nil {
				return e
			}
			if sub == "show" {
				return emit(out, result)
			}
			return renderPreferences(out, result)
		case "list":
			result, e := s.List()
			if e != nil {
				return e
			}
			return emit(out, result)
		case "resolve", "handoff":
			input, e := read(*inputPath)
			if e != nil {
				return e
			}
			if sub == "handoff" {
				if requested, ok := input["mode"]; ok {
					var explicit bool
					flags.Visit(func(f *flag.Flag) {
						if f.Name == "mode" {
							explicit = true
						}
					})
					if !value.Text(requested) || explicit && requested != *mode {
						return errors.New("conflicting or invalid preference mode")
					}
					*mode = value.String(requested)
				}
				if *outputPath != "" {
					input["mode"] = *mode
					result, err := s.SaveHandoff(ctx, *directory, *outputPath, input)
					if err != nil {
						return err
					}
					return emit(out, result)
				}
				if raw, ok := input["previous"]; ok && value.Obj(raw) == nil {
					return errors.New("expected a previous handoff object")
				}
				if raw, ok := input["decisions"]; ok && value.List(raw) == nil {
					return errors.New("expected a decision list")
				}
			}
			paths := value.List(input["paths"])
			if paths == nil {
				return errors.New("input requires paths array")
			}
			var result value.Map
			if sub == "resolve" {
				result, e = s.Resolve(*mode, paths)
			} else {
				result, e = s.Handoff(*mode, paths, input["condition_context"], value.Obj(input["previous"]), value.List(input["decisions"]))
			}
			if e != nil {
				return e
			}
			return emit(out, result)
		case "prepare":
			input, e := read(*inputPath)
			if e != nil {
				return e
			}
			result, e := s.Prepare(input)
			if e != nil {
				return e
			}
			return emit(out, result)
		case "commit", "remove":
			input, e := read(*inputPath)
			if e != nil {
				return e
			}
			result, e := plugin.CommitPreferenceRequest(ctx, loader, *preferenceRequest, *directory, s, input, sub == "remove")
			if e != nil {
				return e
			}
			return emit(out, result)
		default:
			return errors.New("preferences subcommand: list|show|render|resolve|handoff|prepare|commit|remove")
		}
	case "publication":
		j, e := publication.New(loc, *directory)
		if e != nil {
			return e
		}
		var operationKind string
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "kind" {
				operationKind = *kind
			}
		})
		switch sub {
		case "list":
			result, e := j.Operations(*pr)
			if e != nil {
				return e
			}
			return emit(out, result)
		case "show":
			result, e := j.LoadFor(*operation, operationKind, *pr)
			if e != nil {
				return e
			}
			return emit(out, result)
		case "inspect-reply", "dispose-reply", "reconcile-reply", "inspect-review-request", "dispose-review-request", "reconcile-review-request", "reconcile":
			retained, e := j.LoadFor(*operation, operationKind, *pr)
			if e != nil {
				return e
			}
			if sub == "reconcile" && value.Obj(value.Obj(retained["request"])["approved"])["publication_authority"] != nil {
				return errors.New("resume the original publication workflow to reconcile its retained authorization and decision gates")
			}
			target := value.String(value.Obj(retained["request"])["target"])
			u, e := url.Parse(target)
			if e != nil {
				return e
			}
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) != 4 {
				return errors.New("canonical PR publication target required")
			}
			j.ReviewAPI = github.CLI{Host: u.Host, Directory: *directory}
			if sub != "reconcile" {
				var decision value.Map
				if sub == "dispose-reply" || sub == "dispose-review-request" {
					decision, e = read(*inputPath)
					if e != nil {
						return e
					}
				}
				result, err := j.ReviewRecovery(ctx, *operation, sub, decision)
				if err != nil {
					return err
				}
				return emit(out, result)
			}
			repository := u.Host + "/" + parts[0] + "/" + parts[1]
			options, e := read(*optionsPath)
			if e != nil {
				return e
			}
			p := publication.GitHubPublisher{API: github.CLI{Host: u.Host, Directory: *directory}, Authorize: publication.ConfigAuthorization(loader, *skill, repository, *upstream, options)}
			var adapter publication.Publisher = p
			if value.Obj(retained["request"])["kind"] == "ci-approve" {
				adapter = publication.ForkCI{API: p.API, ReconcileOnly: true}
			}
			result, e := j.Execute(ctx, *operation, adapter, true)
			if e != nil {
				return e
			}
			return emit(out, result)
		case "prepare":
			input, e := read(*inputPath)
			if e != nil {
				return e
			}
			if value.Obj(input["approved"])["publication_authority"] != nil {
				return errors.New("standalone publication authority is owned by its original workflow")
			}
			if u, err := url.Parse(*pr); err == nil && u.Host != "" {
				j.ReviewAPI = github.CLI{Host: u.Host, Directory: *directory}
			}
			result, e := j.Prepare(ctx, *kind, *pr, value.Obj(input["expected"]), value.Obj(input["approved"]))
			if e != nil {
				return e
			}
			return emit(out, result)
		default:
			return errors.New("publication subcommand: list|show|prepare|reconcile|inspect-reply|dispose-reply|reconcile-reply|inspect-review-request|dispose-review-request|reconcile-review-request")
		}
	case "ci":
		if sub == "exceptions" {
			repository, _, err := github.RepositoryContext(ctx, *directory, *repo, *pr, *upstream)
			if err != nil {
				return err
			}
			report, err := loader.ScopedCIExceptions(repository, policyScope)
			if err != nil {
				return err
			}
			return emit(out, report)
		}
		if sub == "bridge" || sub == "snapshot" {
			input, err := read(*inputPath)
			if err != nil {
				return err
			}
			link := value.String(input["pr"])
			if *pr != "" && *pr != link {
				return errors.New("merge request PR changed")
			}
			if *upstream == "" {
				*upstream = value.String(input["upstream"])
			}
			repository, parent, err := github.RepositoryContext(ctx, *directory, *repo, link, *upstream)
			if err != nil {
				return err
			}
			u, err := url.Parse(link)
			if err != nil || u.Host == "" || u.Scheme != "https" {
				return errors.New("canonical PR required")
			}
			r := workflow.Runtime{Engine: &workflow.Engine{Config: loader, Repository: repository, Upstream: parent}, API: github.CLI{Host: u.Host, Directory: *directory}, Locations: loc, Repository: repository, PR: link, Directory: *directory}
			result, err := r.ForkHandoff(ctx, sub, input)
			if err != nil {
				return err
			}
			return emit(out, result)
		}
		if sub != "evaluate" {
			return errors.New("ci requires flakes, exceptions, wait, retry, bridge, snapshot or evaluate")
		}
		input, e := read(*inputPath)
		if e != nil {
			return e
		}
		return emit(out, ci.Evaluate(value.Obj(input["snapshot"]), value.Obj(input["evidence"]), value.Obj(input["verification"]), *repo, value.Obj(input["exceptions"])))
	case "run":
		if *runtimeDir == "" || *inputPath == "" {
			return errors.New("run requires --runtime and --input request JSON")
		}
		if *concurrency < 1 || *concurrency > 64 {
			return errors.New("concurrency must be 1..64")
		}
		input := runInput
		invocation, e := config.ParseInvocation(input["invocation"])
		if e != nil {
			return e
		}
		request := workflow.Request{ID: value.String(input["id"]), Invocation: invocation, Inputs: value.Obj(input["inputs"]), Role: value.String(input["role"]), BehaviorRole: value.String(input["behavior_role"])}
		if invocation.Skill == issues.Skill && (*write || request.Role != "" && request.Role != "issue-author") {
			return errors.New("issue drafting requires a read-only issue author")
		}
		if raw, ok := input["decision_policy_profile"]; ok {
			if input["retained_workflow"] != true {
				return errors.New("decision-policy profiles are controller-owned; supply decision_policies for admission")
			}
			request.DecisionPolicies = new(policies.Profile)
			if e = policies.Decode(raw, request.DecisionPolicies); e != nil {
				return e
			}
			if e = request.DecisionPolicies.Validate(); e != nil {
				return e
			}
		} else if raw, ok := input["decision_policies"]; ok {
			if input["retained_workflow"] == true {
				return errors.New("retained workflow requires original policy profile")
			}
			var admission policies.Admission
			if e = policies.Decode(raw, &admission); e != nil {
				return e
			}
			request.DecisionPolicies, e = (policies.Resolver{Locations: loc, Repository: *repo, Upstream: *upstream, Directory: contextDirectory}).Admit(request.Invocation.Instructions, admission)
			if e != nil {
				return e
			}
		}
		if request.DecisionPolicies != nil && request.DecisionPolicies.Request != value.Hash([]byte(request.Invocation.Instructions)) {
			return errors.New("policy original request evidence changed")
		}
		if raw, exists := input["validation"]; exists {
			request.Validation, e = config.DecodeValidation(raw)
			if e != nil {
				return e
			}
		}
		if raw, exists := input["validation_profile"]; exists {
			request.ValidationProfile, e = config.DecodeValidationProfile(raw)
			if e != nil {
				return e
			}
			if request.ValidationProfile.Repository != *repo || request.ValidationProfile.Upstream != *upstream {
				return errors.New("validation profile repository context changed")
			}
		} else if input["retained_workflow"] != true {
			profile, err := loader.Validation(*repo, *upstream, request.Validation)
			if err != nil {
				return err
			}
			profile.UserRequest = value.Hash([]byte(request.Invocation.Instructions))
			request.ValidationProfile = &profile
		}
		if request.ID == "" {
			request.ID = request.Invocation.Skill
			if request.ID == "" {
				request.ID = "standalone-leaf"
			}
		}
		backend := &agents.SDKRuntime{Directory: *runtimeDir}
		worker := &workflow.SDKWorker{Backend: backend, Provider: agents.Provider(*provider), Model: *model, Directory: *directory, Concurrency: *concurrency, Config: loader, Repository: *repo, Upstream: *upstream}
		worker.AssignmentSetup = func(ctx context.Context, p agents.Provider, r workflow.Request) (map[string]any, string, error) {
			return workflow.InstallAssignment(ctx, *runtimeDir, p, r, loader, *repo, *upstream)
		}
		worker.AssignmentReader = func(name string) (agents.Tool, error) { return workflow.AssignmentReader(*runtimeDir, name) }
		worker.OnResult = worker.RecordResult
		engine := workflow.Engine{Config: loader, Repository: *repo, Upstream: *upstream, Worker: worker, Concurrency: *concurrency}
		// The eventual PR comes only from the original manager association. Keep
		// the original develop invocation and admission; do not manufacture a new
		// PR workflow or accept a caller-supplied continuation identity.
		effectivePR := *pr
		runtimeRepository := *repo
		developmentRepository := ""
		if request.Invocation.Skill == config.DevelopSkill {
			original, err := plugin.RetainedDevelopment(loc, request.ID)
			if err != nil {
				return err
			}
			effectivePR = original.LinkedPR
			developmentRepository = original.SelectedDevelopment.Repository
			if effectivePR != "" {
				runtimeRepository = original.LinkedRepository
			}
		}
		host := strings.Split(strings.TrimPrefix(runtimeRepository, "remote:"), "/")[0]
		controller := workflow.Runtime{Engine: &engine, Web: github.WebSessionFromEnvironment(), API: github.CLI{Host: host, Directory: *directory}, Locations: loc, Repository: runtimeRepository, DevelopmentRepository: developmentRepository, PR: effectivePR, Directory: *directory}
		if _, bound := servicepolicy.Bound(ctx); bound {
			controller.Web = nil
		}
		controller.Workspace = managedWorkspace
		engine.Integrations = &integrations.Broker{GitHub: controller.API, Repository: runtimeRepository, Checkout: contextDirectory, Locations: loc, PR: effectivePR}
		controller.Validation = &workflow.ValidationBroker{Config: loader, Repository: *repo, Upstream: *upstream, Directory: *directory, GoTests: true, ReuseContract: *reuseContract}
		recovery := &workflow.RecoveryState{}
		controller.DecisionWorker = &workflow.DecisionInvestigator{Recovery: recovery, Base: worker, Locations: loc, Directory: *directory, API: controller.API, Start: tasks.StartOptions{Run: *run, Cycle: *cycle, Recover: *recoverID, Retry: *retry, Fresh: *fresh, Limits: value.Map{}}}
		controller.Bind()
		worker.ToolsContext = func(ctx context.Context, r workflow.Request) ([]agents.Tool, error) {
			return controller.RepositoryToolsContext(ctx, (*write || request.Invocation.Skill == config.DevelopSkill) && r.Role == "implementation", r)
		}
		if configureLiveExercise != nil {
			if e = configureLiveExercise(ctx, &controller, worker, request); e != nil {
				return e
			}
		}
		if request.Invocation.Skill != config.DevelopSkill {
			if e = engine.Preflight(request); e != nil {
				return e
			}
		}
		if effectivePR != "" || request.Invocation.Skill == config.DevelopSkill || request.Invocation.Skill == issues.Skill {
			var store *tasks.Store
			var e error
			if effectivePR != "" {
				store, e = tasks.New(loc, runtimeRepository, effectivePR, *directory)
			} else {
				store, e = tasks.NewImplementationStore(loc, *repo, "", *directory)
			}
			if e != nil {
				return e
			}
			definition := workflow.LeafDefinition{Store: store, Config: loader, Repository: *repo, Upstream: *upstream, Directory: *directory, ReadOnly: !*write && request.Invocation.Skill != config.DevelopSkill, Refresh: controller.RefreshConsumedContext, Execution: func(r workflow.Request) (value.Map, error) {
				return worker.ExecutionIdentity(r, *reuseContract), nil
			}}
			controller.Effects = store
			engine.Worker = &workflow.ManagedWorker{Recovery: recovery, Store: store, Worker: worker, Spec: definition.Spec, Start: tasks.StartOptions{Run: *run, Cycle: *cycle, Recover: *recoverID, Retry: *retry, Fresh: *fresh, Limits: value.Map{}}}
			if effectivePR != "" && request.Invocation.Skill == config.DevelopSkill {
				originalStore, err := tasks.NewImplementationStore(loc, developmentRepository, "", *directory)
				if err != nil {
					return err
				}
				originalDefinition := definition
				originalDefinition.Store = originalStore
				originalDefinition.Repository = developmentRepository
				original := *engine.Worker.(*workflow.ManagedWorker)
				original.Store, original.Spec = originalStore, originalDefinition.Spec
				engine.Worker.(*workflow.ManagedWorker).OriginalComparisons = &original
			}
		}
		if input["retained_workflow"] == true {
			control, err := tasks.OpenWorkflow(loc, request.ID, *directory)
			if err != nil {
				return err
			}
			if request.DecisionPolicies != nil {
				// Validate complete routing/history here. Original answers belong
				// to selected consumers: unavailable evidence for a known disjoint
				// question must not stop independent retained work before dispatch.
				state, err := plugin.RetainedDecisionPolicies(ctx, loc, request.ID)
				if err != nil {
					return err
				}
				if !value.Equal(state.Profile, request.DecisionPolicies) {
					return errors.New("retained policy profile changed")
				}
			} else {
				var hasPolicies bool
				err := control.InspectPolicies(ctx, func(m value.Map) error { _, hasPolicies = m["go_decision_policies"]; return nil })
				if err != nil {
					return err
				}
				if hasPolicies {
					return errors.New("retained policy profile missing from request")
				}
			}
			engine.Lifecycle = control
			execution := value.Map{"runtime": *runtimeDir, "provider": *provider, "model": *model, "write": *write, "reuse_contract": *reuseContract}
			if descriptor, exists := input["managed_workspace"]; exists {
				execution["workspace"] = descriptor
			}
			engine.ExecutionIdentity = value.MustDigest(execution)
			engine.Freshness = func(ctx context.Context, r workflow.Request) (tasks.Capture, error) {
				current, err := controller.RefreshConsumedContext(ctx, r)
				if err != nil {
					return tasks.Capture{}, err
				}
				if !value.Equal(current.Inputs, r.Inputs) {
					return tasks.Capture{}, errors.New("stage inputs changed since assignment preparation; needs-refresh")
				}
				return worker.ContinuationCapture(ctx, r, *reuseContract)
			}

			ctx = tasks.WithContinuation(ctx, tasks.Continuation{Retry: *retry, Recover: *recoverID})
		}
		var result workflow.Outcome
		if request.Invocation.Skill == config.DevelopSkill {
			original, err := plugin.RetainedDevelopment(loc, request.ID)
			if err != nil {
				return err
			}
			if engine.Lifecycle == nil || *write || *pr != "" || *repo != original.SelectedDevelopment.Repository || original.Request != request.Invocation.Instructions || !value.Equal(original.Inputs, request.Inputs) || !value.Equal(original.Options, request.Invocation.Options) || !value.Equal(original.Agent, request.Invocation.Agent) || !value.Equal(original.Integrations, request.Invocation.Integrations) || !value.Equal(original.Validation, request.Validation) || !value.Equal(original.SelectedValidation, request.ValidationProfile) {
				return errors.New("development requires its original retained admission and read-only semantic access")
			}
			result, e = controller.Develop(ctx, request, func(ctx context.Context) (value.Map, error) {
				return plugin.CurrentDevelopment(ctx, loc, request.ID, controller.API)
			})
			// The plugin owns root admission; retain its existing identity while
			// semantic children own their ordinary immutable task checkpoints.
			if e == nil && result.Complete {
				raw, marshalErr := json.Marshal(result)
				if marshalErr == nil {
					marshalErr = engine.Lifecycle.FinishRun(context.WithoutCancel(ctx), "succeeded", raw)
				}
				e = errors.Join(e, marshalErr)
			} else if transitionErr := engine.Lifecycle.Transition(context.WithoutCancel(ctx), "blocked"); transitionErr != nil {
				e = errors.Join(e, transitionErr)
			}
		} else {
			result, e = engine.Execute(ctx, request)
		}
		if engine.Lifecycle != nil && !result.Complete {
			if result.Report == nil {
				result.Report = value.Map{}
			}
			result.Report["workflow_state"] = "blocked"
		}
		if outputErr := emit(out, result); outputErr != nil {
			return outputErr
		}
		return e
	default:
		return fmt.Errorf("unknown command %q", strings.TrimSpace(op))
	}
}

func renderPreferences(out io.Writer, result value.Map) error {
	markdown, err := preferences.Render(result)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, markdown)
	return err
}
