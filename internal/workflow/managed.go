package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const recordGrace = 5 * time.Second

type ManagedWorker struct {
	Worker   Worker
	Store    *tasks.Store
	Spec     func(context.Context, Request) (value.Map, error)
	Start    tasks.StartOptions
	Recovery *RecoveryState
}

// RecoveryState shares consumption of one explicit recovery request across the
// managed workers participating in a workflow. It is transient, not task state.
type RecoveryState struct {
	once     sync.Once
	slot     chan struct{}
	consumed string
}

var recoveryInit sync.Mutex

func recoveryState(state **RecoveryState) *RecoveryState {
	recoveryInit.Lock()
	defer recoveryInit.Unlock()
	if *state == nil {
		*state = &RecoveryState{}
	}
	return *state
}

func (r *RecoveryState) start(ctx context.Context, store *tasks.Store, captured tasks.Capture, options tasks.StartOptions) (value.Map, error) {
	r.once.Do(func() { r.slot = make(chan struct{}, 1) })
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if options.Recover == r.consumed {
		options.Recover = ""
	}
	started, err := store.Start(ctx, captured, options)
	// Start validates and replaces the matching claim atomically. The old ID is
	// consumed at that transition, even if subsequent native work fails. Release
	// admission before native execution so shared SDK capacity cannot invert locks.
	if err == nil && options.Recover != "" && started["action"] == "invoke" {
		r.consumed = options.Recover
	}
	return started, err
}

