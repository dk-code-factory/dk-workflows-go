package tasks

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"strings"
	"testing"
)

func TestReuseOnlyDoesNotReserveMissingOrActiveWork(t *testing.T) {
	t.Parallel()
	s, _, capture := testStore(t)
	ctx := context.Background()
	if _, err := s.Start(ctx, capture, StartOptions{Run: "original", Cycle: "original", ReuseOnly: true}); !errors.Is(err, ErrReuseRequired) {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Manifest()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reuse miss created a manifest/attempt", err)
	}
	started, err := s.Start(ctx, capture, StartOptions{Run: "original", Cycle: "original"})
	if err != nil || started["action"] != "invoke" {
		t.Fatal(started, err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(ctx, capture, StartOptions{Run: "original", Cycle: "original", ReuseOnly: true, Recover: "foreign", Retry: true}); !errors.Is(err, ErrReuseRequired) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("reuse miss mutated claim/allowances", err)
	}
}

func TestReuseOnlyPreservesOriginalAdmissionValidators(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"legacy-checklist", "scheduled-assignment"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s, _, capture := testStore(t)
			ctx := context.Background()
			started, err := s.Start(ctx, capture, StartOptions{Run: "original", Cycle: "original"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Finish(ctx, capture, value.String(value.Obj(started["claim"])["id"]), []byte("original"), value.Map{"complete": true, "findings": []any{}}, "complete"); err != nil {
				t.Fatal(err)
			}
			if out, err := s.Start(ctx, capture, StartOptions{ReuseOnly: true}); err != nil || out["action"] != "reuse" {
				t.Fatal(out, err)
			}
			options := StartOptions{ReuseOnly: true, Run: "original", Cycle: "original"}
			if err = s.transaction(ctx, func(m value.Map) error {
				entry := value.Obj(value.Obj(m["entries"])[capture.Key])
				if kind == "legacy-checklist" {
					entry["checklist"] = value.Map{"fingerprint": capture.Fingerprint, "result": value.Obj(entry["result"])["hash"], "outcome": "complete"}
				} else {
					entry["go_reviewer_phase"] = value.Map{"run": "different", "identity": "different"}
					options.OnceIdentity = "original-assignment"
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(s.Manifest())
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Start(ctx, capture, options)
			expected := "retained checklist"
			if kind == "scheduled-assignment" {
				expected = "assignment changed"
			}
			if err == nil || !strings.Contains(err.Error(), expected) {
				t.Fatal("reuse-only bypassed original admission", kind, err)
			}
			after, err := os.ReadFile(s.Manifest())
			if err != nil || string(before) != string(after) {
				t.Fatal("denial changed original state", err)
			}
		})
	}
}
