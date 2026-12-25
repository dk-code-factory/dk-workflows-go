package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type webTransport func(*http.Request) (*http.Response, error)

func (f webTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func webFixture() (Pull, Suggestion, string) {
	p := Pull{URL: "https://github.com/o/r/pull/1", Host: "github.com", Repository: "o/r", Number: 1}
	s := Suggestion{ID: 4902140698, URL: p.URL + "#discussion_r4902140698", Author: "github-code-quality[bot]"}
	data, _ := json.Marshal(value.Map{"props": value.Map{"basePath": "/o/r/pull/1", "comment": value.Map{"databaseId": s.ID, "url": s.URL, "author": value.Map{"login": s.Author}, "automatedComment": value.Map{"id": "255328639", "source": "code_quality", "isDismissed": false, "viewerCanDismiss": true, "dismissalReason": nil, "dismissedBy": nil, "dismissalOptions": []any{value.Map{"value": "WONT_FIX"}}}}}})
	return p, s, `<script type="application/json" data-target="react-partial.embeddedData">` + string(data) + `</script>`
}

const webMeta = `<meta name="octolytics-actor-id" content="7"><meta name="user-login" content="user7"><meta name="fetch-nonce" content="secret-nonce">`

func TestAutomatedFindingUsesWebResourceAndFreshNonce(t *testing.T) {
	t.Parallel()
	for _, deferred := range []bool{false, true} {
		t.Run(fmt.Sprint(deferred), func(t *testing.T) {
			t.Parallel()
			p, s, fragment := webFixture()
			if deferred {
				fragment = strings.ReplaceAll(fragment, "/o/r/", "/O/R/")
			}
			writes := 0
			reads := 0
			client := &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "github.com" || !strings.Contains(r.Header.Get("Cookie"), "session=secret-cookie") {
					t.Fatal("host/cookie binding")
				}
				body := fragment
				if r.Method == "GET" {
					reads++
					if r.URL.Path == "/o/r/pull/1/changes" {
						body = webMeta + fragment
						if deferred {
							body = webMeta + `<review-thread-collapsible data-hidden-comment-ids="4902140698,10" data-deferred-content-url="/O/R/pull/1/threads/3278147367?rendering_on_files_tab=true">`
						}
					} else if r.URL.Path != "/O/R/pull/1/threads/3278147367" {
						t.Fatal(r.URL.Path)
					}
				} else {
					writes++
					if r.Method != "PUT" || r.URL.Path != "/o/r/pull/1/automated_review_comments/255328639/dismiss" {
						t.Fatal(r.Method, r.URL.Path)
					}
					for k, v := range map[string]string{"X-Fetch-Nonce": "secret-nonce", "GitHub-Verified-Fetch": "true", "GitHub-Is-React": "true", "X-Requested-With": "XMLHttpRequest", "Content-Type": "application/json"} {
						if r.Header.Get(k) != v {
							t.Fatal(k)
						}
					}
					raw, _ := io.ReadAll(r.Body)
					data, err := value.Object(raw)
					if err != nil || !value.Equal(data, value.Map{"reason": "WONT_FIX", "resolution_note": "Contract is intentional."}) {
						t.Fatal(data, err)
					}
					body = `{}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
			})}
			w := &WebSession{Host: "github.com", Cookie: "session=secret-cookie", Client: client}
			state, err := w.Inspect(context.Background(), p, s)
			if err != nil || state["automated_id"] != "255328639" {
				t.Fatal(state, err)
			}
			if strings.Contains(fmt.Sprint(state), "secret") {
				t.Fatal("secret retained")
			}
			if err = w.Dismiss(context.Background(), p, s, state, "WONT_FIX", "Contract is intentional."); err != nil {
				t.Fatal(err)
			}
			if writes != 1 || reads < 2 {
				t.Fatal(writes, reads)
			}
		})
	}
}
func TestAutomatedFindingFailsClosed(t *testing.T) {
	t.Parallel()
	p, s, fragment := webFixture()
	for _, test := range []struct {
		name, page string
		status     int
	}{
		{"expired", fragment, 200}, {"redirect", "", 302}, {"wrong-source", webMeta + strings.ReplaceAll(fragment, s.URL, p.URL+"#discussion_r1"), 200},
		{"ambiguous", webMeta + fragment + fragment, 200}, {"cross-origin", webMeta + `<review-thread-collapsible data-hidden-comment-ids="4902140698" data-deferred-content-url="https://evil.test/o/r/pull/1/threads/1">`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			w := &WebSession{Host: "github.com", Cookie: "session=secret-cookie", Client: &http.Client{Transport: webTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "github.com" {
					t.Fatal("credential escaped")
				}
				return &http.Response{StatusCode: test.status, Header: http.Header{"Location": []string{"https://evil.test"}}, Body: io.NopCloser(strings.NewReader(test.page))}, nil
			})}}
			_, err := w.Inspect(context.Background(), p, s)
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatal(calls)
			}
		})
	}
}
