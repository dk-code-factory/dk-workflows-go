package integrations

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type boundedGitHub interface {
	ReadIntegration(context.Context, string) (any, error)
}

func (b Broker) readGitHub(ctx context.Context, r config.IntegrationRequirement, role string) (result, error) {
	if r.Connection != "repository" {
		return result{}, accessError(r, Missing, "native GitHub connection must be the selected repository")
	}
	switch role {
	case "development-controller", "pr-router", "pr-fix-coordinator", "pr-review-coordinator", "review-coordinator",
		"reviewer", "coding", "implementation", "feedback-reader", "feedback-replier", "repository-decisions", "ci-investigator",
		"issue-author", "pr-description-author", "publisher", "review-publisher":
	default:
		return result{}, accessError(r, Denied, "the task role cannot read the native GitHub source")
	}
	identity, err := tasks.RepositoryIdentity(b.Repository)
	if err != nil {
		return result{}, accessError(r, Denied, "invalid selected repository identity")
	}
	host, repository, _ := strings.Cut(value.String(identity["repository"]), "/")
	scope, number, numbered := strings.Cut(r.Scope, "#")
	if host == "" || repository == "" || !strings.EqualFold(repository, scope) {
		return result{}, accessError(r, Denied, "GitHub scope must belong to the selected repository")
	}
	path := "repos/" + repository
	switch {
	case r.Operation == "repository" && !numbered:
	case r.Operation == "issue" && numbered:
		path += "/issues/" + number
	case r.Operation == "pull-request" && numbered:
		path += "/pulls/" + number
	default:
		return result{}, accessError(r, Denied, "GitHub read operation does not match the exact scope")
	}
	if b.GitHub == nil {
		return result{}, accessError(r, Missing, "native GitHub connector is absent")
	}
	read := func(route string) (any, error) {
		var raw any
		var err error
		if api, ok := b.GitHub.(boundedGitHub); ok {
			raw, err = api.ReadIntegration(ctx, route)
		} else {
			raw, err = b.GitHub.Call(ctx, http.MethodGet, route, nil)
		}
		if err == nil {
			return raw, nil
		}
		var status *github.IntegrationStatus
		if errors.As(err, &status) && !status.RateLimited && (status.Code == 401 || status.Code == 403) {
			return nil, accessError(r, Denied, "GitHub denied native read access")
		}
		return nil, accessError(r, Unavailable, "GitHub did not establish access")
	}
	raw, err := read("user")
	if err != nil {
		return result{}, err
	}
	actor := value.Obj(raw)
	if value.Int(actor["id"]) <= 0 {
		return result{}, accessError(r, Denied, "authenticated GitHub principal is unavailable")
	}
	raw, err = read(path)
	if err != nil {
		return result{}, err
	}
	m := value.Obj(raw)
	canonical := "https://" + host + "/" + repository
	source := value.Map{}
	if numbered {
		path := "/issues/" + number
		if r.Operation == "pull-request" {
			path = "/pull/" + number
		}
		if !strings.EqualFold(value.String(m["html_url"]), canonical+path) ||
			value.Int(m["id"]) <= 0 || !value.Text(m["title"]) || !value.Text(m["updated_at"]) {
			return result{}, accessError(r, Unavailable, "GitHub returned mismatched or incomplete resource identity")
		}
		body, truncated := sourceText(m["body"], 4096)
		source = value.Map{"url": m["html_url"], "title": m["title"], "state": m["state"], "updated_at": m["updated_at"], "body": body, "truncated": truncated}
	} else {
		if !strings.EqualFold(value.String(m["full_name"]), repository) || !strings.EqualFold(value.String(m["html_url"]), canonical) || value.Int(m["id"]) <= 0 {
			return result{}, accessError(r, Unavailable, "GitHub returned mismatched repository identity")
		}
		description, truncated := sourceText(m["description"], 4096)
		source = value.Map{"url": m["html_url"], "default_branch": m["default_branch"], "description": description, "truncated": truncated}
	}
	return result{identity: value.Map{"host": host, "actor": actor["id"], "resource": m["id"]}, source: source}, nil
}

var jiraIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,30}-[1-9][0-9]*$`)

func (b Broker) readJira(ctx context.Context, r config.IntegrationRequirement, c connection, endpoint *url.URL, token string) (result, error) {
	if r.Operation != "issue" || !jiraIssueKey.MatchString(r.Scope) || endpoint.Path != "" && endpoint.Path != "/" {
		return result{}, accessError(r, Denied, "Jira requires one registered issue at the configured site origin")
	}
	user := ""
	if c.UserEnv != "" {
		user = b.env(c.UserEnv)
		if user == "" {
			return result{}, accessError(r, Denied, "configured Jira account is unavailable")
		}
	}
	headers := http.Header{"Accept": []string{"application/json"}}
	base := strings.TrimRight(endpoint.String(), "/") + "/rest/api/3/"
	get := func(route string) (value.Map, error) {
		raw, _, err := b.exchange(ctx, r, http.MethodGet, base+route, token, user, headers, nil, 0)
		if err != nil {
			return nil, err
		}
		m, err := value.Object(raw)
		if err != nil || m == nil {
			return nil, accessError(r, Unavailable, "Jira returned invalid structured evidence")
		}
		return m, nil
	}
	identity, err := get("myself")
	if err != nil {
		return result{}, err
	}
	if !value.Text(identity["accountId"]) || identity["active"] != true {
		return result{}, accessError(r, Denied, "active Jira principal is unavailable")
	}
	permissions, err := get("mypermissions?" + url.Values{"issueKey": []string{r.Scope}, "permissions": []string{"BROWSE_PROJECTS"}}.Encode())
	if err != nil {
		return result{}, err
	}
	if value.Obj(value.Obj(permissions["permissions"])["BROWSE_PROJECTS"])["havePermission"] != true {
		return result{}, accessError(r, Denied, "Jira has not granted browse access to the issue")
	}
	issue, err := get("issue/" + r.Scope + "?fields=summary,description,status,updated")
	if err != nil {
		return result{}, err
	}
	fields := value.Obj(issue["fields"])
	if issue["key"] != r.Scope || !value.Text(issue["id"]) || !value.Text(fields["summary"]) || !value.Text(fields["updated"]) {
		return result{}, accessError(r, Unavailable, "Jira returned mismatched or incomplete issue identity")
	}
	// Jira Cloud descriptions are document objects. Supply only text nodes;
	// embedded content and its arbitrary URLs are never invoked by the broker.
	var pieces []string
	pending := []any{fields["description"]}
	for len(pending) > 0 {
		node := value.Obj(pending[len(pending)-1])
		pending = pending[:len(pending)-1]
		if node["type"] == "text" && value.Text(node["text"]) {
			pieces = append(pieces, value.String(node["text"]))
		}
		children := value.List(node["content"])
		for i := len(children) - 1; i >= 0; i-- {
			pending = append(pending, children[i])
		}
	}
	description, truncated := sourceText(strings.Join(pieces, "\n"), 4096)
	return result{
		identity: value.Map{"site": endpoint.Host, "principal": identity["accountId"], "resource": issue["id"]},
		source:   value.Map{"key": issue["key"], "summary": fields["summary"], "description": description, "status": value.Obj(fields["status"])["name"], "updated": fields["updated"], "truncated": truncated},
	}, nil
}
