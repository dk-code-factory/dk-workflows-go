package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AutomatedComments is GitHub's web-only automated-review-comment resource.
// Its ID is distinct from both the REST comment ID and the review/thread ID.
type AutomatedComments interface {
	Inspect(context.Context, Pull, Suggestion) (value.Map, error)
	Dismiss(context.Context, Pull, Suggestion, value.Map, string, string) error
}

// WebSession uses an explicitly supplied web cookie, never the gh OAuth token or
// an automatically extracted browser credential. Secrets/nonces stay in memory.
type WebSession struct {
	Host    string
	Cookie  string `json:"-"`
	Client  *http.Client
	once    sync.Once
	client  *http.Client
	initErr error
}

func WebSessionFromEnvironment() AutomatedComments {
	cookie := os.Getenv("DK_WORKFLOWS_GITHUB_WEB_COOKIE")
	if cookie == "" {
		return nil
	}
	host := os.Getenv("DK_WORKFLOWS_GITHUB_WEB_HOST")
	if host == "" {
		host = "github.com"
	}
	return &WebSession{Host: host, Cookie: cookie}
}

func (w *WebSession) initialize() {
	if !remoteHost.MatchString(w.Host) || !value.Text(w.Cookie) || strings.ContainsAny(w.Cookie, "\r\n") {
		w.initErr = errors.New("valid host-bound GitHub web session required")
		return
	}
	jar, _ := cookiejar.New(nil)
	u := &url.URL{Scheme: "https", Host: w.Host, Path: "/"}
	request := &http.Request{Header: http.Header{"Cookie": []string{w.Cookie}}}
	cookies := request.Cookies()
	if len(cookies) == 0 {
		w.initErr = errors.New("GitHub web session cookie required")
		return
	}
	for _, cookie := range cookies {
		cookie.Path, cookie.Secure = "/", true
	}
	jar.SetCookies(u, cookies)
	client := http.Client{Timeout: 30 * time.Second}
	if w.Client != nil {
		client = *w.Client
	}
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	w.client = &client
}

