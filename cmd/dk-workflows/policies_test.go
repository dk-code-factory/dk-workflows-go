package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func cliPolicy() policies.Policy {
	return policies.Policy{ID: "semantic-gate", Source: policies.Source{Kind: "request", Quote: "Ask before changing security semantics"}, Instruction: "Ask before changing security semantics", Scope: policies.Scope{Semantic: "security semantics"}, Interpretation: "semantic", Evidence: "Original user evidence requires a scoped gate", Ambiguity: "Does security semantics include this task?"}
}
func TestDecisionPolicyCLIStructuredAdmissionAndUnknownEvidence(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "uninstalled")
	input := filepath.Join(t.TempDir(), "request.json")
	policy := cliPolicy()
	policy.Interpretation = "structured"
	policy.Evidence = ""
	policy.Ambiguity = ""
	request := value.Map{"id": "inspect", "invocation": value.Map{"skill": "dk-workflows:dk-config", "instructions": policy.Source.Quote}, "decision_policies": policies.Admission{Policies: []policies.Policy{policy}}, "inputs": value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}}
	if err := storage.Write(input, request); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"run", "--input", input, "--runtime", runtime, "--directory", dir}
	if err := command(context.Background(), args, &out, &diag, loc); err != nil {
		t.Fatal(err, diag.String())
	}
	result, err := value.Object(out.Bytes())
	if err != nil || result["complete"] != true {
		t.Fatal(out.String(), err)
	}
	admitted, err := (policies.Resolver{Locations: loc, Directory: dir}).Admit(policy.Source.Quote, policies.Admission{Policies: []policies.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	request["decision_policy_profile"] = admitted
	if err = storage.Write(input, request); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err = command(context.Background(), args, &out, &diag, loc); err == nil {
		t.Fatal("unretained caller supplied derived authority")
	}
	delete(request, "decision_policy_profile")
	policy.Source.Quote = "invented user quote"
	request["decision_policies"] = policies.Admission{Policies: []policies.Policy{policy}}
	if err = storage.Write(input, request); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err = command(context.Background(), args, &out, &diag, loc); err == nil {
		t.Fatal("CLI accepted invented original evidence")
	}
	if _, err = os.Stat(runtime); !os.IsNotExist(err) {
		t.Fatal("deterministic admission launched native work", err)
	}
}

type cliExit struct {
	err         error
	diagnostics string
}
type cliTransport struct {
	input  *io.PipeWriter
	output *io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
	exit   cliExit // read only after done closes
}

func startCLITransport(parent context.Context, run func(context.Context, io.Reader, io.Writer, io.Writer) error) *cliTransport {
	ctx, cancel := context.WithCancel(parent)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &cliTransport{input: inW, output: outR, cancel: cancel, done: make(chan struct{})}
	// io.Pipe writes do not observe context. These unblockers also cover exits
	// before plugin.New/Serve install their normal scanner and close defers.
	stopClose := context.AfterFunc(ctx, func() {
		_ = inR.CloseWithError(ctx.Err())
		_ = outW.CloseWithError(ctx.Err())
	})
	go func() {
		defer stopClose()
		var diagnostics bytes.Buffer
		err := run(ctx, inR, outW, &diagnostics)
		c.exit = cliExit{err: err, diagnostics: diagnostics.String()}
		transportErr := err
		if c.exit.diagnostics != "" {
			transportErr = errors.Join(err, fmt.Errorf("plugin diagnostics: %s", c.exit.diagnostics))
		}
		_ = inR.CloseWithError(transportErr)
		_ = outW.CloseWithError(transportErr)
		close(c.done)
	}()
	return c
}
func (c *cliTransport) close() cliExit {
	_ = c.input.Close()
	// Let normal EOF drain first; cancellation remains an independent unblocker
	// for a server that cannot finish its normal input/shutdown path.
	stopCancel := time.AfterFunc(100*time.Millisecond, func() {
		c.cancel()
		_ = c.output.Close()
	})
	defer stopCancel.Stop()
	defer c.cancel()
	defer c.output.Close()
	select {
	case <-c.done:
		return c.exit
	case <-time.After(10 * time.Second):
		return cliExit{err: errors.New("server did not stop within fixture shutdown bound")}
	}
}

func pluginTestSession(t *testing.T, ctx context.Context, loc storage.Locations, runtime string) (*json.Encoder, *json.Decoder, func()) {
	t.Helper()
	transport := startCLITransport(ctx, func(ctx context.Context, input io.Reader, output, diagnostics io.Writer) error {
		return pluginCommand(ctx, []string{"serve", "--runtime", runtime}, input, output, diagnostics, loc)
	})
	stop := sync.OnceFunc(func() {
		if exit := transport.close(); exit.err != nil {
			t.Error(exit.err, exit.diagnostics)
		}
	})
	t.Cleanup(stop)
	return json.NewEncoder(transport.input), json.NewDecoder(transport.output), stop
}

func TestDecisionPolicyCLITransportUnblocksEarlyFailureAndCancellation(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"manager-startup", "flag-diagnostics", "cancellation-before-read"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			args := []string{"serve", "--runtime", filepath.Join(t.TempDir(), "uninstalled")}
			if failure == "manager-startup" {
				loc.Env = func(key string) string {
					if key == "XDG_STATE_HOME" {
						return "invalid-relative-path"
					}
					return ""
				}
			} else if failure == "flag-diagnostics" {
				args = append(args, "--unknown-policy-fixture-flag")
			}
			c := startCLITransport(ctx, func(ctx context.Context, input io.Reader, output, diagnostics io.Writer) error {
				if failure == "cancellation-before-read" {
					<-ctx.Done()
					return ctx.Err()
				}
				return pluginCommand(ctx, args, input, output, diagnostics, loc)
			})
			defer c.close()
			entered, written := make(chan struct{}), make(chan error, 1)
			go func() {
				close(entered)
				written <- json.NewEncoder(c.input).Encode(value.Map{"jsonrpc": "2.0", "id": "init", "method": "initialize"})
			}()
			<-entered
			if failure == "cancellation-before-read" {
				cancel()
			}
			select {
			case err := <-written:
				if err == nil {
					t.Fatal("unread initial frame was accepted")
				}
				if failure == "flag-diagnostics" && !strings.Contains(err.Error(), "unknown-policy-fixture-flag") {
					t.Fatal("initial write hid startup diagnostics", err)
				}
			case <-time.After(2 * time.Second):
				// Cleanup can release even a broken helper before reporting failure.
				_ = c.input.Close()
				t.Fatal("initial synchronous pipe write outlived local failure/cancellation bound")
			}
			exit := c.close()
			if exit.err == nil || failure == "manager-startup" && !strings.Contains(exit.err.Error(), "XDG_STATE_HOME must be absolute") || failure == "flag-diagnostics" && !strings.Contains(exit.diagnostics, "unknown-policy-fixture-flag") || failure == "cancellation-before-read" && !errors.Is(exit.err, context.Canceled) {
				t.Fatal("startup/cancellation cause or diagnostics lost", exit)
			}
		})
	}
}

