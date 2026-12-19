package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentBudgetSharesConsumedCyclesAcrossPRAndRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pr, spec, _ := testStore(t)
	subject, err := RepositoryIdentity("github.com/owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	owner := &Store{filepath.Join(filepath.Dir(pr.Root), value.MustDigest(subject)), subject}
	id := "0123456789abcdef0123456789abcdef"
	start := func(store *Store, cycle int) error {
		copy := value.Clone(spec).(value.Map)
		copy["pr"] = value.String(store.Subject["pr"])
		copy["subject_kind"] = store.Subject["subject_kind"]
		value.Obj(copy["task"])["id"] = fmt.Sprintf("cycle-%d", cycle)
		c, err := CaptureSpec(ctx, copy)
		if err != nil {
			return err
		}
		_, err = store.Start(ctx, c, StartOptions{Run: id, Cycle: fmt.Sprint(cycle)})
		return err
	}
	for i := 1; i <= 2; i++ {
		if err = start(owner, i); err != nil {
			t.Fatal(err)
		}
	}
	if err = pr.BindDevelopment(ctx, id, "github.com/owner/repo"); err != nil {
		t.Fatal(err)
	}
	for i := 3; i <= 5; i++ {
		if err = start(pr, i); err != nil {
			t.Fatal(err)
		}
	}
	pr = &Store{pr.Root, pr.Subject}
	if err = start(pr, 6); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatal("post-draft subject reset the original five-cycle allowance", err)
	}
	m, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	budget, err := ReviewBudget(value.Obj(value.Obj(m["runs"])[id]))
	if err != nil || budget["used"] != 5 {
		t.Fatal(budget, err)
	}
}

