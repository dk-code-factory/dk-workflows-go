package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
)

type RateLimit struct{ Until time.Time }

func (e *RateLimit) Error() string { return "GitHub App access denied or rate limited" }

func rateLimit(now time.Time, h http.Header) error {
	until := now.Add(time.Minute)
	if delay, err := strconv.ParseInt(h.Get("Retry-After"), 10, 32); err == nil && delay > 0 {
		until = now.Add(time.Duration(delay) * time.Second)
	}
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && h.Get("X-RateLimit-Remaining") == "0" && reset >= until.Unix() {
		until = time.Unix(reset, 0).Add(time.Second)
	}
	return &RateLimit{until}
}

type Label struct {
	Name string `json:"name"`
}
type Change struct {
	ID      int       `json:"id"`
	URL     string    `json:"html_url"`
	Title   string    `json:"title"`
	Body    *string   `json:"body"`
	Labels  []Label   `json:"labels"`
	Number  int       `json:"number"`
	Pull    *struct{} `json:"pull_request"`
	State   string    `json:"state"`
	Updated time.Time `json:"updated_at"`
}

// Changes reads both issues and pull requests. Only a pinned installation
// can supply the repository and credentials. Never follow remote pagination
// URLs with the installation token.
func (a *App) Changes(ctx context.Context, gate servicepolicy.Gate, since int64) ([]Change, error) {
	i, ok := gate.Installation().(*installation)
	if !ok || i.app != a {
		return nil, errors.New("pinned installation required")
	}
	repo := strings.TrimPrefix(i.identity.Repository, "github.com/")
	path := "/repos/" + repo + "/issues?state=all&sort=updated&direction=asc&per_page=50"
	if since > 0 {
		path += "&since=" + url.QueryEscape(time.Unix(since-1, 0).UTC().Format(time.RFC3339))
	}
	var out []Change
	seen := map[int]bool{}
	for page := 1; page <= 2000; page++ {
		g, err := i.current(ctx)
		if err != nil {
			return nil, err
		}
		raw, err := a.response(ctx, g.token, fmt.Sprintf("%s&page=%d", path, page), nil)
		if err != nil {
			return nil, err
		}
		var batch []Change
		if json.Unmarshal(raw, &batch) != nil || batch == nil || len(batch) > 50 {
			return nil, errors.New("invalid GitHub change page")
		}
		for _, v := range batch {
			if v.Number <= 0 || v.Updated.Unix() <= 0 || v.Updated.After(a.now().Add(5*time.Minute)) || (v.State != "open" && v.State != "closed") {
				return nil, errors.New("invalid GitHub change")
			}
			if seen[v.Number] {
				return nil, errors.New("GitHub pagination changed during scan")
			}
			seen[v.Number] = true
			out = append(out, v)
		}
		if len(batch) < 50 {
			return out, nil
		}
	}
	return nil, errors.New("GitHub reconciliation exceeded page limit")
}
