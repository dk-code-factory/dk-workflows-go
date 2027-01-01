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

func TestExplicitRetryReservations(t *testing.T) {
	t.Parallel()
	j := journal(t)
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	authorization := value.Map{"request_id": "instruction-9", "authorization": "Retry both failed workflows once", "source": "request 9"}
	prepare := func(run, attempt, limit int, user value.Map) (value.Map, error) {
		a := value.Map{"head": head, "run_id": run, "attempt": attempt, "automatic_limit": limit, "diagnosis": value.Map{"capture": "original"}}
		if user != nil {
			a["user_retry"] = user
		}
		return j.Prepare(t.Context(), "ci-rerun", pr, value.Map{"head": head}, a)
	}
	for _, user := range []value.Map{{}, value.Merge(authorization, value.Map{"source": " "}), value.Merge(authorization, value.Map{"extra": true})} {
		if _, err := prepare(10, 1, 1, user); err == nil {
			t.Fatal(user)
		}
	}
	first, err := prepare(10, 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := prepare(10, 1, 1, authorization)
	if err != nil || first["operation"] != upgraded["operation"] || len(value.List(upgraded["preparations"])) != 1 {
		t.Fatal(upgraded, err)
	}
	repeat, err := prepare(10, 1, 1, authorization)
	if err != nil || !value.Equal(repeat, upgraded) {
		t.Fatal(repeat, err)
	}
	if _, err = prepare(11, 1, 1, nil); err == nil {
		t.Fatal("automatic charge refunded")
	}
	if _, err = prepare(10, 2, 0, authorization); err == nil {
		t.Fatal("bound authorization moved to another attempt")
	}
	if _, err = prepare(10, 1, 0, value.Merge(authorization, value.Map{"source": "changed"})); err == nil {
		t.Fatal("authorization changed")
	}
	if _, err = prepare(10, 1, 1, nil); err == nil {
		t.Fatal("implicit reuse of user retry")
	}
	head = strings.Repeat("b", 40)
	if _, err = prepare(10, 1, 1, authorization); err == nil {
		t.Fatal("bound authorization moved to another head")
	}
	head = strings.Repeat("a", 40)
	sibling, err := prepare(11, 1, 0, authorization)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := j.Operations(pr)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, op := range []value.Map{upgraded, sibling} {
		if err = CheckRetryReservation(rows, op); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = prepare(12, 1, 3, nil); err == nil {
		t.Fatal("lower ceiling lost")
	}
	for _, row := range rows {
		delete(row, "preparations")
	}
	if CheckRetryReservation(rows, upgraded) == nil {
		t.Fatal("lost prior charge history")
	}
}

func TestUserRetryLeavesAutomaticCapacity(t *testing.T) {
	t.Parallel()
	j := journal(t)
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("b", 40)
	a := value.Map{"run_id": 10, "attempt": 1, "automatic_limit": 1, "head": head, "diagnosis": value.Map{"capture": "original"}}
	user := value.Map{"request_id": "one", "authorization": "Retry this failure once", "source": "user instruction"}
	if _, err := j.Prepare(t.Context(), "ci-rerun", pr, value.Map{"head": head}, value.Merge(a, value.Map{"user_retry": user})); err != nil {
		t.Fatal(err)
	}
	a["run_id"] = 11
	if _, err := j.Prepare(t.Context(), "ci-rerun", pr, value.Map{"head": head}, a); err != nil {
		t.Fatal(err)
	}
	a["run_id"] = 12
	if _, err := j.Prepare(t.Context(), "ci-rerun", pr, value.Map{"head": head}, a); err == nil {
		t.Fatal("automatic capacity exceeded")
	}
}
