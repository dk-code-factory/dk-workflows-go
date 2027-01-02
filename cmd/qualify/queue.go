package main

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type queueExport struct {
	Digest string          `json:"digest"`
	Jobs   []scheduler.Job `json:"jobs"`
}

// Reconcile one dedicated service queue. The operator still decides eligibility
// and supplies independently reviewed proof for each disposition.
func compareQueue(a audit, export queueExport) ([]string, error) {
	if export.Jobs == nil || export.Digest != value.MustDigest(export.Jobs) {
		return nil, errors.New("missing or changed service queue export")
	}
	issues := []string{}
	seen := map[string]bool{}
	wanted := map[string]map[string]task{}
	for _, c := range clients.Catalog() {
		repo := c.Repository()
		wanted[repo] = map[string]task{}
		for _, t := range a.Clients[repo].Tasks {
			wanted[repo][t.ID] = t
		}
	}
	var seq int64
	for _, job := range export.Jobs {
		seq++
		if job.Sequence != seq || job.ID == "" || seen[job.ID] || job.Repository == "" || job.Created <= 0 || job.Updated < job.Created {
			return nil, fmt.Errorf("invalid, duplicate or missing queue row at sequence %d", seq)
		}
		seen[job.ID] = true
		at := time.UnixMilli(job.Created)
		tasks, ok := wanted[job.Repository]
		if !ok || at.Before(a.Start) || !at.Before(a.End) {
			continue
		}
		t, ok := tasks[job.ID]
		if !ok {
			issues = append(issues, job.Repository+" unreported job "+job.ID)
			continue
		}
		delete(tasks, job.ID)
		if !t.At.Equal(at) {
			issues = append(issues, job.ID+" admission time differs from queue")
		}
		expected := job.State
		switch job.State {
		case "succeeded", "failed", "blocked":
		case "canceled":
			expected = "failed"
		case "interrupted":
			expected = "blocked"
		case "running", "queued":
			issues = append(issues, job.ID+" still active")
			continue
		default:
			return nil, fmt.Errorf("unknown job state at sequence %d", seq)
		}
		if t.Result != "ineligible" && t.Result != expected {
			issues = append(issues, job.ID+" result differs from queue")
		}
		if t.Result == "succeeded" && time.UnixMilli(job.Updated).After(a.End) {
			issues = append(issues, job.ID+" success after qualification interval")
		}
	}
	for repo, tasks := range wanted {
		for id := range tasks {
			issues = append(issues, repo+" task missing from queue "+id)
		}
	}
	slices.Sort(issues)
	return issues, nil
}
