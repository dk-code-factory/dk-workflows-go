package main

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/service"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestQualificationQueueExport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/evidence", 0700); err != nil {
		t.Fatal(err)
	}
	_, a := syntheticWithProofs(t, dir)
	write := func(name string, v any) {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(dir+name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("/audit", a)
	jobs := []scheduler.Job{}
	for _, c := range clients.Catalog() {
		for _, task := range a.Clients[c.Repository()].Tasks {
			jobs = append(jobs, scheduler.Job{Sequence: int64(len(jobs) + 1), ID: task.ID, Repository: c.Repository(), Created: task.At.UnixMilli(), Updated: task.At.UnixMilli(), State: "succeeded"})
		}
	}
	run := func(want bool) {
		t.Helper()
		write("/queue", queueExport{Jobs: jobs, Digest: value.MustDigest(jobs)})
		report, err := inspectTrial(dir+"/audit", dir+"/queue")
		if err != nil || report["queue_checked"] != true || report["thresholds_met"] != want {
			t.Fatal(err, report["blockers"])
		}
	}
	run(true)
	first := &jobs[0]
	original := *first
	for _, state := range []string{"failed", "blocked", "interrupted", "canceled", "running", "queued"} {
		first.State = state
		run(false)
	}
	*first = original
	first.Updated = a.End.Add(time.Second).UnixMilli()
	run(false)
	*first = original
	first.Created--
	run(false)
	*first = original
	first.Repository = clients.Catalog()[1].Repository()
	run(false)
	*first = original
	extra := original
	extra.ID = "omitted"
	extra.Sequence = 71
	extra.State = "failed"
	jobs = append(jobs, extra)
	run(false)
	jobs[70].Created = a.End.UnixMilli()
	jobs[70].Updated = a.End.UnixMilli()
	run(true)
	if _, err := inspectTrial("", dir+"/queue"); err == nil {
		t.Fatal("queue without audit")
	}
}

func TestQueueSnapshotContinuity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := scheduler.Open(ctx, storage.Locations{Home: t.TempDir()}, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	repo := clients.Catalog()[0].Repository()
	a := audit{Start: time.Now().Add(-time.Hour), End: time.Now().Add(time.Hour), Clients: map[string]trial{}}
	tr := trial{}
	for i := 0; i < 101; i++ {
		job, err := s.Submit(ctx, scheduler.Spec{Repository: repo, Key: fmt.Sprintf("item-%d", i), Policy: value.Hash([]byte("policy")), Input: value.Map{"private": "not exported"}})
		if err != nil {
			t.Fatal(err)
		}
		claim, err := s.Claim(ctx)
		if err != nil || claim.ID != job.ID {
			t.Fatal(claim.ID, err)
		}
		if err = s.Finish(ctx, claim, "blocked"); err != nil {
			t.Fatal(err)
		}
		tr.Tasks = append(tr.Tasks, task{ID: job.ID, At: time.UnixMilli(job.Created), Result: "blocked"})
	}
	a.Clients[repo] = tr
	server := service.Server{Queue: s}
	result, err := server.Handle(ctx, "queue", value.Map{"all": true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var export queueExport
	if err = json.Unmarshal(raw, &export); err != nil {
		t.Fatal(err)
	}
	if gaps, err := compareQueue(a, export); err != nil || len(gaps) != 0 || len(export.Jobs) != 101 {
		t.Fatal(err, gaps)
	}
	if _, err = server.Handle(ctx, "queue", value.Map{"all": true, "after": 100}); err == nil {
		t.Fatal("export with cursor accepted")
	}
	export.Jobs = export.Jobs[1:]
	if _, err = compareQueue(a, export); err == nil {
		t.Fatal("changed digest accepted")
	}
	export.Digest = value.MustDigest(export.Jobs)
	if _, err = compareQueue(a, export); err == nil {
		t.Fatal("sequence gap accepted")
	}
}
