package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/service"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func serviceCommand(ctx context.Context, args []string, in io.Reader, out, diagnostics io.Writer, loc storage.Locations) error {
	if args[0] == "service" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("usage: service backup|restore|health|status|report|capabilities|improvements|queue|maintenance|emergency|reset-stop|pause|drain|resume|discover|onboard|submit|coordinate|release|mcp")
	}
	action := args[0]
	env := func(name string) string {
		if loc.Env == nil {
			return ""
		}
		return loc.Env(name)
	}
	path := env("DK_WORKFLOWS_SOCKET")
	if path == "" {
		path = filepath.Join(env("XDG_RUNTIME_DIR"), "dk-workflows", "service.sock")
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	if action == "backup" || action == "restore" {
		dest := flags.String("destination", "", "new private directory")
		var src, digest string
		if action == "restore" {
			flags.StringVar(&src, "backup", "", "snapshot directory")
			flags.StringVar(&digest, "digest", "", "trusted manifest digest")
		}
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected offline arguments")
		}
		if action == "backup" {
			id, err := loc.Backup(ctx, *dest)
			if err != nil {
				return err
			}
			return emit(out, value.Map{"digest": id, "backup": *dest})
		}
		paths, err := storage.Restore(ctx, src, *dest, digest)
		if err != nil {
			return err
		}
		return emit(out, value.Map{"original_roots": paths, "staging_home": *dest})
	}
	socket := flags.String("socket", path, "private service socket")
	if action == "serve" {
		interval := flags.Duration("poll-interval", time.Minute, "GitHub change polling interval")
		appFile := flags.String("app", "", "operator GitHub App configuration file")
		policy := flags.String("policy", "", "absolute operator policy path")
		capacity := flags.Int("max-workflows", 4, "maximum concurrent jobs")
		runtimeDir := env("DK_WORKFLOWS_RUNTIME")
		if runtimeDir == "" {
			base := env("XDG_DATA_HOME")
			if base == "" {
				base = filepath.Join(loc.Home, ".local", "share")
			}
			runtimeDir = filepath.Join(base, "dk-workflows-go", "native")
		}
		flags.StringVar(&runtimeDir, "runtime", runtimeDir, "private SDK runtime")
		provider := flags.String("provider", "codex", "codex or claude")
		model := flags.String("model", env("DK_WORKFLOWS_MODEL"), "default native model")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *capacity < 1 || *capacity > 64 || !filepath.IsAbs(runtimeDir) || (*provider != "codex" && *provider != "claude") {
			return errors.New("invalid service runtime, provider or concurrency")
		}
		if *interval < time.Second || *interval > time.Hour || *interval%time.Second != 0 {
			return errors.New("poll interval requires whole seconds from 1s to 1h")
		}
		source := servicepolicy.Source{Path: *policy}
		if err := source.Validate(); err != nil {
			return err
		}
		q, err := scheduler.Open(ctx, loc, *capacity)
		if err != nil {
			return err
		}
		defer q.Close()
		server := service.Server{Log: slog.New(slog.NewJSONHandler(diagnostics, nil)), PollInterval: *interval, Locations: loc, Queue: q, Policy: source, Runner: workflowRunner(loc, runtimeDir, *provider, *model, 1)}
		if *appFile != "" {
			server.App, err = github.LoadApp(*appFile)
			if err != nil {
				return err
			}
			server.GitHub = func(repo, dir string) github.API { return github.CLI{Host: "github.com", Directory: dir} }
		}
		return server.Serve(ctx, *socket)
	}
	var id, repo, dir, file string
	var after int64
	var all bool
	var wait time.Duration
	switch action {
	case "improvements":
		flags.StringVar(&repo, "repository", "", "github.com/owner/repo")
	case "onboard":
		flags.StringVar(&repo, "repository", "", "github.com/owner/repo")
		flags.StringVar(&dir, "directory", "", "absolute checkout root")
	case "submit", "coordinate", "release":
		flags.StringVar(&file, "input", "", "JSON service submission")
	case "queue":
		flags.BoolVar(&all, "all", false, "export a complete queue snapshot with digest")
		flags.Int64Var(&after, "after", 0, "last sequence returned")
	case "status":
		flags.StringVar(&id, "id", "", "queue job ID")
	case "health":
		flags.DurationVar(&wait, "wait", 0, "wait for startup")
	case "report", "capabilities", "discover", "maintenance", "emergency", "reset-stop", "pause", "drain", "resume", "mcp":
	default:
		return errors.New("unknown service command")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected service arguments")
	}
	arguments := value.Map{}
	switch action {
	case "mcp":
		return plugin.ServeService(ctx, in, out, func(call context.Context, op string, params value.Map) (value.Map, error) {
			return service.Call(call, *socket, op, params)
		})
	case "improvements":
		arguments = value.Map{"repository": repo}
	case "onboard":
		arguments = value.Map{"repository": repo, "directory": dir}
	case "submit", "coordinate", "release":
		raw, _, err := storage.ReadRegular(file, 2<<20)
		if err != nil {
			return err
		}
		arguments, err = value.Object(raw)
		if err != nil {
			return err
		}
	case "status":
		if id != "" {
			arguments["id"] = id
		}
	case "queue":
		if all {
			if after != 0 {
				return errors.New("--all cannot use a queue cursor")
			}
			arguments["all"] = true
		} else {
			arguments["after"] = after
		}
	}
	if wait < 0 || wait > time.Minute {
		return errors.New("health wait must be within one minute")
	}
	if wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	for {
		result, err := service.Call(ctx, *socket, action, arguments)
		if err == nil {
			return emit(out, result)
		}
		if wait == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
