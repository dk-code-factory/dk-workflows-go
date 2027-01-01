package github

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const snapshotMetadataQuery = `query($owner:String!,$name:String!,$number:Int!,$cursor:String){
 repository(owner:$owner,name:$name){pullRequest(number:$number){
 number url state title description:body headRefName headRefOid headRepository{id name nameWithOwner}
 baseRefName baseRefOid isCrossRepository
 closingIssuesReferences(first:100,after:$cursor){nodes{id number url repository{id name owner{id login}}} pageInfo{hasNextPage endCursor}}
 }}}`

// SnapshotThreads captures metadata and every nested connection at one head.
// Snapshot queries use fullDatabaseId, which GraphQL can encode as a string.
func SnapshotThreads(ctx context.Context, api API, repository, pr string) (value.Map, []any, error) {
	p, err := pullSubject(repository, pr)
	if err != nil {
		return nil, nil, err
	}
	owner, name, _ := strings.Cut(p.Repository, "/")
	vars := value.Map{"owner": owner, "name": name, "number": p.Number, "cursor": nil}
	var metadata value.Map
	closing := []any{}
	cursors, ids := map[string]bool{}, map[string]bool{}
	for i := 0; i < 10000; i++ {
		data, err := graph(ctx, api, snapshotMetadataQuery, vars)
		if err != nil {
			return nil, nil, err
		}
		current := value.Obj(value.Clone(value.Obj(value.Obj(data["repository"])["pullRequest"])))
		connection := value.Obj(current["closingIssuesReferences"])
		delete(current, "closingIssuesReferences")
		_, body := current["description"].(string)
		if !strings.EqualFold(value.String(current["url"]), p.URL) || !value.Equal(current["number"], p.Number) || !value.Text(current["title"]) || !value.Text(current["headRefOid"]) || !body || metadata != nil && !value.Equal(current, metadata) {
			return nil, nil, errors.New("incomplete or changed PR snapshot metadata")
		}
		metadata = current
		nodes, cursor, more, err := page(connection, cursors)
		if err != nil {
			return nil, nil, err
		}
		for _, issue := range nodes {
			id := value.String(value.Obj(issue)["id"])
			if id == "" || ids[id] {
				return nil, nil, errors.New("missing or repeated closing issue")
			}
			ids[id] = true
			closing = append(closing, issue)
		}
		if more {
			vars["cursor"] = cursor
			continue
		}
		metadata["closingIssuesReferences"] = closing
		p.Head = value.String(metadata["headRefOid"])
		full := func(query string) string { return strings.ReplaceAll(query, "databaseId", "databaseId:fullDatabaseId") }
		threads, err := collectThreads(ctx, api, p, full(strings.Replace(threadsQuery, "isResolved isOutdated", "isResolved viewerCanResolve originalLine isOutdated", 1)), full(commentsQuery), true)
		return metadata, threads, err
	}
	return nil, nil, errors.New("closing issue pagination exceeded bound")
}

// ResolveThreadURL resolves a CLI branch or numeric selector before the
// ordinary repository context check. Only a canonical URL reaches the API.
func ResolveThreadURL(ctx context.Context, dir, repository, selector string) (string, string, error) {
	if strings.HasPrefix(selector, "https://") {
		u, err := url.Parse(selector)
		if err != nil {
			return "", "", err
		}
		anchor := u.Fragment
		u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
		u.Path = strings.TrimRight(u.Path, "/")
		return u.String(), anchor, nil
	}
	if selector != "" {
		n, err := strconv.Atoi(selector)
		if err != nil || n < 1 || strconv.Itoa(n) != selector {
			return "", "", errors.New("positive PR number or URL required")
		}
		if repository != "" {
			return "https://" + strings.TrimPrefix(repository, "remote:") + "/pull/" + selector, "", nil
		}
	}
	resolved, err := retryRead(ctx, func(ctx context.Context) (string, error) {
		args := []string{"pr", "view"}
		if selector != "" {
			args = append(args, selector)
		}
		args = append(args, "--json", "url")
		cmd := exec.CommandContext(ctx, "gh", args...)
		cmd.Dir = dir
		stderr := &nativeAPIOutput{limit: nativeAPIDisplayBytes}
		cmd.Stderr = stderr
		raw, err := cmd.Output()
		if err != nil {
			return "", readFailure(err, stderr)
		}
		data, err := value.Object(raw)
		if err != nil || !value.Text(data["url"]) {
			return "", errors.New("PR URL unavailable")
		}
		return value.String(data["url"]), nil
	})
	return resolved, "", err
}
