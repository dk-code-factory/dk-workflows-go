package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
func TestDecisionPolicyPluginForwardsRetainedProfileToCLIAndAnswers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	checkout := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "not-installed")
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var diagnostics bytes.Buffer
		err := pluginCommand(ctx, []string{"serve", "--runtime", runtime}, inR, outW, &diagnostics, loc)
		_ = outW.Close()
		done <- err
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("server did not stop")
		}
		_ = outR.Close()
	})
	encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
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
			result := invoke("wait_workflow", value.Map{"id": id, "wait_seconds": 1})
			if result["state"] != "queued" && result["state"] != "running" {
				return result
			}
		}
	}
	result := wait(ctx)
	if result["state"] != "blocked" {
		t.Fatal("real retained CLI did not pause ambiguity", result)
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
	invoke("answer_workflow", value.Map{"id": id, "question": question.ID, "governing": question.Governing, "statement": "Yes, includes this task", "interpretation": "includes this task"})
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
