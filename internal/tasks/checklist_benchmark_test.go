package tasks

import (
	"context"
	"fmt"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// completionHistory builds actual accepted store entries outside the timed loop.
// Checked entries retain the native completion artifact and authority used by
// production validation; primary entries satisfy the checklist themselves.
func completionHistory(t testing.TB, count int, checked bool) (*Store, string, value.Map) {
	t.Helper()
	s, spec, _ := testStore(t)
	var key string
	for index := 0; index < count; index++ {
		value.Obj(spec["task"])["id"] = fmt.Sprintf("completion-history-%d", index)
		capture, err := CaptureSpec(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		capture.Checklist = CompletionChecklist()
		started, err := s.Start(context.Background(), capture, StartOptions{Run: "run", Cycle: "cycle"})
		if err != nil {
			t.Fatal(err)
		}
		report := checklistReport(true)
		if checked {
			report = value.Map{"complete": true, "findings": []any{}}
		}
		original, err := value.Canonical(report)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Finish(context.Background(), capture, value.String(value.Obj(started["claim"])["id"]), original, report, "complete"); err != nil {
			t.Fatal(err)
		}
		if checked {
			state, err := s.BeginCompletion(context.Background(), capture)
			if err != nil {
				t.Fatal(err)
			}
			report = checklistReport(true)
			original, err = value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			round := value.String(state["round"])
			receipt := completionNativeFixture(t, s, capture, round, original)
			if accepted, err := s.FinishCompletion(context.Background(), capture, round, original, report, receipt); err != nil || !accepted {
				t.Fatal(accepted, err)
			}
		}
		key = capture.Key
	}
	manifest, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	if state, err := s.completion(entry); err != nil || state["outcome"] != "complete" {
		t.Fatal(state, err)
	}
	return s, key, entry
}

func BenchmarkCompletionSnapshots(b *testing.B) {
	for _, checked := range []bool{false, true} {
		name := "primary"
		if checked {
			name = "checked"
		}
		b.Run(name, func(b *testing.B) {
			b.Run("entry", func(b *testing.B) {
				s, _, entry := completionHistory(b, 1, checked)
				b.ReportAllocs()
				for b.Loop() {
					if state, err := s.completion(entry); err != nil || state["outcome"] != "complete" {
						b.Fatal(state, err)
					}
				}
			})
			for _, count := range []int{1, 10, 50} {
				b.Run(fmt.Sprintf("history-%d", count), func(b *testing.B) {
					s, key, _ := completionHistory(b, count, checked)
					b.ReportAllocs()
					for b.Loop() {
						if state, err := s.Completion(key); err != nil || state["outcome"] != "complete" {
							b.Fatal(state, err)
						}
					}
				})
			}
		})
	}
}