func (w *WebSession) request(ctx context.Context, p Pull, method, path, nonce string, fields value.Map) ([]byte, error) {
	w.once.Do(w.initialize)
	if w.initErr != nil {
		return nil, w.initErr
	}
	pr, err := url.Parse(p.URL)
	if err != nil || pr.Scheme != "https" || pr.Host != w.Host || p.Host != w.Host || pr.User != nil || pr.RawQuery != "" || pr.Fragment != "" || !strings.EqualFold(pr.Path, "/"+p.Repository+"/pull/"+strconv.Itoa(p.Number)) {
		return nil, errors.New("web session host or PR identity mismatch")
	}
	u, err := url.Parse(path)
	if err != nil || u.IsAbs() || u.Host != "" || u.Fragment != "" || !strings.HasPrefix(strings.ToLower(u.Path), strings.ToLower(pr.Path)+"/") {
		return nil, errors.New("web request must stay within the selected PR")
	}
	var body io.Reader
	if fields != nil {
		data, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://"+w.Host+path, body)
	if err != nil {
		return nil, errors.New("invalid GitHub web request")
	}
	request.Header.Set("Accept", "text/html")
	if method != "GET" {
		if nonce == "" {
			return nil, errors.New("fresh GitHub fetch nonce required")
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("GitHub-Verified-Fetch", "true")
		request.Header.Set("GitHub-Is-React", "true")
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
		request.Header.Set("X-Fetch-Nonce", nonce)
		request.Header.Set("Origin", "https://"+w.Host)
		request.Header.Set("Referer", p.URL+"/changes")
	}
	response, err := w.client.Do(request)
	if err != nil {
		return nil, errors.New("GitHub web request failed; restore session/access and reconcile before retrying")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub web request rejected (HTTP %d); session/access may require renewal", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024+1))
	if err != nil || len(data) > 16*1024*1024 {
		return nil, errors.New("bounded GitHub web response unavailable")
	}
	return data, nil
}

var htmlAttributes = regexp.MustCompile(`([\w:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
var htmlMeta = regexp.MustCompile(`(?is)<meta\s+([^>]+)>`)
var htmlScripts = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)
var collapsedReview = regexp.MustCompile(`(?is)<review-thread-collapsible\b([^>]*)>`)
var automatedID = regexp.MustCompile(`^[1-9][0-9]*$`)

func attributes(s string) map[string]string {
	result := map[string]string{}
	for _, match := range htmlAttributes.FindAllStringSubmatch(s, -1) {
		v := match[2]
		if v == "" {
			v = match[3]
		}
		result[strings.ToLower(match[1])] = html.UnescapeString(v)
	}
	return result
}

func webMetadata(page string) map[string]string {
	result := map[string]string{}
	for _, match := range htmlMeta.FindAllStringSubmatch(page, -1) {
		a := attributes(match[1])
		result[a["name"]] = a["content"]
	}
	return result
}

func automatedState(page string, p Pull, source Suggestion) (value.Map, error) {
	var selected value.Map
	for _, match := range htmlScripts.FindAllStringSubmatch(page, -1) {
		a := attributes(match[1])
		if a["type"] != "application/json" || a["data-target"] != "react-partial.embeddedData" {
			continue
		}
		data, err := value.Object([]byte(match[2]))
		if err != nil {
			return nil, errors.New("invalid GitHub embedded comment data")
		}
		props := value.Obj(data["props"])
		comment := value.Obj(props["comment"])
		if !value.Equal(comment["databaseId"], source.ID) {
			continue
		}
		if !strings.EqualFold(value.String(props["basePath"]), "/"+p.Repository+"/pull/"+strconv.Itoa(p.Number)) || !strings.EqualFold(value.String(comment["url"]), source.URL) || value.Obj(comment["author"])["login"] != source.Author {
			return nil, errors.New("automated comment source identity changed")
		}
		automated := value.Obj(comment["automatedComment"])
		if automated == nil {
			return nil, errors.New("selected suggestion has no automated finding dismissal resource")
		}
		if selected != nil {
			return nil, errors.New("ambiguous automated comment identity")
		}
		if !automatedID.MatchString(value.String(automated["id"])) || !value.Text(automated["source"]) {
			return nil, errors.New("automated finding identity missing")
		}
		for _, key := range []string{"isDismissed", "viewerCanDismiss"} {
			if _, ok := automated[key].(bool); !ok {
				return nil, errors.New("automated finding state missing")
			}
		}
		options := []any{}
		for _, raw := range value.List(automated["dismissalOptions"]) {
			option := value.Obj(raw)["value"]
			if !value.Text(option) {
				return nil, errors.New("invalid dismissal reason option")
			}
			options = append(options, option)
		}
		selected = value.Map{"automated_id": automated["id"], "source": automated["source"], "is_dismissed": automated["isDismissed"], "viewer_can_dismiss": automated["viewerCanDismiss"], "dismissal_reason": automated["dismissalReason"], "dismissed_by": automated["dismissedBy"], "dismissal_options": options}
	}
	return selected, nil
}

func (w *WebSession) inspect(ctx context.Context, p Pull, source Suggestion) (value.Map, string, error) {
	prPath := "/" + p.Repository + "/pull/" + strconv.Itoa(p.Number)
	data, err := w.request(ctx, p, "GET", prPath+"/changes", "", nil)
	if err != nil {
		return nil, "", err
	}
	page := string(data)
	meta := webMetadata(page)
	actorID, err := strconv.Atoi(meta["octolytics-actor-id"])
	if err != nil || actorID <= 0 || !value.Text(meta["user-login"]) || !value.Text(meta["fetch-nonce"]) {
		return nil, "", errors.New("authenticated GitHub web actor and fetch nonce required; gh OAuth alone is insufficient")
	}
	state, err := automatedState(page, p, source)
	if err != nil {
		return nil, "", err
	}
	if state == nil {
		var deferred string
		for _, match := range collapsedReview.FindAllStringSubmatch(page, -1) {
			a := attributes(match[1])
			for _, id := range strings.Split(a["data-hidden-comment-ids"], ",") {
				if id == strconv.Itoa(source.ID) {
					if deferred != "" {
						return nil, "", errors.New("ambiguous deferred suggestion thread")
					}
					deferred = a["data-deferred-content-url"]
				}
			}
		}
		u, err := url.Parse(deferred)
		if err != nil {
			return nil, "", errors.New("invalid deferred suggestion thread URL")
		}
		id, ok := strings.CutPrefix(strings.ToLower(u.Path), strings.ToLower(prPath)+"/threads/")
		if !ok || !automatedID.MatchString(id) {
			return nil, "", errors.New("automated finding data unavailable for selected comment")
		}
		data, err = w.request(ctx, p, "GET", deferred, "", nil)
		if err != nil {
			return nil, "", err
		}
		state, err = automatedState(string(data), p, source)
		if err != nil {
			return nil, "", err
		}
	}
	if state == nil {
		return nil, "", errors.New("automated finding identity unavailable")
	}
	state["actor"] = value.Map{"id": actorID, "login": meta["user-login"]}
	return state, meta["fetch-nonce"], nil
}

func (w *WebSession) Inspect(ctx context.Context, p Pull, source Suggestion) (value.Map, error) {
	state, _, err := w.inspect(ctx, p, source)
	return state, err
}

func (w *WebSession) Dismiss(ctx context.Context, p Pull, source Suggestion, expected value.Map, reason, note string) error {
	current, nonce, err := w.inspect(ctx, p, source)
	if err != nil {
		return err
	}
	if !value.Equal(current, expected) || current["is_dismissed"] != false || current["viewer_can_dismiss"] != true {
		return errors.New("automated finding or web permission changed before dismissal")
	}
	allowed := false
	for _, option := range value.List(current["dismissal_options"]) {
		allowed = allowed || option == reason
	}
	if !allowed || !value.Text(note) {
		return errors.New("current dismissal reason option and explanation required")
	}
	path := "/" + p.Repository + "/pull/" + strconv.Itoa(p.Number) + "/automated_review_comments/" + value.String(current["automated_id"]) + "/dismiss"
	data, err := w.request(ctx, p, "PUT", path, nonce, value.Map{"reason": reason, "resolution_note": note})
	if err != nil {
		return err
	}
	// UI failures sometimes use a JSON error with a 2xx response. Never retain
	// that body or a request header in the journal, even on uncertain outcomes.
	if len(bytes.TrimSpace(data)) > 0 {
		parsed, err := value.Object(data)
		if err != nil || value.Text(parsed["error"]) {
			return errors.New("GitHub web dismissal response was not successful; reconcile without resending")
		}
	}
	return nil
}