func (w *ManagedWorker) Execute(ctx context.Context, request Request) (Outcome, error) {
	if w.Store == nil || w.Worker == nil || w.Spec == nil {
		return Outcome{}, errors.New("managed leaf requires worker, store and capture definition")
	}
	request, err := ResolveRole(request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	start := w.Start
	if request.ReviewerPhase != "" {
		if start.Run == "" {
			return Outcome{}, errors.New("scheduled reviewers require --run for retained phase completion")
		}
		// Separate entries retain each run's immutable originals and capture. A
		// later run cannot overwrite the evidence needed to resume this phase.
		request.ID += "/run/" + value.MustDigest(start.Run)
	}
	spec, e := w.Spec(ctx, request)
	if e != nil {
		return Outcome{}, e
	}
	captured, e := tasks.CaptureSpec(ctx, spec)
	if e != nil {
		return Outcome{}, e
	}
	if request.ReviewerPhase != "" {
		start.OnceIdentity = value.String(spec["go_reviewer_identity"])
		if start.OnceIdentity == "" {
			return Outcome{}, errors.New("scheduled reviewer capture requires governing assignment identity")
		}
	}
	// Workflow continuation targets only already attempted work. A global retry
	// or recovery request cannot consume allowances for newly eligible siblings.
	if tasks.IsContinuation(ctx) {
		manifest, err := w.Store.Read()
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
		if len(value.List(entry["attempts"])) == 0 {
			start.Retry = false
		}
		if claim := value.Obj(entry["claim"]); claim["id"] != start.Recover {
			start.Recover = ""
		}
	}
	var started value.Map
	if start.Recover != "" {
		started, e = recoveryState(&w.Recovery).start(ctx, w.Store, captured, start)
	} else {
		started, e = w.Store.Start(ctx, captured, start)
	}
	if e != nil {
		return Outcome{}, e
	}
	if started["action"] == "reuse" || started["action"] == "once_complete" {
		manifest, e := w.Store.Read()
		if e != nil {
			return Outcome{}, e
		}
		entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
		if started["action"] == "reuse" && w.Store.Describe(captured, entry)["reusable"] != true {
			return Outcome{}, errors.New("retained result changed during reuse")
		}
		saved, e := w.Store.Saved(entry)
		if e != nil {
			return Outcome{}, e
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil {
			return Outcome{}, err
		}
		out := Outcome{ID: request.ID, Complete: true, Reused: true, Report: value.Obj(saved["normalized"]), Evidence: value.String(started["result"]), Original: original}
		out.Historical = started["action"] == "once_complete"
		if raw := value.String(value.Obj(saved["native_execution"])["evidence"]); raw != "" {
			b, err := base64.StdEncoding.Strict().DecodeString(raw)
			if err != nil {
				return Outcome{}, err
			}
			native, err := value.Object(b)
			if err != nil {
				return Outcome{}, err
			}
			out.NativeReceipt = value.Obj(value.Obj(native["invocation"])["receipt"])
			out.Evidence = value.String(out.NativeReceipt["taskId"])
		}
		if request.Validate != nil {
			if err := request.Validate(out.Report); err != nil {
				return Outcome{}, err
			}
		}
		return out, nil
	}
	if started["action"] != "invoke" {
		return Outcome{ID: request.ID}, fmt.Errorf("retained work requires explicit recovery: %s", w.Store.Manifest())
	}
	claim := value.Obj(started["claim"])
	result, workErr := w.Worker.Execute(ctx, request)
	result.Historical = request.ReviewerPhase != ""
	if workErr == nil && result.Complete && request.Validate != nil {
		workErr = request.Validate(result.Report)
	}
	if result.Accepted && !value.Text(result.NativeReceipt["taskId"]) {
		return result, errors.Join(workErr, errors.New("accepted native work has no terminal receipt; original claim retained"))
	}
	// Capture again after native work. A concurrent change keeps the original
	// claim and output available for explicit recovery, rather than accepting it.
	captureCtx, captureCancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer captureCancel()
	current, e := w.Spec(captureCtx, request)
	if e != nil {
		return result, errors.Join(workErr, e)
	}
	fresh, e := tasks.CaptureSpec(captureCtx, current)
	if e != nil {
		return result, errors.Join(workErr, e)
	}
	if fresh.Fingerprint != captured.Fingerprint {
		return result, errors.Join(workErr, errors.New("task inputs changed during native execution; original claim retained"))
	}
	report := result.Report
	if report == nil {
		report = value.Map{"complete": false, "findings": []any{}, "evidence": []any{}}
	}
	status := "incomplete"
	if workErr != nil {
		status = "failed"
		report = value.Merge(report, value.Map{"complete": false})
	} else if result.Complete {
		status = "complete"
	}
	var observations []byte
	if result.NativeReceipt != nil && value.Text(result.NativeReceipt["taskId"]) && result.Evidence == result.NativeReceipt["taskId"] {
		binding, e := tasks.NativeBinding(fresh.Components, claim)
		if e == nil {
			binding["availability"], binding["tool_observations"], binding["passes"] = "available", false, []any{}
			state := "failed"
			if value.Obj(result.NativeReceipt["cost"])["status"] == "completed" {
				state = "completed"
			}
			binding["invocation"] = value.Map{"handle": result.NativeReceipt["taskId"], "state": state, "output_sha256": value.Hash(result.Original), "receipt": result.NativeReceipt}
			observations, e = value.Canonical(binding)
			if e != nil {
				return result, errors.Join(workErr, e)
			}
		}
	}
	// Cancellation must still record a terminal outcome. The storage grace is
	// bounded and never resumes or replays native work.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer cancel()
	finished, e := w.Store.FinishNative(recordCtx, fresh, value.String(claim["id"]), result.Original, report, status, observations)
	if e != nil {
		return result, errors.Join(workErr, e)
	}
	if finished["status"] != "complete" {
		result.Complete = false
		if result.Report != nil {
			result.Report = value.Merge(result.Report, value.Map{"complete": false})
		}
	}
	return result, workErr
}

// LeafDefinition persists immutable input bytes addressed by their digest. It
// never mutates the upstream manifest layout or uses an interpreter for capture.
type LeafDefinition struct {
	Store                           *tasks.Store
	Config                          config.Loader
	Repository, Upstream, Directory string
	ReadOnly                        bool
	// Execution captures the resolved provider/model and a caller assertion
	// covering every external runtime/profile/plugin/tool/callback input. Without
	// an explicit model and execution identity, results cannot be reused.
	Execution func(Request) (value.Map, error)
	Refresh   func(context.Context, Request) (Request, error)
}

func (d LeafDefinition) Spec(ctx context.Context, request Request) (value.Map, error) {
	request, err := ResolveRole(request)
	if err != nil {
		return nil, err
	}
	if d.Refresh != nil {
		expected := value.String(value.Obj(request.Inputs["repository_decisions"])["selection_fingerprint"])
		var err error
		request, err = d.Refresh(ctx, request)
		if err != nil {
			return nil, err
		}
		if expected != "" && expected != value.String(value.Obj(request.Inputs["repository_decisions"])["selection_fingerprint"]) {
			return nil, errors.New("repository decisions changed since assignment selection; preserve current claims and select again")
		}
	}
	if !d.ReadOnly {
		return nil, errors.New("managed editing requires an output-effect receipt; use explicit task recording until that port is verified")
	}
	execution := value.Map{}
	if d.Execution != nil {
		var e error
		execution, e = d.Execution(request)
		if e != nil {
			return nil, e
		}
	}
	cacheable := value.Text(execution["provider"]) && value.Text(execution["model"]) && value.Text(execution["contract"])
	settings := value.Map{}
	behavior := value.Map{}
	if request.Invocation.Skill != "" {
		selected, e := d.Config.Effective(request.Invocation.Skill, d.Repository, d.Upstream, request.Invocation.Options)
		if e != nil {
			return nil, e
		}
		settings = selected.Options
		selectedBehavior, e := d.Config.Behavior(request.Invocation.Skill, request.BehaviorRole, d.Repository, d.Upstream, request.Invocation.Behavior, request.Invocation.Options)
		if e != nil {
			return nil, e
		}
		behavior = value.Map{"role": selectedBehavior.Role, "fingerprint": selectedBehavior.Fingerprint}
	}
	files, e := tasks.Git(ctx, d.Directory, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if e != nil {
		return nil, e
	}
	// Repository read tools can inspect ignored files too. Their content is not
	// part of the source capture below; conservatively refuse cache reuse rather
	// than read potentially secret/generated ignored inputs into retained state.
	ignored, e := tasks.Git(ctx, d.Directory, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if e != nil {
		return nil, e
	}
	hasIgnored := len(ignored) != 0
	cacheable = cacheable && !hasIgnored
	if cacheable {
		// Git may skip an unreadable untracked directory with only a warning.
		// Establish traversal ourselves before declaring the capture complete.
		if e = filepath.WalkDir(d.Directory, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Name() == ".git" && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}); e != nil {
			return nil, e
		}
	}
	resources := value.Map{}
	capturer := tasks.NewResourceCapturer(ctx)
	for _, name := range strings.Split(string(files), "\x00") {
		if name == "" {
			continue
		}
		if !utf8.ValidString(name) {
			return nil, errors.New("source filename must be valid UTF-8")
		}
		resource, e := capturer.Capture(filepath.Join(d.Directory, name))
		if errors.Is(e, os.ErrNotExist) {
			resource = value.Map{"kind": "missing"}
			e = nil
		}
		if e != nil {
			return nil, e
		}
		resources[name] = resource
	}
	invocation := value.Map{"skill": request.Invocation.Skill, "instructions": request.Invocation.Instructions, "options": request.Invocation.Options, "agent": request.Invocation.Agent, "behavior": request.Invocation.Behavior, "required": request.Invocation.Required}
	if request.Invocation.Schedule != "" {
		invocation["schedule"] = request.Invocation.Schedule
	}
	payload := value.Map{"request": value.Map{"id": request.ID, "invocation": invocation, "inputs": request.Inputs, "role": request.Role, "contract": request.Contract}, "configured": settings, "selected_behavior": behavior, "source_files": resources, "execution": execution, "uncaptured_ignored_inputs": hasIgnored}
	b, e := value.Canonical(payload)
	if e != nil {
		return nil, e
	}
	snapshot := filepath.Join(d.Store.Root, "inputs", value.Hash(b)+".json")
	if previous, e := os.ReadFile(snapshot); e == nil {
		if string(previous) != string(b) {
			return nil, errors.New("immutable input snapshot collision")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	} else if e = storage.Atomic(snapshot, b); e != nil {
		return nil, e
	}
	executable, e := os.Executable()
	if e != nil {
		return nil, e
	}
	identity := request.Invocation.Skill
	if identity == "" {
		identity = "dk-workflows-go:leaf"
	}
	instructions := request.Invocation.Instructions
	if !value.Text(instructions) {
		instructions = "Perform the assigned semantic leaf using the captured options and source evidence"
	}
	spec := value.Map{"repository": d.Store.Subject["repository"], "pr": d.Store.Subject["pr"], "task": value.Map{"id": request.ID, "instructions": instructions}, "skill": value.Map{"identity": identity, "resources": value.Map{"go_runtime": executable}}, "instructions": value.Map{}, "inputs": value.Map{"assignment": snapshot}, "options": value.Map{"invocation": invocation, "configured": settings}, "cacheable": cacheable, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}
	if request.ReviewerPhase != "" {
		runtime, err := tasks.Resource(executable)
		if err != nil {
			return nil, err
		}
		// Dynamic source and predecessor reports deliberately do not govern the
		// once-per-run obligation. All other assignment inputs remain pinned.
		inputs := value.Merge(request.Inputs, value.Map{})
		for _, key := range []string{"previous", "tasks", "run_start", "review_context", "head", "base", "target"} {
			delete(inputs, key)
		}
		spec["go_reviewer_identity"] = value.MustDigest(value.Map{"invocation": invocation, "configured": settings, "behavior": behavior, "execution": execution, "runtime": runtime, "inputs": inputs, "phase": request.ReviewerPhase, "role": request.Role, "contract": request.Contract})
	}
	return spec, nil
}
