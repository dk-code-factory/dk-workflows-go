package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSpendingOriginalReceipts(t *testing.T) {
	t.Parallel()
	s, c := pendingCompletion(t)
	var path string
	for i := range 2 {
		state, err := s.BeginCompletion(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		round := value.String(state["round"])
		report := checklistReport(i == 1)
		report["secret"] = "private report note"
		report["chargedUsd"] = 100000
		raw, _ := value.Canonical(report)
		receipt := completionNativeFixture(t, s, c, round, raw)
		value.Obj(receipt["cost"])["models"] = []any{value.Map{"input": 42, "cacheRead": 8, "output": 10}}
		value.Obj(receipt["cost"])["estimatedUsd"] = []float64{0.1, 0.2}[i]
		path = filepath.Join(filepath.Dir(s.Root), "native-results", value.String(receipt["taskId"])+".json")
		if err = storage.Write(path, value.Map{"assignment": CompletionAssignment(c.Key, round), "result": receipt}); err != nil {
			t.Fatal(err)
		}
		if _, err = s.FinishCompletion(t.Context(), c, round, raw, report, receipt); err != nil {
			t.Fatal(err)
		}
	}
	result, err := s.Spending(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	provider := value.Obj(value.Obj(result["providers"])["codex"])
	if provider["input_tokens"] != 84 || provider["output_tokens"] != 20 || provider["cache_read_tokens"] != 16 {
		t.Fatal(provider)
	}
	cost := value.Obj(result["cost"])
	estimate := value.Obj(cost["estimatedUsd"])
	if result["sdk_receipts"] != 2 || result["unverified"] != 1 || estimate["observed_usd"] != "0.300000000000" || estimate["complete"] != false || value.Obj(cost["chargedUsd"])["observed_usd"] != nil || strings.Contains(fmt.Sprint(result), "private report") {
		t.Fatal(result)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Spending(t.Context(), "run"); err == nil {
		t.Fatal("missing receipt accepted")
	}
}
