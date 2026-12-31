package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const fixtureRepo = "github.com/o/r"

type crashFixture struct {
	root, phase string
	child       bool
	loc         storage.Locations
}

func (f crashFixture) stop(at string) {
	if f.child && at == f.phase {
		fmt.Println("ready", at)
		for {
			time.Sleep(time.Second)
		}
	}
}
func (f crashFixture) effect(name string) error {
	file, err := os.OpenFile(filepath.Join(f.root, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.WriteString("x"); err != nil {
		return err
	}
	return file.Sync()
}
func (f crashFixture) Check(context.Context, value.Map, bool) error { return nil }
func (f crashFixture) Send(ctx context.Context, op value.Map) (any, error) {
	f.stop("intent")
	if err := f.effect("sent"); err != nil {
		return nil, err
	}
	f.stop("sent")
	return value.Map{"id": 1}, nil
}
func (f crashFixture) Observe(context.Context, value.Map) (any, error) {
	f.stop("response")
	if _, err := os.Stat(filepath.Join(f.root, "sent")); err != nil {
		return nil, errors.New("missing live receipt")
	}
	return value.Map{"id": 1}, nil
}

func (f crashFixture) runner(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
	f.stop("admitted")
	if c := tasks.Continued(ctx); c.Retry || c.Recover != "" {
		return nil, errors.New("unexpected retry")
	}
	if f.phase == "claim" || f.phase == "paid" || f.phase == "terminal" || f.phase == "completion" || f.phase == "completion-paid" {
		store, err := tasks.NewRepository(f.loc, fixtureRepo, in.Directory)
		if err != nil {
			return nil, err
		}
		cap, err := tasks.CaptureSpec(ctx, value.Map{"subject_kind": "repository", "repository": fixtureRepo, "task": value.Map{"id": "inspect", "instructions": "Inspect this input"}, "skill": value.Map{"identity": "example:review", "resources": value.Map{"resource": f.root + "/policy"}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true, "cacheable": true})
		if err != nil {
			return nil, err
		}
		if f.phase == "completion" || f.phase == "completion-paid" {
			cap.Checklist = tasks.CompletionChecklist()
		}
		result, err := store.Start(ctx, cap, tasks.StartOptions{Run: id, Cycle: "one"})
		if err != nil {
			return nil, err
		}
		if result["action"] == "invoke" {
			f.stop("claim")
			if err := f.effect("paid"); err != nil {
				return nil, err
			}
			f.stop("paid")
			_, err = store.Finish(ctx, cap, value.String(value.Obj(result["claim"])["id"]), []byte("native"), value.Map{"complete": true, "findings": []any{}}, "complete")
			if err != nil {
				return nil, err
			}
			f.stop("terminal")
			if cap.Checklist != nil {
				if _, err := store.BeginCompletion(ctx, cap); err != nil {
					return nil, err
				}
				f.stop("completion")
				if err := f.effect("check"); err != nil {
					return nil, err
				}
				f.stop("completion-paid")
			}
		} else if result["action"] != "reuse" {
			return nil, errors.New("unexpected admission")
		}
	} else {
		j, err := publication.New(f.loc, in.Directory)
		if err != nil {
			return nil, err
		}
		op, err := j.Prepare(ctx, "create-issue", fixtureRepo, value.Map{}, value.Map{"publication_authority": value.Map{"id": id}})
		if err != nil {
			return nil, err
		}
		f.stop("prepared")
		if op["status"] == "pending" && servicepolicy.BeforeEffect(ctx) == nil {
			return nil, errors.New("pending effect did not block new work")
		}
		if _, err = j.Execute(ctx, value.String(op["operation"]), f, false); err != nil {
			return nil, err
		}
		f.stop("verified")
	}
	return value.Map{"complete": true}, nil
}

func (f crashFixture) server(t *testing.T) *Server {
	t.Helper()
	q, err := scheduler.Open(t.Context(), f.loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Close() })
	return &Server{Locations: f.loc, Queue: q, Policy: servicepolicy.Source{Path: f.root + "/policy"}, Runner: f.runner}
}

func TestServiceCrashChild(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_QUEUE_KILL_ROOT")
	if root == "" {
		return
	}
	f := crashFixture{root, os.Getenv("DK_QUEUE_KILL_PHASE"), true, storage.Locations{Home: root + "/private"}}
	s := f.server(t)
	c, err := s.Queue.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.stop("claimed")
	if f.phase == "reserved" {
		if _, err := s.Queue.Reserve(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		f.stop("reserved")
	}
	state := s.run(t.Context(), c)
	if state == "succeeded" {
		f.stop("completed")
	}
	t.Fatal(state)
}

func TestDaemonDeath(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"claimed", "reserved", "admitted", "claim", "paid", "terminal", "completion", "completion-paid", "prepared", "intent", "sent", "response", "verified", "completed"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(t.Context(), 35*time.Second)
			defer stop()
			dir := root + "/repo"
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
				if _, err := tasks.Git(ctx, dir, args...); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(root+"/policy", []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer"}}}`), 0600); err != nil {
				t.Fatal(err)
			}
			f := crashFixture{root, phase, false, storage.Locations{Home: root + "/private"}}
			s := f.server(t)
			if err := s.Queue.Register(ctx, fixtureRepo, dir); err != nil {
				t.Fatal(err)
			}
			spec, _, _, err := s.resolve(ctx, submission{Repository: fixtureRepo, Key: "one", Workflow: plugin.Input{Skill: "dk-workflows:dk-code-simplify", Request: "inspect", Directory: dir}})
			if err != nil {
				t.Fatal(err)
			}
			job, err := s.Queue.Submit(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Queue.Close(); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServiceCrashChild$")
			cmd.Env = append(os.Environ(), "DK_QUEUE_KILL_ROOT="+root, "DK_QUEUE_KILL_PHASE="+phase)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var marker, at string
			_, readErr := fmt.Fscan(out, &marker, &at)
			killErr := cmd.Process.Kill()
			waitErr := cmd.Wait()
			if readErr != nil || marker != "ready" || at != phase || killErr != nil || waitErr == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatal(marker, at, readErr, killErr, waitErr)
			}
			s = f.server(t)
			if err := s.Queue.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			c, err := s.Queue.Claim(ctx)
			if err != nil || c.ID != job.ID || !c.Recovering {
				t.Fatal(c.Job, err)
			}
			before, _ := tasks.NewRepository(f.loc, fixtureRepo, dir)
			original, err := before.Read()
			if err != nil {
				t.Fatal(err)
			}
			state := s.run(ctx, c)
			want := "succeeded"
			if phase == "claim" || phase == "paid" || phase == "intent" || phase == "completion" || phase == "completion-paid" {
				want = "interrupted"
			}
			if state != want {
				t.Fatal(state, want)
			}
			if err := s.Queue.Finish(ctx, c, state); err != nil {
				t.Fatal(err)
			}
			final, err := s.Queue.Get(ctx, c.ID)
			if err != nil || final.Workflow != job.ID {
				t.Fatal(final, err)
			}
			for _, name := range []string{"paid", "sent", "check"} {
				data, _ := os.ReadFile(root + "/" + name)
				count := 0
				primary := phase == "paid" || phase == "terminal" || phase == "completion" || phase == "completion-paid"
				if name == "paid" && primary || name == "check" && phase == "completion-paid" || name == "sent" && !primary && phase != "claim" && phase != "intent" {
					count = 1
				}
				if len(data) != count {
					t.Fatal(name, len(data), count)
				}
			}
			after, err := before.Read()
			if err != nil || !value.Equal(original, after) {
				t.Fatal("task evidence or budget changed", err)
			}
		})
	}
}