func developmentBudgetFixture(t *testing.T) (*Store, *Store, value.Map, string) {
	t.Helper()
	pr, spec, _ := testStore(t)
	owner, err := pr.originalDevelopmentStore("github.com/owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef"
	if err = pr.BindDevelopment(context.Background(), id, "github.com/owner/repo"); err != nil {
		t.Fatal(err)
	}
	return pr, owner, spec, id
}

func developmentBudgetCapture(t *testing.T, spec value.Map, name string) Capture {
	t.Helper()
	copy := value.Clone(spec).(value.Map)
	value.Obj(copy["task"])["id"] = name
	c, err := CaptureSpec(context.Background(), copy)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDevelopmentBudgetRetainsStrictLimitsAndExplicitAllowance(t *testing.T) {
	t.Parallel()
	pr, owner, spec, id := developmentBudgetFixture(t)
	ctx := context.Background()
	for i := 1; i <= 2; i++ {
		c := developmentBudgetCapture(t, spec, fmt.Sprint(i))
		if _, err := pr.Start(ctx, c, StartOptions{Run: id, Cycle: fmt.Sprint(i), Limits: value.Map{"review_cycles": 2}}); err != nil {
			t.Fatal(err)
		}
	}
	c := developmentBudgetCapture(t, spec, "third")
	if _, err := pr.Start(ctx, c, StartOptions{Run: id, Cycle: "3"}); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatal(err)
	}
	if err := owner.transaction(ctx, func(m value.Map) error {
		state := value.Obj(value.Obj(m["runs"])[id])
		state["review_allowances"] = []any{value.Map{"request_id": "original-human-answer", "authorization": "Continue one more original cycle", "source": "original-answer:1", "cycles": 1, "previous_limit": 2, "cycle_limit": 3}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pr = &Store{pr.Root, pr.Subject}
	if _, err := pr.Start(ctx, c, StartOptions{Run: id, Cycle: "3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pr.Start(ctx, developmentBudgetCapture(t, spec, "fourth"), StartOptions{Run: id, Cycle: "4"}); err == nil {
		t.Fatal("lost restrictive original allowance history")
	}
	m, err := pr.Read()
	if err != nil || len(value.Obj(m["runs"])) != 0 {
		t.Fatal("PR created independent counters", m, err)
	}
}

func TestDevelopmentBudgetMissingOrChangedBindingsFailClosed(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing-binding", "changed-binding", "missing-owner", "missing-link", "changed-run"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			pr, owner, spec, id := developmentBudgetFixture(t)
			m, err := pr.Read()
			if err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "missing-binding":
				delete(m, "go_development_budget")
			case "changed-binding":
				value.Obj(m["go_development_budget"])["request"] = "ffffffffffffffffffffffffffffffff"
			case "missing-owner":
				if err = os.Remove(owner.Manifest()); err != nil {
					t.Fatal(err)
				}
			case "missing-link":
				if err = owner.transaction(context.Background(), func(m value.Map) error {
					delete(m, "go_development_budget_links")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			case "changed-run":
				id = "ffffffffffffffffffffffffffffffff"
			}
			if err = storage.Write(pr.Manifest(), m); err != nil {
				t.Fatal(err)
			}
			if _, err = (&Store{pr.Root, pr.Subject}).Start(context.Background(), developmentBudgetCapture(t, spec, "blocked"), StartOptions{Run: id, Cycle: "1"}); err == nil {
				t.Fatal("damaged budget authority admitted native work")
			}
		})
	}
}

func decodeDevelopmentBudgetGapCapture(raw []byte) (Capture, error) {
	var c Capture
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&c)
	return c, err
}

func TestDevelopmentBudgetGapCapturePreservesImmutableNumbers(t *testing.T) {
	t.Parallel()
	_, _, spec, _ := developmentBudgetFixture(t)
	value.Obj(spec["options"])["exact_integer"] = json.Number("9007199254740993")
	c := developmentBudgetCapture(t, spec, "exact-capture")
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeDevelopmentBudgetGapCapture(raw)
	if err != nil || decoded.Fingerprint != c.Fingerprint || value.MustDigest(decoded.Components) != c.Fingerprint {
		t.Fatal("child decoding changed original immutable capture", err, c.Fingerprint, value.MustDigest(decoded.Components))
	}
}

func TestDevelopmentBudgetGapChild(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DK_DEVELOPMENT_BUDGET_GAP")
	if path == "" {
		return
	}
	m, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m["capture"])
	if err != nil {
		t.Fatal(err)
	}
	c, err := decodeDevelopmentBudgetGapCapture(raw)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{value.String(m["root"]), value.Obj(m["subject"])}
	_, err = store.Start(context.Background(), c, StartOptions{Run: value.String(m["run"]), Cycle: "1"})
	t.Fatal("gap child unexpectedly returned", err)
}

func TestDevelopmentBudgetReservationSurvivesKilledClaimWriter(t *testing.T) {
	t.Parallel()
	pr, owner, spec, id := developmentBudgetFixture(t)
	c := developmentBudgetCapture(t, spec, "interrupted")
	fifo := filepath.Join(pr.Root, "inputs", "capture-"+c.Fingerprint+".json")
	if err := os.MkdirAll(filepath.Dir(fifo), 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(t.TempDir(), "child.json")
	if err := storage.Write(request, value.Map{"root": pr.Root, "subject": pr.Subject, "capture": c, "run": id}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDevelopmentBudgetGapChild$", "-test.timeout=9s")
	child.Env = append(os.Environ(), "DK_DEVELOPMENT_BUDGET_GAP="+request)
	var diagnostic bytes.Buffer
	child.Stdout, child.Stderr = &diagnostic, &diagnostic
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	joined := false
	defer func() {
		if !joined {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for {
		m, err := owner.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(value.Obj(m["go_development_reservations"])) == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("original reservation not reached", ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitErr := child.Wait()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		t.Fatal("claim writer has no native exit status", waitErr)
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatal("claim writer was not killed by SIGKILL", status, waitErr, diagnostic.String())
	}
	joined = true
	m, err := pr.Read()
	if err != nil || len(value.Obj(m["entries"])) != 0 {
		t.Fatal("PR claim unexpectedly committed", m, err)
	}
	if err = os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	reopened := &Store{pr.Root, pr.Subject}
	changed := c
	changed.Fingerprint = strings.Repeat("f", 64)
	if _, err = reopened.Start(ctx, changed, StartOptions{Run: id, Cycle: "2"}); err == nil || !strings.Contains(err.Error(), "reservation changed") {
		t.Fatal("different work reused interrupted allowance", err)
	}
	started, err := reopened.Start(ctx, c, StartOptions{Run: id, Cycle: "1"})
	if err != nil || started["action"] != "invoke" {
		t.Fatal(started, err, diagnostic.String())
	}
	m, err = owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	budget, err := ReviewBudget(value.Obj(value.Obj(m["runs"])[id]))
	if err != nil || value.Int(budget["used"]) != 1 || len(value.Obj(m["go_development_reservations"])) != 1 {
		t.Fatal("interrupted reservation charged twice", budget, err)
	}
	claim := value.String(value.Obj(started["claim"])["id"])
	if _, err = reopened.Finish(ctx, c, claim, []byte("failed"), value.Map{"complete": false}, "failed"); err != nil {
		t.Fatal(err)
	}
	options := StartOptions{Run: id, Cycle: "1", Retry: true}
	if err = reopened.CheckContinuation(c.Key, options); err != nil {
		t.Fatal(err)
	}
	started, err = reopened.Start(ctx, c, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Finish(ctx, c, value.String(value.Obj(started["claim"])["id"]), []byte("failed again"), value.Map{"complete": false}, "failed"); err != nil {
		t.Fatal(err)
	}
	if err = reopened.CheckContinuation(c.Key, options); err == nil || !strings.Contains(err.Error(), "retries allowance exhausted") {
		t.Fatal("retry escaped original allowance", err)
	}
}

func TestDevelopmentBudgetCIReservationsUseOriginalCounters(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"repair", "rerun"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			pr, owner, spec, id := developmentBudgetFixture(t)
			ctx := context.Background()
			options := StartOptions{Run: id, Cycle: "1", Limits: value.Map{"ci_repairs_per_cycle": 1, "ci_reruns_per_head": 1}}
			if _, err := pr.Start(ctx, developmentBudgetCapture(t, spec, "original"), options); err != nil {
				t.Fatal(err)
			}
			options.CIRepair, options.CIRerun, options.Head = kind == "repair", kind == "rerun", strings.Repeat("a", 40)
			if _, err := pr.Start(ctx, developmentBudgetCapture(t, spec, "first-"+kind), options); err != nil {
				t.Fatal(err)
			}
			pr = &Store{pr.Root, pr.Subject}
			if _, err := pr.Start(ctx, developmentBudgetCapture(t, spec, "second-"+kind), options); err == nil || !strings.Contains(err.Error(), "allowance exhausted") {
				t.Fatal("new task escaped original CI allowance", err)
			}
			m, err := owner.Read()
			if err != nil {
				t.Fatal(err)
			}
			if len(value.Obj(m["go_development_reservations"])) != 2 {
				t.Fatal("rejected CI work reserved again", m)
			}
		})
	}
}
