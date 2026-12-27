package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type researchHTTP func(*http.Request) (*http.Response, error)

func (f researchHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixtureGitHub func(context.Context, string, string, value.Map) (any, error)

func (f fixtureGitHub) Call(ctx context.Context, method, route string, input value.Map) (any, error) {
	return f(ctx, method, route, input)
}

func statusOf(err error) Status {
	var access *AccessError
	if errors.As(err, &access) {
		return access.Status
	}
	if err == nil {
		return Available
	}
	return Status(err.Error())
}

func registryBroker(t *testing.T, name, provider, scope string, transport researchHTTP) Broker {
	t.Helper()
	root := t.TempDir()
	checkout := filepath.Join(root, "repo")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	read := value.Map{"operation": "issue", "scope": scope, "roles": []string{"reviewer"}}
	connection := value.Map{"provider": provider, "url": "https://source.invalid", "token_env": "DK_FIXTURE_TOKEN", "reads": []any{read}}
	if provider == "plugin" || provider == "mcp" {
		connection["server"] = "fixture-sources"
		read["tool"] = "issue_read"
		read["arguments"] = value.Map{"issue": scope}
		if provider == "plugin" {
			connection["plugin"] = "fixture:issues"
		}
	}
	raw, err := value.Canonical(value.Map{"version": 1, "connections": value.Map{name: connection}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "registry.json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return Broker{Checkout: checkout, Client: &http.Client{Transport: transport}, Lookup: func(key string) string {
		switch key {
		case "DK_WORKFLOWS_INTEGRATIONS_FILE":
			return path
		case "DK_FIXTURE_TOKEN":
			return "fixture-token"
		}
		return ""
	}}
}

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestConnectorStatusByProvider(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"github", "jira", "plugin", "mcp"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			for _, want := range []Status{Available, Missing, Denied, Unavailable} {
				t.Run(string(want), func(t *testing.T) {
					t.Parallel()
					r := config.IntegrationRequirement{Provider: provider, Connection: "source", Operation: "issue", Scope: "TEST-42"}
					if provider == "github" {
						r.Connection, r.Scope = "repository", "o/r#42"
					}
					transport := researchHTTP(func(req *http.Request) (*http.Response, error) {
						if req.URL.Host != "source.invalid" || req.Header.Get("Authorization") != "Bearer fixture-token" {
							t.Fatalf("wrong endpoint or authority %s", req.URL)
						}
						if want == Denied {
							return response(403, "{}"), nil
						}
						if want == Unavailable {
							return response(503, "{}"), nil
						}
						switch provider {
						case "jira":
							return jiraFixture(t, req), nil
						default:
							return mcpFixture(t, req, want != Missing), nil
						}
					})
					b := registryBroker(t, "source", provider, r.Scope, transport)
					if provider == "jira" && want == Missing {
						r.Connection = "absent"
					}
					if provider == "github" {
						b.Repository = "github.com/o/r"
						if want != Missing {
							b.GitHub = fixtureGitHub(func(_ context.Context, method, route string, _ value.Map) (any, error) {
								if method != "GET" {
									t.Fatal("GitHub write attempted")
								}
								if want == Denied {
									return nil, &github.IntegrationStatus{Code: 403}
								}
								if want == Unavailable {
									return nil, &github.IntegrationStatus{Code: 404}
								}
								if route == "user" {
									return value.Map{"id": 7}, nil
								}
								if route != "repos/o/r/issues/42" {
									t.Fatal(route)
								}
								return value.Map{"id": 42, "html_url": "https://github.com/o/r/issues/42", "title": "Fixture issue", "updated_at": "2026-12-20", "body": "reference"}, nil
							})
						}
					}
					pin, err := b.Observe(context.Background(), r, "reviewer")
					if got := statusOf(err); got != want {
						t.Fatalf("status %s, want %s (%v)", got, want, err)
					}
					if want == Available && (pin.Requirement != r || pin.Identity == "" || pin.Revision == "" || strings.Contains(pin.Identity, "fixture-token")) {
						t.Fatal(pin)
					}
				})
			}
		})
	}
}

func jiraFixture(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	if req.Method != http.MethodGet {
		t.Fatal("Jira write attempted")
	}
	switch req.URL.Path {
	case "/rest/api/3/myself":
		return response(200, `{"accountId":"example","active":true}`)
	case "/rest/api/3/mypermissions":
		if req.URL.Query().Get("issueKey") != "TEST-42" || req.URL.Query().Get("permissions") != "BROWSE_PROJECTS" {
			t.Fatal(req.URL)
		}
		return response(200, `{"permissions":{"BROWSE_PROJECTS":{"havePermission":true}}}`)
	case "/rest/api/3/issue/TEST-42":
		if req.URL.Query().Get("fields") != "summary,description,status,updated" {
			t.Fatal(req.URL)
		}
		return response(200, `{"key":"TEST-42","id":"42","fields":{"summary":"Task","updated":"2026-12-20","description":{"content":[{"type":"text","text":"example"}]}}}`)
	}
	t.Fatal(req.URL)
	return nil
}

