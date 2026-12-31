package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var recipientName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

type recipients struct {
	author       int
	users, teams map[string]int
	reasons      value.Map
}

func (r recipients) add(name string, id int, team bool, reason string) {
	key := strings.ToLower(name)
	members := r.users
	if team {
		members = r.teams
	}
	actual := members[key]
	if actual <= 0 || id != 0 && actual != id || !team && actual == r.author {
		return
	}
	if team {
		key = "team:" + key
	}
	if r.reasons[key] == nil {
		r.reasons[key] = reason
	}
}

func eligible(rows []any, team bool) (map[string]int, error) {
	result := map[string]int{}
	for _, raw := range rows {
		m := value.Obj(raw)
		if !team && (m["type"] == "Bot" || m["type"] == "Mannequin") {
			continue
		}
		field := "login"
		if team {
			field = "slug"
		} else if m["type"] != "User" {
			return nil, errors.New("unverified collaborator type")
		}
		name := strings.ToLower(value.String(m[field]))
		id := value.Int(m["id"])
		if !recipientName.MatchString(name) || id <= 0 || result[name] != 0 {
			return nil, errors.New("invalid or duplicate review identity")
		}
		result[name] = id
	}
	return result, nil
}

func ownerRules(ctx context.Context, dir, tip string) (string, string, error) {
	for _, path := range []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"} {
		entry, err := tasks.Git(ctx, dir, "--no-replace-objects", "ls-tree", "--full-tree", tip, "--", path)
		if err != nil {
			return "", "", err
		}
		if len(entry) == 0 {
			continue
		}
		if !strings.HasPrefix(string(entry), "100") {
			return "", "", errors.New("unsupported CODEOWNERS entry")
		}
		data, err := tasks.Git(ctx, dir, "--no-replace-objects", "cat-file", "blob", tip+":"+path)
		if err != nil || len(data) > 3<<20 || !utf8.Valid(data) {
			return "", "", errors.New("CODEOWNERS unavailable or too large")
		}
		return path, string(data), nil
	}
	return "", "", nil
}

func ownersForPath(rules, path string) []string {
	var result []string
	for _, line := range strings.Split(rules, "\n") {
		content, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(content)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "!") || strings.ContainsAny(fields[0], "[]") {
			continue
		}
		pattern := fields[0]
		anchored := strings.Contains(strings.TrimSuffix(pattern, "/"), "/")
		pattern = strings.TrimPrefix(pattern, "/")
		if !anchored {
			pattern = "**/" + pattern
		}
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		if preferences.Matches(value.Map{"type": "glob", "path": pattern}, path) {
			result = fields[1:]
		}
	}
	return result
}

