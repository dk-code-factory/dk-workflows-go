package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func addSpending(m scheduler.Metrics, v value.Map, owner bool) {
	for _, key := range []string{"attempts", "sdk_receipts", "unverified", "findings"} {
		m[key] += float64(value.Int(v[key]))
	}
	if owner {
		for _, key := range []string{"ci_repairs", "ci_reruns", "retries"} {
			m[key] += float64(value.Int(value.Obj(v["consumed"])[key]))
		}
		m["review_cycles"] += float64(value.Int(value.Obj(v["review_budget"])["used"]))
	}
	for provider, row := range value.Obj(v["providers"]) {
		for key, n := range value.Obj(row) {
			m[provider+"_"+key] += float64(value.Int(n))
		}
	}
	for field, label := range map[string]string{"chargedUsd": "charged", "estimatedUsd": "estimated", "reportedUsd": "reported"} {
		cost := value.Obj(value.Obj(v["cost"])[field])
		if amount, err := strconv.ParseFloat(value.String(cost["observed_usd"]), 64); err == nil {
			m[label+"_usd"] += amount
		}
		m[label+"_receipts"] += float64(value.Int(cost["receipts"]))
	}
}

func (s *Server) observe(ctx context.Context, c scheduler.Claim, id string, in plugin.Input, linked, reason string) {
	m := scheduler.Metrics{}
	if reason != "" {
		m["stop_"+reason] = 1
	}
	if c.Recovering {
		m["recovered_claims"] = 1
	}
	if id != "" {
		subjects := []string{in.PR}
		if linked != "" && linked != in.PR {
			subjects = append(subjects, linked)
		}
		for n, pr := range subjects {
			store, err := tasks.NewImplementationStore(s.Locations, c.Repository, pr, in.Directory)
			if err == nil {
				if spending, err := store.Spending(ctx, id); err == nil {
					addSpending(m, spending, n == 0)
					continue
				}
			}
			m["usage_unavailable"]++
		}
		if p, err := outstanding(s.Locations, c.Repository, id, in, linked); err == nil {
			m["pending_publications"] = float64(len(p.operations))
			m["publication_failures"] = float64(p.failures)
		} else {
			m["journal_unavailable"]++
		}
	}
	if err := s.Queue.Observe(ctx, c, m); err != nil && s.Log != nil {
		s.Log.Warn("observation unavailable", "job", c.ID, "repository", c.Repository)
	}
}

// The HTTP route is multiplexed on the existing private Unix socket. It
// exposes aggregates only and never dispatches a JSON workflow operation.
func (s *Server) metrics(ctx context.Context, r *bufio.Reader, w io.Writer) {
	req, err := http.ReadRequest(r)
	if err != nil || req.Method != "GET" || req.RequestURI != "/metrics" || req.ContentLength != 0 {
		fmt.Fprint(w, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
		return
	}
	report, err := s.Queue.Report(ctx)
	if err != nil {
		fmt.Fprint(w, "HTTP/1.1 503 Service Unavailable\r\nConnection: close\r\n\r\n")
		return
	}
	var out strings.Builder
	out.WriteString("dk_workflows_up 1\n")
	for _, repo := range slices.Sorted(maps.Keys(report.Repositories)) {
		m := report.Repositories[repo]
		for _, key := range slices.Sorted(maps.Keys(m)) {
			fmt.Fprintf(&out, "dk_workflows_%s{repository=%q} %g\n", key, repo, m[key])
		}
	}
	fmt.Fprintf(w, "HTTP/1.1 200 OK\r\nContent-Type: text/plain; version=0.0.4; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", out.Len(), out.String())
}

func (s *Server) record(c scheduler.Claim, id string, in plugin.Input, linked, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.observe(ctx, c, id, in, linked, reason)
}