func mcpFixture(t *testing.T, req *http.Request, present bool) *http.Response {
	t.Helper()
	if req.Method != http.MethodPost {
		t.Fatal("unexpected protocol operation", req.Method)
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	m, err := value.Object(raw)
	if err != nil {
		t.Fatal(err)
	}
	data := value.Map{}
	switch m["method"] {
	case "initialize":
		data = value.Map{"protocolVersion": mcpVersion, "serverInfo": value.Map{"name": "fixture-sources", "version": "4"}, "capabilities": value.Map{"tools": value.Map{}}}
	case "notifications/initialized":
		return response(202, "")
	case "tools/list":
		data["tools"] = []any{}
		if present {
			data["tools"] = []any{value.Map{"name": "issue_read", "annotations": value.Map{"readOnlyHint": true}, "inputSchema": value.Map{"type": "object"}}}
		}
	case "tools/call":
		params := value.Obj(m["params"])
		if params["name"] != "issue_read" || !value.Equal(params["arguments"], value.Map{"issue": "TEST-42"}) {
			t.Fatalf("read escaped registered tool/scope: %v", params)
		}
		data = value.Map{"structuredContent": value.Map{"scope": "TEST-42", "principal": "fixture-user", "revision": "1", "text": "original issue evidence"}}
	default:
		t.Fatal(m)
	}
	encoded, _ := value.Canonical(value.Map{"id": m["id"], "jsonrpc": "2.0", "result": data})
	return response(200, string(encoded))
}

func TestRegisteredSourceDeniesScopeRoleAndRedirect(t *testing.T) {
	t.Parallel()
	r := config.IntegrationRequirement{Provider: "jira", Connection: "source", Operation: "issue", Scope: "TEST-42"}
	calls := 0
	b := registryBroker(t, r.Connection, r.Provider, r.Scope, func(req *http.Request) (*http.Response, error) {
		calls++
		res := response(302, "{}")
		res.Header.Set("Location", "https://untrusted.invalid")
		return res, nil
	})
	wrong := r
	wrong.Scope = "TEST-43"
	if _, err := b.Observe(context.Background(), wrong, "reviewer"); statusOf(err) != Denied {
		t.Fatal(err)
	}
	if _, err := b.Observe(context.Background(), r, "implementation"); statusOf(err) != Denied || calls != 0 {
		t.Fatal(err, calls)
	}
	if _, err := b.Observe(context.Background(), r, "reviewer"); statusOf(err) != Unavailable || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestMCPResponseEventDoesNotWaitForStreamClose(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	go func() {
		_, _ = io.WriteString(writer, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
		<-ctx.Done()
	}()
	data, err := readMCPEvent(reader, 7)
	if err != nil || mcpResponse(data, "text/event-stream", 7) == nil {
		t.Fatal(err)
	}
}

func TestGitHubUsesCanonicalRepositoryScope(t *testing.T) {
	t.Parallel()
	b := Broker{GitHub: fixtureGitHub(func(_ context.Context, method, route string, _ value.Map) (any, error) {
		switch route {
		case "user":
			return value.Map{"id": 7}, nil
		case "repos/o/r":
			return value.Map{"id": 42, "html_url": "https://github.com/o/r", "full_name": "o/r"}, nil
		default:
			t.Fatal(method, route)
			return nil, nil
		}
	})}
	r := config.IntegrationRequirement{Provider: "github", Connection: "repository", Operation: "repository", Scope: "o/r"}
	var original Observation
	for _, repository := range []string{"github.com/o/r", "remote:github.com/o/r", "github.com/o/r.git", "remote:github.com/O/R.git"} {
		b.Repository = repository
		got, err := b.Observe(t.Context(), r, "reviewer")
		if err != nil || original.Identity != "" && got != original {
			t.Fatal(repository, got, err)
		}
		original = got
	}
	r.Scope = "o/other"
	if _, err := b.Observe(t.Context(), r, "reviewer"); statusOf(err) != Denied {
		t.Fatal("cross-repository scope admitted", err)
	}
}

func TestGitHubSourceFitsEncodedPage(t *testing.T) {
	t.Parallel()
	for _, body := range []string{strings.Repeat("<中&", 800), strings.Repeat("\n", 4096), strings.Repeat("a", 4096)} {
		title := "Fixture"
		b := Broker{Repository: "github.com/o/r", GitHub: fixtureGitHub(func(_ context.Context, _, route string, _ value.Map) (any, error) {
			if route == "user" {
				return value.Map{"id": 1}, nil
			}
			return value.Map{"id": 7, "html_url": "https://github.com/o/r/issues/7", "updated_at": "2026-12-20", "title": title, "body": body}, nil
		})}
		req := config.IntegrationRequirement{Provider: "github", Operation: "issue", Scope: "o/r#7", Connection: "repository"}
		pin, err := b.Observe(t.Context(), req, "reviewer")
		if err != nil {
			t.Fatal(err)
		}
		page, err := b.ReadCurrent(t.Context(), pin, "reviewer")
		encoded, _ := json.Marshal(page)
		text := value.String(page["body"])
		if err != nil || len(encoded) > SourcePageBytes || text == "" || !utf8.ValidString(text) || !strings.HasPrefix(body, text) || page["truncated"] != (text != body) || page["title"] != title {
			t.Fatal("preview or identity invalid", len(encoded), err)
		}
		if body[0] == 'a' && text != body {
			t.Fatal("unnecessary truncation")
		}
		if len(text) < len(body) {
			body = body[:len(body)-1] + "!"
			if _, err := b.ReadCurrent(t.Context(), pin, "reviewer"); statusOf(err) != Drifted {
				t.Fatal("edit beyond the shortened preview was not detected", err)
			}
		}
		title = strings.Repeat("x", SourcePageBytes)
		if _, err = b.Observe(t.Context(), req, "reviewer"); statusOf(err) != Unavailable {
			t.Fatal("unbounded metadata accepted", err)
		}
	}
}