// DiscoverApprovers uses the target revision for ownership and path history.
// Only repository collaborators and teams returned by GitHub are eligible.
func DiscoverApprovers(ctx context.Context, api API, p Pull, dir string) (value.Map, error) {
	if p.AuthorID <= 0 || !reviewSHA.MatchString(p.Head) || !reviewSHA.MatchString(p.BaseTip) {
		return nil, errors.New("review discovery needs current author, head and target")
	}
	repo := "repos/" + p.Repository
	pull := fmt.Sprintf("%s/pulls/%d", repo, p.Number)
	pending, err := RequestedReviewers(ctx, api, pull)
	if err != nil {
		return nil, err
	}
	reviews, err := Pages(ctx, api, pull+"/reviews", "")
	if err != nil {
		return nil, err
	}
	members, err := Pages(ctx, api, repo+"/collaborators?affiliation=all", "")
	if err != nil {
		return nil, err
	}
	users, err := eligible(members, false)
	if err != nil {
		return nil, err
	}
	teams, err := Pages(ctx, api, repo+"/teams", "")
	if err != nil {
		return nil, err
	}
	slugs, err := eligible(teams, true)
	if err != nil {
		return nil, err
	}
	r := recipients{p.AuthorID, users, slugs, value.Map{}}
	evidence := value.Map{"requests": pending, "reviews": reviews, "users": users, "teams": slugs, "target": p.BaseTip, "author": p.AuthorID}
	for _, kind := range []string{"users", "teams"} {
		for _, raw := range value.List(pending[kind]) {
			m := value.Obj(raw)
			if value.Int(m["id"]) <= 0 {
				return nil, errors.New("missing requested identity")
			}
			if kind == "teams" {
				r.add(value.String(m["slug"]), value.Int(m["id"]), true, "current team request")
			} else {
				r.add(value.String(m["login"]), value.Int(m["id"]), false, "current user request")
			}
		}
	}
	for _, raw := range reviews {
		review := value.Obj(raw)
		switch review["state"] {
		case "PENDING", "DISMISSED":
			continue
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED":
		default:
			return nil, errors.New("unknown review state")
		}
		user := value.Obj(review["user"])
		if user == nil || user["type"] == "Bot" {
			continue
		}
		if value.Int(user["id"]) <= 0 {
			return nil, errors.New("missing reviewer identity")
		}
		r.add(value.String(user["login"]), value.Int(user["id"]), false, fmt.Sprintf("previous review %d", value.Int(review["id"])))
	}
	if len(r.reasons) == 0 {
		files, err := Pages(ctx, api, pull+"/files", "")
		if err != nil {
			return nil, err
		}
		if len(files) >= 3000 {
			return nil, errors.New("changed-file evidence may be truncated")
		}
		owners, rules, err := ownerRules(ctx, dir, p.BaseTip)
		if err != nil {
			return nil, err
		}
		evidence["files"], evidence["ownership"] = files, value.Hash([]byte(rules))
		org, _, _ := strings.Cut(p.Repository, "/")
		for _, raw := range files {
			path := value.String(value.Obj(raw)["filename"])
			if !value.Text(path) {
				return nil, errors.New("changed path missing")
			}
			for _, ref := range ownersForPath(rules, path) {
				if !strings.HasPrefix(ref, "@") {
					continue
				}
				name, slug, team := strings.Cut(ref[1:], "/")
				if team && !strings.EqualFold(name, org) {
					continue
				}
				if team {
					name = slug
				}
				r.add(name, 0, team, owners+" owns "+path)
			}
		}
		if len(r.reasons) == 0 {
			for _, raw := range files[:min(10, len(files))] {
				path := value.String(value.Obj(raw)["filename"])
				history, err := api.Call(ctx, "GET", repo+"/commits?sha="+p.BaseTip+"&path="+url.QueryEscape(path)+"&per_page=10", nil)
				if err != nil || value.List(history) == nil {
					return nil, errors.Join(err, errors.New("path history unavailable"))
				}
				evidence["history:"+path] = history
				for _, change := range value.List(history) {
					author := value.Obj(value.Obj(change)["author"])
					if id := value.Int(author["id"]); id > 0 {
						r.add(value.String(author["login"]), id, false, "recent target change to "+path)
					}
					if len(r.reasons) > 0 {
						break
					}
				}
				if len(r.reasons) > 0 {
					break
				}
			}
		}
	}
	fresh, err := FetchLifecyclePull(ctx, api, p.Host+"/"+p.Repository, p.URL)
	if err != nil {
		return nil, err
	}
	if err := (LifecyclePin{Pull: p}).Check(LifecyclePin{Pull: fresh}, true, true, true); err != nil || fresh.AuthorID != p.AuthorID {
		return nil, errors.Join(err, errors.New("PR changed during review discovery"))
	}
	names, groups := []string{}, []string{}
	for name := range r.reasons {
		if slug, team := strings.CutPrefix(name, "team:"); team {
			groups = append(groups, slug)
		} else {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	slices.Sort(groups)
	if len(r.reasons) == 0 {
		r.reasons["none"] = "No eligible prior reviewer, owner or recent path maintainer found"
	}
	return value.Map{"reviewers": names, "team_reviewers": groups, "reasons": r.reasons, "evidence": value.MustDigest(evidence)}, nil
}

// RequestedReviewers reads both collections from the same response on each page.
func RequestedReviewers(ctx context.Context, api API, pull string) (value.Map, error) {
	users, teams := []any{}, []any{}
	for page := 1; page <= 100; page++ {
		raw, err := api.Call(ctx, "GET", fmt.Sprintf("%s/requested_reviewers?per_page=100&page=%d", pull, page), nil)
		if err != nil {
			return nil, err
		}
		m := value.Obj(raw)
		u, t := value.List(m["users"]), value.List(m["teams"])
		if u == nil || t == nil {
			return nil, errors.New("missing requested identities")
		}
		users = append(users, u...)
		teams = append(teams, t...)
		if len(u)+len(t) < 100 {
			return value.Map{"users": users, "teams": teams}, nil
		}
	}
	return nil, errors.New("requested reviewer pagination exceeded bound")
}
