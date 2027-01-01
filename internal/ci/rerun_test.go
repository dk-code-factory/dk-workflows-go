package ci

import (
	"context"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type observedRerun struct{}

func (observedRerun) Check(context.Context, value.Map, bool) error { return nil }
func (observedRerun) Send(context.Context, value.Map) (any, error) { return value.Map{}, nil }
func (observedRerun) Observe(context.Context, value.Map) (any, error) {
	return value.Map{"head": "head", "run_id": 11, "attempt": 2}, nil
}

func TestObservationRerunWindow(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	const pr = "https://github.com/o/r/pull/1"
	j, err := publication.New(loc, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	opts := Options{Journal: j, Timeout: time.Minute, Clock: func() time.Time { return now }}
	open := func() *Observation {
		o, err := Open(loc, "", pr, "head", opts)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := open()
	if _, err := o.Update(roundResult("head", "failure", 1, "fail", "pass"), nil); err != nil {
		t.Fatal(err)
	}
	o.Close()
	m, err := j.Prepare(t.Context(), "ci-rerun", pr, value.Map{}, value.Map{"head": "head", "run_id": 11, "attempt": 1})
	if err != nil {
		t.Fatal(err)
	}
	opts.Rerun = value.String(m["operation"])
	if _, err = Open(loc, "", pr, "head", opts); err == nil {
		t.Fatal("unverified receipt accepted")
	}
	if _, err = j.Execute(t.Context(), opts.Rerun, observedRerun{}, false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	o = open()
	if _, err = o.Update(roundResult("head", "success", 1, "pass", "pass"), nil); err == nil {
		t.Fatal("old attempt accepted")
	}
	if _, err = o.Update(roundResult("head", "success", 2, "pass"), nil); err != nil || o.RepairAllowed() {
		t.Fatal("dropped sibling obligation", err)
	}
	o.Close()
	now = now.Add(time.Hour)
	o = open()
	defer o.Close()
	if deadline, _ := number(o.Current["deadline"]); deadline != 4660 {
		t.Fatal("reused receipt reset deadline", deadline)
	}
}
