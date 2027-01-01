package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"time"
)

// Metrics holds only bounded controller counters. Snapshots replace prior
// observations of the same job, including after daemon recovery.
type Metrics map[string]float64
type Report struct {
	Repositories map[string]Metrics `json:"repositories"`
	Total        Metrics            `json:"total"`
}

var metricName = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)

func (m Metrics) valid() bool {
	for k, v := range m {
		if !metricName.MatchString(k) || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
func (s *Store) Observe(ctx context.Context, c Claim, m Metrics) error {
	if !m.valid() {
		return errors.New("invalid service metrics")
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return owned(s.db.ExecContext(ctx, "UPDATE jobs SET sample=? WHERE id=? AND claim=?", data, c.ID, c.token))
}

func (s *Store) Report(ctx context.Context) (Report, error) {
	r := Report{Repositories: map[string]Metrics{}, Total: Metrics{}}
	rows, err := s.db.QueryContext(ctx, `SELECT repo,state,created,updated,started,recovering,sample FROM jobs ORDER BY seq`)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	samples := map[string]map[string][]float64{}
	add := func(repo, key string, v float64) {
		for _, scope := range []string{repo, ""} {
			if samples[scope] == nil {
				samples[scope] = map[string][]float64{}
			}
			samples[scope][key] = append(samples[scope][key], v)
		}
	}
	now := s.now().UnixMilli()
	for rows.Next() {
		var repo, state string
		var created, updated int64
		var started sql.NullInt64
		var recovering bool
		var data []byte
		if err = rows.Scan(&repo, &state, &created, &updated, &started, &recovering, &data); err != nil {
			return r, err
		}
		m := r.Repositories[repo]
		if m == nil {
			m = Metrics{}
			r.Repositories[repo] = m
		}
		m["jobs"]++
		m["jobs_"+state]++
		if state == "queued" || state == "running" {
			if now-updated >= int64(time.Hour/time.Millisecond) {
				m["long_wait_or_run"]++
			}
		} else if state != "interrupted" {
			m["completed"]++
			if started.Valid {
				m["duration_seconds_sum"] += float64(max(0, updated-started.Int64)) / 1000
				m["duration_count"]++
				add(repo, "duration_seconds", float64(max(0, updated-started.Int64))/1000)
			}
		}
		if state == "interrupted" || recovering && (state == "queued" || state == "running") {
			m["recovery_backlog"]++
		}
		if state == "blocked" || state == "interrupted" {
			m["needs_intervention"]++
		}
		if len(data) == 0 {
			m["jobs_without_sample"]++
			continue
		}
		var sample Metrics
		if json.Unmarshal(data, &sample) != nil || !sample.valid() {
			return r, errors.New("damaged metric observation")
		}
		for _, kind := range []string{"reported", "estimated", "charged"} {
			key := kind + "_usd"
			if v, ok := sample[key]; ok && sample[kind+"_receipts"] > 0 {
				add(repo, key, v)
			}
		}
		for k, v := range sample {
			m[k] += v
		}
	}
	if err = rows.Err(); err != nil {
		return r, err
	}
	calls, err := s.db.QueryContext(ctx, `SELECT repo,provider,outcome,count(*) FROM provider_calls WHERE day=? GROUP BY repo,provider,outcome`, s.now().UTC().Format(time.DateOnly))
	if err != nil {
		return r, err
	}
	defer calls.Close()
	for calls.Next() {
		var repo, provider, outcome string
		var count int
		if err = calls.Scan(&repo, &provider, &outcome, &count); err != nil {
			return r, err
		}
		key := provider + "_today_" + outcome
		if !metricName.MatchString(key) {
			return r, errors.New("invalid provider observation")
		}
		if r.Repositories[repo] == nil {
			r.Repositories[repo] = Metrics{}
		}
		r.Repositories[repo][key] = float64(count)
	}
	if err = calls.Err(); err != nil {
		return r, err
	}
	for _, m := range r.Repositories {
		for k, v := range m {
			r.Total[k] += v
		}
		m.ratios()
	}
	r.Total.ratios()
	// Nearest-rank percentiles are computed from individual job samples.
	// Never sum percentiles or treat absent provider costs as zero dollars.
	for scope, series := range samples {
		m := r.Repositories[scope]
		if scope == "" {
			m = r.Total
		}
		for key, values := range series {
			slices.Sort(values)
			m[key+"_samples"] = float64(len(values))
			for suffix, n := range map[string]int{"_p50": 50, "_p90": 90, "_p95": 95, "_p99": 99} {
				m[key+suffix] = values[(len(values)*n-1)/100]
			}
		}
	}
	return r, nil
}
func (m Metrics) ratios() {
	if m["jobs"] > 0 {
		m["completion_fraction"] = m["completed"] / m["jobs"]
	}
	if m["completed"] > 0 {
		m["success_fraction"] = m["jobs_succeeded"] / m["completed"]
	}
}
