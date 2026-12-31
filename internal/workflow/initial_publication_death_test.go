package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type initialDeathState struct {
	Home, Directory, Runtime, ID, Tip, Body, Remote string
	Created                                         value.Map
	Creates                                         int
	Calls                                           map[string]int
}

func TestInitialPublicationProcessDeathRecovery(t *testing.T) {
	t.Parallel()
	if window := os.Getenv("DK_INITIAL_PUBLICATION_CHILD"); window != "" {
		root := os.Getenv("DK_INITIAL_PUBLICATION_ROOT")
		x := newInitialFixture(t)
		x.f.beforeDevelop = func(r *Runtime) {
			if window == "association" && r.PR != "" {
				state := initialDeathState{x.f.loc.Home, x.f.dir, x.f.runtime, x.f.id, x.f.tip, x.f.body, x.remote, x.created, x.creates, x.f.calls}
				raw, err := json.Marshal(state)
				if err != nil {
					t.Error(err)
					return
				}
				if err = storage.Atomic(filepath.Join(root, "ready.json"), raw); err != nil {
					t.Error(err)
					return
				}
				select {}
			}
			r.initialPublicationFault = func(phase string) error {
				reached := window == "before-send" && phase == "before-send" || window == "push" && phase == "after-native-result" && x.creates == 0 || window == "create" && phase == "after-native-result" && x.creates == 1
				if !reached {
					return nil
				}
				state := initialDeathState{x.f.loc.Home, x.f.dir, x.f.runtime, x.f.id, x.f.tip, x.f.body, x.remote, x.created, x.creates, x.f.calls}
				raw, err := json.Marshal(state)
				if err != nil {
					return err
				}
				if err = storage.Atomic(filepath.Join(root, "ready.json"), raw); err != nil {
					return err
				}
				select {}
			}
		}
		status, err := x.f.run(nil)
		t.Fatal("child left native interruption boundary", status, err)
		return
	}
	for _, window := range []string{"before-send", "push", "create", "association"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInitialPublicationProcessDeathRecovery$", "-test.count=1", "-test.timeout=30s")
			cmd.Env = append(os.Environ(), "TMPDIR="+root, "DK_INITIAL_PUBLICATION_CHILD="+window, "DK_INITIAL_PUBLICATION_ROOT="+root)
			var logs bytes.Buffer
			cmd.Stdout = &logs
			cmd.Stderr = &logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			wait := make(chan error, 1)
			go func() { wait <- cmd.Wait() }()
			joined := false
			defer func() {
				if !joined {
					_ = cmd.Process.Kill()
					<-wait
				}
			}()
			var state initialDeathState
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
		readiness:
			for {
				if raw, err := os.ReadFile(filepath.Join(root, "ready.json")); err == nil {
					decoder := json.NewDecoder(bytes.NewReader(raw))
					decoder.UseNumber()
					if err = decoder.Decode(&state); err != nil {
						t.Fatal(err)
					}
					break readiness
				}
				select {
				case err := <-wait:
					joined = true
					t.Fatal("native child stopped before atomic readiness", err, logs.String())
				case <-ctx.Done():
					_ = cmd.Process.Kill()
					<-wait
					joined = true
					t.Fatal("native child missed bounded interruption boundary", ctx.Err(), logs.String())
				case <-ticker.C:
				}
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			waitErr := <-wait
			joined = true
			var exit *exec.ExitError
			if !errors.As(waitErr, &exit) {
				t.Fatal("native child did not report actual process death", waitErr)
			}
			native, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !native.Signaled() || native.Signal() != syscall.SIGKILL {
				t.Fatal("native child was not SIGKILLed", waitErr)
			}
			t.Logf("joined original native child pid=%d window=%s signal=%s", cmd.Process.Pid, window, native.Signal())
			f := &issueAlternativeFixture{t: t, loc: storage.Locations{Home: state.Home}, dir: state.Directory, runtime: state.Runtime, id: state.ID, tip: state.Tip, body: state.Body, mode: "semi-manual", implement: true, bound: true, policy: implementationUnrelatedPolicy(), calls: state.Calls, observed: map[string]value.Map{}, publication: &plugin.InitialPublication{Version: 1, Base: "main", Title: "Fix parser", Body: "Fixes #7\n"}}
			x := &initialFixture{f: f, remote: state.Remote, created: state.Created, creates: state.Creates}
			bindInitialFixture(x, f.api())
			calls := value.Clone(f.calls)
			// A client that lost the original response may repeat Start before
			// deciding to resume. Only explicit continuation may reconcile effects.
			control, err := tasks.OpenWorkflow(f.loc, state.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			readControl := func() []byte {
				t.Helper()
				b, err := os.ReadFile(filepath.Join(control.Root, "control.json"))
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			before := readControl()
			duplicate, err := f.run(nil)
			if err != nil || duplicate["id"] != state.ID || duplicate["state"] != "interrupted" {
				t.Fatal("duplicate request lost interrupted workflow", duplicate["id"], duplicate["state"], err)
			}
			if !bytes.Equal(before, readControl()) || !value.Equal(f.calls, calls) || x.creates != state.Creates {
				t.Fatal("duplicate start changed task history or replayed work before resume")
			}
			for i := 0; i < 2; i++ {
				status, err := f.run(&tasks.Continuation{})
				if err != nil {
					t.Fatal(err)
				}
				complete := initialReport(status)["initial_publication_complete"] == true
				if complete == (window == "before-send") {
					t.Fatalf("process death had wrong recovery: window=%s error=%v report=%v", window, status["error"], value.Obj(value.Obj(status["result"])["report"]))
				}
			}
			if !value.Equal(f.calls, calls) {
				t.Fatal("native semantic work/budgets replayed after process death", f.calls, calls)
			}
			expected := 1
			if window == "before-send" {
				expected = 0
			}
			if x.creates != expected {
				t.Fatal("native process recovery created duplicate publication", x.creates)
			}
		})
	}
}
