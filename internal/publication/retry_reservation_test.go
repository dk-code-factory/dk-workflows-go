package publication

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRetryReservations(t *testing.T) {
	t.Parallel()
	j := journal(t)
	head := strings.Repeat("a", 40)
	prepare := func(run, attempt, limit int) (value.Map, error) {
		return j.Prepare(t.Context(), "ci-rerun", "https://github.com/o/r/pull/1", value.Map{"head": head}, value.Map{"head": head, "run_id": run, "attempt": attempt, "automatic_limit": limit, "diagnosis": value.Map{"capture": "original"}})
	}
	op, err := prepare(10, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	for _, limit := range []int{2, 3} {
		again, err := prepare(10, 1, limit)
		if err != nil || again["operation"] != path || value.Int(value.Obj(value.Obj(again["request"])["approved"])["automatic_limit"]) != 2 {
			t.Fatal(again, err)
		}
	}
	if _, err := prepare(11, 1, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(10, 2, 3); err == nil {
		t.Fatal("exceeded shared head limit")
	}
	if _, err := prepare(10, 1, 0); err == nil {
		t.Fatal("zero ceiling ignored")
	}
	if _, err := prepare(10, 1, 3); err == nil {
		t.Fatal("raised existing ceiling")
	}
	pending, err := j.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	pending["status"] = "pending"
	pending["intent"] = value.Map{"operation_id": pending["operation_id"], "request_hash": pending["request_hash"]}
	if err := storage.Write(path, pending); err != nil {
		t.Fatal(err)
	}
	if op, err := prepare(10, 1, 2); err != nil || op["status"] != "pending" || op["operation"] != path {
		t.Fatal(op, err)
	}
	if _, err := prepare(11, 1, 2); err == nil {
		t.Fatal("ignored other pending attempt")
	}
}
