package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDecodeReportRejectsOverflowBeforeRecording(t *testing.T) {
	t.Parallel()
	_, err := DecodeReport(`{"complete":true,"findings":[],"evidence":[],"summary":"done","n":1e400}`)
	if err == nil || !strings.Contains(err.Error(), "invalid JSON number") {
		t.Fatalf("expected structured numeric input error, got %v", err)
	}
}

type leafBackend func(context.Context, agents.Request) (agents.Response, error)

func (f leafBackend) Run(ctx context.Context, r agents.Request, _ func(agents.Event)) (agents.Response, error) {
	return f(ctx, r)
}
func TestNativeLeafRestrictionsAndInstructionOnlyAssignments(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			var calls, recorded atomic.Int32
			w := SDKWorker{Provider: provider, Directory: t.TempDir(), Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, OnResult: func(Request, agents.Result) error { recorded.Add(1); return nil }}
			w.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
				calls.Add(1)
				if provider == agents.Codex {
					thread := value.Obj(r.Agent.Native["thread"])
					features := value.Obj(thread["config"])
					if len(features) != 6 {
						return agents.Response{}, fmt.Errorf("missing executable feature restrictions: %v", features)
					}
					for key, v := range features {
						if v != false {
							t.Errorf("executable feature %s exposed", key)
						}
					}
				} else {
					tools, ok := r.Agent.Native["tools"].([]any)
					if !ok || len(tools) != 0 {
						return agents.Response{}, fmt.Errorf("native executable tools exposed: %#v", r.Agent.Native["tools"])
					}
				}
				decision, e := r.Agent.OnApproval(ctx, agents.ApprovalRequest{})
				if e != nil || decision != agents.Deny {
					return agents.Response{}, fmt.Errorf("native approval escaped controller: %v %v", decision, e)
				}
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["fixture"],"summary":"checked"}`}, nil
			})
			outcome, e := w.Execute(context.Background(), Request{ID: "verification", Role: "verifier", Invocation: config.Invocation{Instructions: "Verify supplied finding", Options: value.Map{}, Required: true}})
			if e != nil || !outcome.Complete || outcome.Evidence == "" || calls.Load() != 1 || recorded.Load() != 1 {
				t.Fatal(outcome, e)
			}
		})
	}
}
func TestLeafConcurrencySharedAcrossPlans(t *testing.T) {
	t.Parallel()
	var active, peak atomic.Int32
	var releaseOnce sync.Once
	overlapping := make(chan struct{})
	w := SDKWorker{Provider: agents.Claude, Concurrency: 2, Directory: t.TempDir(), Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Backend: leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		n := active.Add(1)
		for {
			old := peak.Load()
			if old >= n || peak.CompareAndSwap(old, n) {
				break
			}
		}
		defer active.Add(-1)
		// Keep the first invocation active until the second has started.
		if n >= 2 {
			releaseOnce.Do(func() { close(overlapping) })
		}
		select {
		case <-overlapping:
		case <-ctx.Done():
			return agents.Response{}, ctx.Err()
		}
		return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":[]}`)}, nil
	})}
	e := Engine{Worker: &w, Concurrency: 20}
	group := []config.Invocation{}
	for n := 0; n < 8; n++ {
		group = append(group, config.Invocation{Role: "assessor", Instructions: "Assess", Options: value.Map{}, Required: true})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := e.groups(ctx, Request{ID: "root"}, [][]config.Invocation{group}, nil); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 2 {
		t.Fatal("global limit not applied", peak.Load())
	}
}
func TestRepositoryWritesCompareCurrentBytesAndRejectSymlinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	tools, e := RepositoryTools(root, true)
	if e != nil {
		t.Fatal(e)
	}
	var write agents.Tool
	for _, tool := range tools {
		if tool.Name == "write_file" {
			write = tool
		}
	}
	invoke := func(expected, content string) error {
		b, _ := json.Marshal(value.Map{"path": "new.go", "expected_sha256": expected, "content": content})
		_, e := write.Execute(context.Background(), b)
		return e
	}
	if e = invoke("", "one"); e != nil {
		t.Fatal(e)
	}
	if e = invoke("", "overwrite"); e == nil {
		t.Fatal("existing bytes overwritten without hash")
	}
	if e = invoke(value.Hash([]byte("one")), "two"); e != nil {
		t.Fatal(e)
	}
	if e = invoke(value.Hash([]byte("one")), "stale"); e == nil {
		t.Fatal("stale write accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if e = os.WriteFile(outside, []byte("protected"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(outside, filepath.Join(root, "link")); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(value.Map{"path": "link", "expected_sha256": value.Hash([]byte("protected")), "content": "escaped"})
	if _, e = write.Execute(context.Background(), b); e == nil {
		t.Fatal("write followed external symlink")
	}
	actual, _ := os.ReadFile(outside)
	if string(actual) != "protected" {
		t.Fatal("external bytes changed")
	}
}

func TestCanceledLeafCollectsTerminalAccounting(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var recorded atomic.Int32
	w := SDKWorker{Provider: agents.Claude, Directory: t.TempDir(), Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Backend: leafBackend(func(ctx context.Context, _ agents.Request) (agents.Response, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond)
		return agents.Response{}, ctx.Err()
	}), OnResult: func(_ Request, result agents.Result) error {
		if result.TaskID == "" || result.Cost.Status != "cancelled" {
			return fmt.Errorf("missing terminal canceled receipt: %#v", result)
		}
		recorded.Add(1)
		return nil
	}}
	go func() { <-started; cancel() }()
	outcome, err := w.Execute(ctx, Request{ID: "canceled", Role: "assessor", Invocation: config.Invocation{Instructions: "Assess", Options: value.Map{}}})
	if err == nil || !outcome.Accepted || outcome.Evidence == "" || recorded.Load() != 1 {
		t.Fatal(outcome, err, recorded.Load())
	}
}
