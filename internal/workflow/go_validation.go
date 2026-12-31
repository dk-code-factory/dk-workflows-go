package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// GoTestOperationID names an exact accepted selection, not an executable command.
func GoTestOperationID(test config.GoTestSelection) string {
	return "go-test:" + test.Path + ":" + test.Name
}

func regularGoInput(root, name string) ([]byte, error) {
	path := filepath.Join(root, filepath.FromSlash(name))
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if physical != path {
		return nil, errors.New("Go validation inputs cannot traverse symlinks")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8<<20 {
		return nil, errors.New("Go validation requires bounded regular source files")
	}
	return os.ReadFile(path)
}

func GoTestOperations(directory string, selected []config.GoTestSelection) ([]ValidationOperation, error) {
	return goTestOperations(context.Background(), directory, selected)
}

func goTestOperations(ctx context.Context, directory string, selected []config.GoTestSelection) ([]ValidationOperation, error) {
	result := []ValidationOperation{}
	for _, test := range selected {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		environment := goValidationEnvironment()
		if _, ok := servicepolicy.Bound(ctx); ok {
			environment = isolatedEnvironment()
		}
		evidence, err := inspectGoTestEvidence(ctx, directory, test, environment)
		if err != nil {
			return nil, err
		}
		selection := test
		command := &projectCommand{recipe: "go-test", test: test}
		result = append(result, ValidationOperation{ID: GoTestOperationID(test), Revision: "go-exact-test-v5", Kind: TargetedTest, Effect: ValidationTestEffect, Tests: []SelectedTest{{Path: test.Path, Name: test.Name}}, Paths: evidence.Paths, goEvidence: evidence, project: isGoWorkspace(ctx), command: command, environment: environment, tool: evidence.Tool, Execute: func(ctx context.Context) (value.Map, error) {
			if _, ok := servicepolicy.Bound(ctx); !ok && evidence.Tool["runner"] == runnerVersion {
				return nil, errors.New("missing service validation authority")
			}
			// Reparse current AST/import scope immediately before the native dispatch.
			fresh, err := inspectGoTestEvidence(ctx, directory, selection, environment)
			if err != nil {
				return nil, err
			}
			if !value.Equal(fresh, evidence) {
				return nil, errors.New("Go test compilation scope changed; needs-refresh")
			}
			return executeGoTest(ctx, directory, selection, environment, evidence.Tool)
		}})
	}
	return result, nil
}

// testOutput retains bounded output while observing run/pass/fail JSON events
// throughout the stream, including after the retained output is truncated.
type testOutput struct {
	mu                       sync.Mutex
	bytes, line              []byte
	dropping, truncated, ran bool
	runs                     int
	invalid                  bool
	terminal, name           string
	total                    int64
	digest                   hash.Hash
}

func (w *testOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	w.total += int64(n)
	if w.digest == nil {
		w.digest = sha256.New()
	}
	_, _ = w.digest.Write(p)
	remaining := 64*1024 - len(w.bytes)
	if remaining > len(p) {
		remaining = len(p)
	}
	w.bytes = append(w.bytes, p[:remaining]...)
	w.truncated = w.truncated || remaining < len(p)
	for _, c := range p {
		if c == '\n' {
			if !w.dropping {
				var event struct{ Action, Test string }
				if json.Unmarshal(w.line, &event) == nil && event.Test == w.name {
					if event.Action == "run" {
						w.runs++
						w.ran = true
						if w.runs != 1 {
							w.invalid = true
						}
					}
					if event.Action == "pass" || event.Action == "fail" || event.Action == "skip" {
						if w.terminal != "" || w.runs != 1 {
							w.invalid = true
						}
						if w.terminal != "fail" && w.terminal != "skip" {
							w.terminal = event.Action
						}
					}
				}
			}
			w.line = w.line[:0]
			w.dropping = false
		} else if len(w.line) < 64*1024 && !w.dropping {
			w.line = append(w.line, c)
		} else {
			w.dropping = true
		}
	}
	return n, nil
}

// executeGoTest executes only an admitted selected test. No executable,
// command arguments, selector regex or environment can be supplied by a model.
func executeGoTest(parent context.Context, directory string, test config.GoTestSelection, environment []string, tool value.Map) (value.Map, error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	output := &testOutput{name: test.Name}
	stderr := &metadataOutput{limit: 64 << 10}
	process, err := runProjectProcess(ctx, directory, projectCommand{recipe: "go-test", test: test}, environment, tool, output, stderr)
	result := value.Map{"command": "go", "arguments": process.Arguments, "selected_test": test, "exit_status": process.Exit, "output": string(output.bytes), "output_truncated": output.truncated, "stderr": stderr.String(), "stderr_truncated": stderr.truncated, "selected_test_ran": output.ran, "selected_test_result": output.terminal, "necessary_compilation": true, "route": "local", "process_started": process.Started, "process_joined": process.Joined, "deadline_exceeded": process.Deadline, "canceled": process.Canceled}
	err = errors.Join(err, tasks.RetainProjectOutput(result, "output", output.bytes), tasks.RetainProjectOutput(result, "stderr", stderr.Bytes()))
	stdoutDigest := value.Hash(nil)
	if output.digest != nil {
		stdoutDigest = hex.EncodeToString(output.digest.Sum(nil))
	}
	result["stdout_bytes"], result["stderr_bytes"] = output.total, stderr.total
	result["stdout_sha256"], result["stderr_sha256"] = stdoutDigest, stderr.Digest()
	if ctx.Err() != nil {
		result["interrupted"] = true
		return result, ctx.Err()
	}
	if err != nil {
		return result, fmt.Errorf("selected Go test failed: %w", err)
	}
	if !output.ran || output.runs != 1 || output.invalid || output.terminal != "pass" {
		return result, errors.New("selected Go test did not run and pass")
	}
	return result, nil
}

func (r *Runtime) validationBrokerContext(ctx context.Context, request Request) (*ValidationBroker, error) {
	if r.Validation == nil {
		return nil, errors.New("validation broker unavailable")
	}

	b := *r.Validation
	b.PR = r.PR
	id := value.String(request.Inputs["operation"])
	b.Operations = nil
	for _, op := range r.Validation.Operations {
		if op.ID == id {
			b.Operations = append(b.Operations, op)
		}
	}
	if b.GoTests {
		if err := request.ValidationProfile.Validate(); err != nil {
			return nil, err
		}
		for _, test := range request.ValidationProfile.TargetedTests {
			if GoTestOperationID(test) != id {
				continue
			}
			ops, err := goTestOperations(ctx, r.Directory, []config.GoTestSelection{test})
			if err != nil {
				return nil, err
			}
			b.Operations = append(b.Operations, ops...)
		}
		if kind, project := projectOperationKind(id); project {
			if err := admitValidation(request.ValidationProfile, kind); err != nil {
				return nil, err
			}
			projects, err := projectOperations(ctx, r.Directory, b.Config.Locations, id)
			if err != nil {
				return nil, err
			}
			for _, op := range projects {
				if op.ID == id {
					b.Operations = append(b.Operations, op)
				}
			}
		}
	}
	return &b, nil
}
func (r *Runtime) runValidation(ctx context.Context, request Request) (Outcome, error) {
	out := Outcome{ID: request.ID}
	var attachErr error
	request, attachErr = r.attachDevelopment(ctx, request)
	if attachErr != nil {
		return out, attachErr
	}
	if err := request.ValidationProfile.Validate(); err != nil {
		return out, err
	}
	request.Role = "validation-controller"
	request, err := validationControllerRequest(request)
	if err != nil {
		return out, err
	}
	if r.PR != "" {
		var err error
		request, err = r.RefreshStageContext(ctx, request)
		if err != nil {
			return out, err
		}
	}
	tools, err := r.repositoryToolsContext(ctx, false, request, value.String(request.Inputs["operation"]))
	if err != nil {
		return out, err
	}
	for _, tool := range tools {
		if tool.Name != "run_validation" {
			continue
		}
		raw, _ := json.Marshal(value.Map{"operation": request.Inputs["operation"]})
		result, err := tool.Execute(ctx, raw)
		out.validationFailure = err != nil
		out.Report = value.Map{"complete": err == nil, "validation": result}
		out.Complete = err == nil
		return out, err
	}
	return out, errors.New("selected validation operation unavailable")
}
func (r *Runtime) captureValidation(ctx context.Context, request Request) (tasks.Capture, error) {
	var attachErr error
	request, attachErr = r.attachDevelopment(ctx, request)
	if attachErr != nil {
		return tasks.Capture{}, attachErr
	}
	request, err := validationControllerRequest(request)
	if err != nil {
		return tasks.Capture{}, err
	}
	if r.PR != "" {
		if _, err := r.RefreshStageContext(ctx, request); err != nil {
			return tasks.Capture{}, err
		}
	}
	b, err := r.validationBrokerContext(ctx, request)
	if err != nil {
		return tasks.Capture{}, err
	}
	// Selection also determines whether a repair falls back to the broad
	// suite. A cached checkpoint must still cover the accepted selection.
	if err = b.checkProfile(request, false); err != nil {
		return tasks.Capture{}, err
	}
	for _, op := range b.Operations {
		if op.ID == value.String(request.Inputs["operation"]) {
			if err := validateOperation(op, request); err != nil {
				return tasks.Capture{}, err
			}
			if op.Kind != TargetedTest {
				if err = b.checkProfile(request, true); err != nil {
					return tasks.Capture{}, err
				}
			}
			if err = admitValidation(request.ValidationProfile, op.Kind); err != nil {
				return tasks.Capture{}, err
			}
			source, err := validationSources(ctx, b.Directory, op)
			if err != nil {
				return tasks.Capture{}, err
			}
			cacheable := validationReuseEligible(ctx, b.Directory, b.ReuseContract)
			if err := ctx.Err(); err != nil {
				return tasks.Capture{}, err
			}
			setup, err := b.operationSetup(ctx, request, op)
			if err != nil {
				return tasks.Capture{}, err
			}
			consumed := value.Map{"source": source, "recipe": validationRecipe(op), "reuse_contract": b.ReuseContract}
			if op.Kind == TargetedTest {
				consumed["selection"] = request.ValidationProfile.TargetedTests
			} else {
				consumed["broad_policy"] = request.ValidationProfile
			}
			if request.development != nil {
				consumed["development_authority"] = request.development.payload()
			}
			if setup != nil {
				consumed["repository_setup"] = setup
			}
			return tasks.Capture{Cacheable: cacheable, Fingerprint: value.MustDigest(consumed)}, nil
		}
	}
	return tasks.Capture{}, errors.New("unrecognized selected validation operation")
}

// Selected source hashes are not complete environment receipts. Reuse requires
// the existing caller assertion for toolchain/runtime/test external inputs and
// known checkout visibility; ignored contents are never copied into evidence.
func validationReuseEligible(ctx context.Context, directory, contract string) bool {
	if !value.Text(contract) {
		return false
	}
	ignored, err := tasks.Git(ctx, directory, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil || len(ignored) != 0 {
		return false
	}
	remaining := 100000
	err = filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		remaining--
		if remaining < 0 {
			return errors.New("validation reuse traversal bound exceeded")
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	return err == nil
}

// The model tool accepts only operation. Engine request metadata is separately
// verified against private provenance generated at each controller evidence boundary.
func validationControllerRequest(request Request) (Request, error) {
	request, err := bindStageInputs(request)
	if err != nil {
		return request, err
	}
	if !value.Text(request.Inputs["operation"]) {
		return request, errors.New("validation controller requires inputs.operation with one registered selection")
	}
	for key := range request.Inputs {
		if key == "operation" {
			continue
		}
		if !controllerEvidenceField(key) || !request.hasControllerEvidence(key) {
			return request, fmt.Errorf("validation controller accepts only its registered operation and verified controller stage evidence: %s", key)
		}
	}
	return request, nil
}

// withControllerEvidence records only the field just produced by trusted controller
// code. It never endorses other inherited inputs. Clone the private map because
// sibling stages may derive evidence concurrently from the same parent.
func (request Request) withControllerEvidence(key string, evidence any) Request {
	proofs := make(map[string]string, len(request.controllerEvidence)+1)
	for name, digest := range request.controllerEvidence {
		proofs[name] = digest
	}
	request.Inputs = value.Merge(request.Inputs, value.Map{key: evidence})
	// Merge normalizes typed aggregate outcomes to delivered JSON maps. Bind
	// those exact delivered bytes, rather than the pre-normalization structs.
	proofs[key] = value.MustDigest(request.Inputs[key])
	request.controllerEvidence = proofs
	return request
}

func controllerEvidenceField(key string) bool {
	switch key {
	case "previous", "run_start", "tasks", "review_context", "repository_decisions", "development_alternatives", integrationEvidenceKey, "ownership", "head", "base", "target":
		return true
	}
	return false
}

func (request Request) hasControllerEvidence(key string) bool {
	return request.controllerEvidence[key] != "" && request.controllerEvidence[key] == value.MustDigest(request.Inputs[key])
}
