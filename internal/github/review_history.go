package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var reviewSHA = regexp.MustCompile("^[0-9a-f]{40}$")

// ReviewHistory counts commits reachable from the current PR head but absent
// from a particular report's ancestry. Absence from NewCommits means unknown.
type ReviewHistory struct {
	Mode       string         `json:"mode"`
	Commits    []string       `json:"commits"`
	NewCommits map[string]int `json:"newCommits"`
	Target     string         `json:"target,omitempty"`
	TargetRef  string         `json:"targetRef,omitempty"`
}

func ReviewCommits(ctx context.Context, api API, p Pull, checkout string, anchors []string) (ReviewHistory, error) {
	if !reviewSHA.MatchString(p.Head) || !reviewSHA.MatchString(p.BaseTip) {
		return ReviewHistory{}, errors.New("review history requires pinned head and target")
	}
	subject, err := pullSubject(p.Host+"/"+p.Repository, p.URL)
	if err != nil || subject.Number != p.Number {
		return ReviewHistory{}, errors.New("review history requires a canonical PR")
	}
	path := fmt.Sprintf("repos/%s/pulls/%d", subject.Repository, p.Number)
	read := func() (int, error) {
		raw, err := api.Call(ctx, "GET", path, nil)
		if err != nil {
			return 0, err
		}
		current, err := decodePullMetadata(p.Host+"/"+p.Repository, p.URL, raw)
		if err != nil {
			return 0, err
		}
		current, err = enrichPullTarget(ctx, api, current)
		if err != nil {
			return 0, err
		}
		count := value.Obj(raw)["commits"]
		if current.Head != p.Head || current.Base != p.Base || current.BaseRef != p.BaseRef || current.BaseTip != p.BaseTip || value.Int(count) <= 0 || !value.Equal(count, value.Int(count)) {
			return 0, errors.New("review head, target or commit count unavailable or changed")
		}
		return value.Int(count), nil
	}
	var prior ReviewHistory
	for range 3 {
		count, err := read()
		if err != nil {
			return ReviewHistory{}, err
		}
		rows, err := Pages(ctx, api, path+"/commits", "")
		if err != nil {
			return ReviewHistory{}, err
		}
		result, err := reviewMembership(ctx, p, checkout, rows, count, anchors)
		if err != nil {
			return ReviewHistory{}, err
		}
		after, err := read()
		if err != nil || after != count {
			return ReviewHistory{}, errors.Join(err, errors.New("PR changed during review history capture"))
		}
		if value.Equal(result, prior) {
			return result, nil
		}
		prior = result
	}
	return ReviewHistory{}, errors.New("unstable PR commit membership")
}

func reviewMembership(ctx context.Context, p Pull, dir string, rows []any, count int, anchors []string) (ReviewHistory, error) {
	if count < 1 || len(rows) != min(count, 250) {
		return ReviewHistory{}, errors.New("incomplete PR commit list")
	}
	result := ReviewHistory{Mode: "github", NewCommits: map[string]int{}}
	graph := map[string][]string{}
	fallback := count > 250
	for _, raw := range rows {
		row := value.Obj(raw)
		sha := value.String(row["sha"])
		if _, seen := graph[sha]; seen || !reviewSHA.MatchString(sha) {
			return ReviewHistory{}, errors.New("invalid or duplicate PR commit")
		}
		result.Commits = append(result.Commits, sha)
		graph[sha] = nil
		parents, ok := row["parents"].([]any)
		if !ok {
			fallback = true
		}
		for _, parent := range parents {
			id := value.String(value.Obj(parent)["sha"])
			if !reviewSHA.MatchString(id) {
				fallback = true
			}
			graph[sha] = append(graph[sha], id)
		}
	}
	if _, ok := graph[p.Head]; !ok && count <= 250 {
		return ReviewHistory{}, errors.New("PR head absent from commit list")
	}
	if !fallback {
		size, err := ancestorCount(graph, p.Head)
		if err != nil {
			return ReviewHistory{}, err
		}
		if size == count {
			for _, id := range anchors {
				if _, ok := graph[id]; ok {
					n, err := ancestorCount(graph, id)
					if err != nil {
						return ReviewHistory{}, err
					}
					result.NewCommits[id] = count - n
				}
			}
			return result, nil
		}
	}
	return localReviewHistory(ctx, p, dir, graph, count, anchors)
}

func ancestorCount(graph map[string][]string, head string) (int, error) {
	seen := map[string]bool{}
	var walk func(string) error
	walk = func(id string) error {
		parents, member := graph[id]
		if !member {
			return nil
		}
		if complete, visited := seen[id]; visited {
			if !complete {
				return errors.New("cyclic PR commit evidence")
			}
			return nil
		}
		seen[id] = false
		for _, parent := range parents {
			if err := walk(parent); err != nil {
				return err
			}
		}
		seen[id] = true
		return nil
	}
	err := walk(head)
	return len(seen), err
}

func localReviewHistory(ctx context.Context, p Pull, dir string, listed map[string][]string, count int, anchors []string) (ReviewHistory, error) {
	if dir == "" {
		return ReviewHistory{}, errors.New("restore a complete checkout for PR ancestry")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_GRAFT_FILE="+os.DevNull, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
		data, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("restore full local objects for head %s and target %s: %w", p.Head, p.BaseTip, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	shallow, err := git("rev-parse", "--is-shallow-repository")
	if err != nil || shallow != "false" {
		return ReviewHistory{}, errors.Join(err, errors.New("full non-shallow PR history required"))
	}
	raw, err := git("rev-list", "--reverse", "--topo-order", p.Head, "^"+p.BaseTip)
	if err != nil {
		return ReviewHistory{}, err
	}
	members := strings.Fields(raw)
	if len(members) != count || members[count-1] != p.Head {
		return ReviewHistory{}, errors.New("local PR membership disagrees with GitHub")
	}
	result := ReviewHistory{Mode: "local", Commits: members, NewCommits: map[string]int{}, Target: p.BaseTip, TargetRef: p.BaseRef}
	for id := range listed {
		if !slices.Contains(members, id) {
			return ReviewHistory{}, errors.New("GitHub commit missing from local PR membership")
		}
	}
	for _, id := range anchors {
		if !slices.Contains(members, id) {
			continue
		}
		if _, ok := result.NewCommits[id]; ok {
			continue
		}
		raw, err := git("rev-list", p.Head, "^"+id, "^"+p.BaseTip)
		if err != nil {
			return ReviewHistory{}, err
		}
		result.NewCommits[id] = len(strings.Fields(raw))
	}
	return result, nil
}
