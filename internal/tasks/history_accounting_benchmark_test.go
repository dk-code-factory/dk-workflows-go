package tasks

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type historyAccountingCase struct {
	depths         []int
	checkedHistory bool
	currentChecked bool
	active         bool
}

// historyAccountingFixture archives real accepted primaries through refresh
// admission. Entry count and archived acceptance count are independent controls.
func historyAccountingFixture(t testing.TB, test historyAccountingCase) (*Store, []Capture, value.Map) {
	t.Helper()
	ctx := context.Background()
	s, template, _ := testStore(t)
	if err := s.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	var captures []Capture
	for index, depth := range test.depths {
		spec := value.Clone(template).(value.Map)
		id := fmt.Sprintf("accounting-%d", index)
		value.Obj(spec["task"])["id"] = id
		var capture Capture
		for wave := 0; wave <= depth; wave++ {
			assignment := value.Map{"request": value.Map{"task": id, "inputs": value.Map{"revision": wave}}, "source_files": value.Map{}}
			original, err := value.Canonical(assignment)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := filepath.Join(s.Root, "inputs", value.Hash(original)+".json")
			if err := storage.Atomic(snapshot, original); err != nil {
				t.Fatal(err)
			}
			spec["inputs"] = value.Map{"assignment": snapshot}
			capture, err = CaptureSpec(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			capture.Checklist = CompletionChecklist()
			cycle := fmt.Sprintf("wave-%d", wave)
			if wave > 0 {
				if err := s.ValidateRefresh(capture, cycle); err != nil {
					t.Fatal(err)
				}
			}
			started, err := s.Start(ctx, capture, StartOptions{Run: "run", Cycle: cycle, Refresh: wave > 0})
			if err != nil || started["action"] != "invoke" {
				t.Fatal(started, err)
			}
			if test.active && wave == depth {
				if depth == 0 {
					t.Fatal("active control requires an archived primary")
				}
				break
			}
			checked := test.checkedHistory && wave < depth || test.currentChecked && wave == depth
			report := checklistReport(true)
			if checked {
				report = value.Map{"complete": true, "findings": []any{}}
			}
			original, err = value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Finish(ctx, capture, value.String(value.Obj(started["claim"])["id"]), original, report, "complete"); err != nil {
				t.Fatal(err)
			}
			if checked {
				state, err := s.BeginCompletion(ctx, capture)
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
				if accepted, err := s.FinishCompletion(ctx, capture, round, original, report, receipt); err != nil || !accepted {
					t.Fatal(accepted, err)
				}
			}
		}
		captures = append(captures, capture)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for index, c := range captures {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		accepted := 0
		for _, raw := range value.List(entry["attempts"]) {
			if value.Obj(raw)["acceptance"] != nil {
				accepted++
			}
		}
		if accepted != test.depths[index] {
			t.Fatal("fixture has wrong archived acceptance count", accepted, test.depths[index])
		}
		state, err := s.completion(entry)
		if err != nil || state["outcome"] != "complete" {
			t.Fatal(state, err)
		}
		used, err := s.completionUsage(entry, value.List(state["checks"]))
		expected := 0
		if test.checkedHistory {
			expected = test.depths[index]
		}
		if test.currentChecked {
			expected++
		}
		if err != nil || used != expected {
			t.Fatal("fixture has wrong unique submission count", used, expected, err)
		}
	}
	reopened := &Store{Root: s.Root, Subject: s.Subject}
	again, err := reopened.Read()
	if err != nil || !value.Equal(m, again) {
		t.Fatal("fixture did not reopen unchanged", err)
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("fixture reads changed retained bytes", err)
	}
	return s, captures, m
}

func historyAccountingCases() []struct {
	name string
	test historyAccountingCase
} {
	var cases []struct {
		name string
		test historyAccountingCase
	}
	add := func(name string, test historyAccountingCase) {
		cases = append(cases, struct {
			name string
			test historyAccountingCase
		}{name, test})
	}
	for _, entries := range []int{1, 10} {
		for depth := 0; depth <= 3; depth++ {
			depths := make([]int, entries)
			for index := range depths {
				depths[index] = depth
			}
			add(fmt.Sprintf("checked-history-%d/entries-%d", depth, entries), historyAccountingCase{depths: depths, checkedHistory: true})
		}
		depths := make([]int, entries)
		add(fmt.Sprintf("current-checked/entries-%d", entries), historyAccountingCase{depths: append([]int(nil), depths...), currentChecked: true})
		for index := range depths {
			depths[index] = 3
		}
		add(fmt.Sprintf("primary-history-3/entries-%d", entries), historyAccountingCase{depths: append([]int(nil), depths...)})
		for index := range depths {
			depths[index] = 1
		}
		add(fmt.Sprintf("active-overlap/entries-%d", entries), historyAccountingCase{depths: depths, checkedHistory: true, active: true})
	}
	add("mixed/entries-10", historyAccountingCase{depths: []int{0, 0, 0, 0, 1, 1, 2, 2, 3, 3}, checkedHistory: true})
	return cases
}

func BenchmarkReadHistoryAccounting(b *testing.B) {
	for _, test := range historyAccountingCases() {
		b.Run(test.name, func(b *testing.B) {
			s, _, _ := historyAccountingFixture(b, test.test)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := s.Read(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