func TestDecisionPolicyPluginForwardsRetainedProfileToCLIAndAnswers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel) // close the transport before canceling its parent (LIFO)
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "not-installed")
	encoder, decoder, _ := pluginTestSession(t, ctx, loc, runtime)
	counter := 0
	rpc := func(method string, params any) value.Map {
		t.Helper()
		counter++
		id := strconv.Itoa(counter)
		if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var reply value.Map
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply["id"] != id || reply["error"] != nil {
			t.Fatal(reply)
		}
		return value.Obj(reply["result"])
	}
	rpc("initialize", value.Map{"protocolVersion": "2025-06-18"})
	if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	invoke := func(name string, args any) value.Map {
		t.Helper()
		result := rpc("tools/call", value.Map{"name": name, "arguments": args})
		if result["isError"] == true {
			t.Fatal(result)
		}
		return value.Obj(result["structuredContent"])
	}
	policy := cliPolicy()
	accepted := invoke("start_workflow", plugin.Input{Skill: "dk-workflows:dk-config", Request: policy.Source.Quote, Directory: checkout, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}})
	id := value.String(accepted["id"])
	wait := func(waitCtx context.Context) value.Map {
		t.Helper()
		for {
			if err := waitCtx.Err(); err != nil {
				t.Fatal("workflow status wait exceeded its deadline", err)
			}
			result := invoke("wait_workflow", value.Map{"id": id, "wait_seconds": 5})
			if result["state"] != "queued" && result["state"] != "running" {
				return result
			}
		}
	}
	result := wait(ctx)
	if result["state"] != "blocked" {
		t.Fatal("real retained CLI did not pause ambiguity", result)
	}
	reports := result["decision_reports"]
	if len(value.List(reports)) != 1 || value.Obj(value.List(reports)[0])["state"] != "unresolved" {
		t.Fatal("production MCP/CLI omitted private report", result)
	}
	if status := invoke("workflow_status", value.Map{"id": id}); !value.Equal(status["decision_reports"], reports) {
		t.Fatal("status changed unresolved decision report", status)
	}
	var question policies.Question
	questions := value.Obj(value.Obj(result["decision_policies"])["questions"])
	if len(questions) != 1 {
		t.Fatal("no private scoped question", result)
	}
	for _, q := range questions {
		if err := policies.Decode(q, &question); err != nil {
			t.Fatal(err)
		}
	}
	awaitPolicyOwnerRelease(t, ctx, loc, id)
	answered := invoke("answer_workflow", value.Map{"id": id, "question": question.ID, "governing": question.Governing, "statement": "Yes, includes this task", "interpretation": "includes this task"})
	if answered["state"] != "blocked" || value.Obj(value.List(answered["decision_reports"])[0])["state"] != "answered" {
		t.Fatal("answer resumed or omitted report", answered)
	}
	// Repeated explicit continuation is idempotent even across owner release.
	continuation, stopContinuation := context.WithTimeout(ctx, 10*time.Second)
	defer stopContinuation()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		invoke("resume_workflow", value.Map{"id": id})
		result = wait(continuation)
		if result["state"] == "succeeded" {
			break
		}
		if result["state"] != "blocked" {
			t.Fatal("unexpected continuation state", result)
		}
		select {
		case <-continuation.Done():
			t.Fatal("continuation did not complete before deadline", result, continuation.Err())
		case <-tick.C:
		}
	}
	// Repeating continuation after success returns the same retained result.
	if repeated := invoke("resume_workflow", value.Map{"id": id}); repeated["state"] != "succeeded" || repeated["id"] != id || !value.Equal(repeated["result"], result["result"]) {
		t.Fatal("completed continuation changed result", repeated, result)
	}
	if result["state"] != "succeeded" {
		t.Fatal("real CLI did not reuse applicable explicit clarification", result)
	}
	root, _ := loc.Path("tasks")
	request, err := storage.Read(filepath.Join(root, "plugin-runs", id, "request.json"))
	if err != nil {
		t.Fatal(err)
	}
	var profile policies.Profile
	if err = policies.Decode(request["decision_policy_profile"], &profile); err != nil {
		t.Fatal(err)
	}
	if profile.Request != value.Hash([]byte(policy.Source.Quote)) || value.Obj(request["invocation"])["instructions"] != policy.Source.Quote {
		t.Fatal("lost immutable original evidence")
	}
	if err = policies.CheckWrite(&profile, policies.Context{Task: id, Paths: []string{"any.go"}}); err == nil || !strings.Contains(err.Error(), "binding human gate") {
		t.Fatal("clarification granted source authority", err)
	}
	if _, err = os.Stat(runtime); !os.IsNotExist(err) {
		t.Fatal("admission/answer touched model runtime", err)
	}
}
