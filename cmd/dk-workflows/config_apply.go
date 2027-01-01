package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func applyConfigCommand(ctx context.Context, args []string, out, log io.Writer, loc storage.Locations) error {
	defaultRuntime, defaultModel, err := pluginDefaults(loc)
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("config apply", flag.ContinueOnError)
	f.SetOutput(log)
	id := f.String("request-id", "", "approved dk-config workflow ID")
	input := f.String("input", "", "original admission JSON")
	dir := f.String("directory", ".", "original checkout")
	pr := f.String("pr", "", "original PR URL")
	runtime := f.String("runtime", defaultRuntime, "original private SDK runtime")
	provider := f.String("provider", "codex", "original native provider")
	model := f.String("model", defaultModel, "original native model")
	if err = f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *id == "" || *input == "" || !filepath.IsAbs(*runtime) || (*provider != "codex" && *provider != "claude") {
		return errors.New("config apply requires --request-id, --input, an absolute runtime and provider codex or claude")
	}
	admission, err := read(*input)
	if err != nil {
		return err
	}
	m, err := plugin.New(ctx, loc, workflowRunner(loc, *runtime, *provider, *model, 1))
	if err != nil {
		return err
	}
	defer func() {
		grace, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.Close(grace)
	}()
	result, err := m.ApplyConfiguration(ctx, *id, *dir, *pr, admission)
	for err == nil && (result["state"] == "queued" || result["state"] == "running") {
		result, err = m.Wait(ctx, *id, 20*time.Second)
	}
	if err != nil {
		return err
	}
	if err = emit(out, result); err != nil {
		return err
	}
	if result["state"] != "succeeded" {
		return errors.New("configuration did not complete, inspect the retained workflow")
	}
	return nil
}
