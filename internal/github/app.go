package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type AppConfig struct {
	AppID          int    `json:"app_id"`
	ClientID       string `json:"client_id"`
	Slug           string `json:"slug"`
	BotID          int    `json:"bot_id"`
	Owner          string `json:"owner"`
	InstallationID int    `json:"installation_id"`
	KeyFile        string `json:"key_file"`
}

type App struct {
	cfg        AppConfig
	path, base string
	http       *http.Client
	now        func() time.Time
	mu         sync.Mutex
	grants     map[string]*grant
}

type AppIdentity struct {
	AppID          int    `json:"app_id"`
	BotID          int    `json:"bot_id"`
	InstallationID int    `json:"installation_id"`
	RepositoryID   int    `json:"repository_id"`
	Repository     string `json:"repository"`
}
type grant struct {
	identity    AppIdentity
	token       string
	expiry      time.Time
	permissions value.Map
}

var appName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var appRepo = regexp.MustCompile(`^[a-z0-9_.-]+$`)

func appFile(path string, key bool) ([]byte, error) {
	dir := filepath.Dir(path)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || real != dir {
		return nil, errors.New("canonical private App file required")
	}
	raw, mode, err := storage.ReadRegular(path, 64<<10)
	if err != nil || mode&0022 != 0 || key && mode&0077 != 0 {
		return nil, errors.New("unsafe or unreadable GitHub App file")
	}
	return raw, nil
}
func LoadApp(path string) (*App, error) {
	raw, err := appFile(path, false)
	if err != nil {
		return nil, err
	}
	var c AppConfig
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if jsonunicode.Validate(raw) != nil || d.Decode(&c) != nil || !appName.MatchString(c.Slug) || !appName.MatchString(c.Owner) || c.AppID <= 0 || c.BotID <= 0 || c.InstallationID <= 0 || c.ClientID == "" {
		return nil, errors.New("invalid GitHub App settings")
	}
	a := &App{path: path, cfg: c, base: "https://api.github.com", now: time.Now, grants: map[string]*grant{}, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if _, err := a.jwt(); err != nil {
		return nil, err
	}
	return a, nil
}
func (a *App) jwt() (string, error) {
	raw, err := appFile(a.cfg.KeyFile, true)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return "", errors.New("GitHub App private key required")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, e := x509.ParsePKCS8PrivateKey(block.Bytes)
		if e != nil {
			return "", errors.New("invalid GitHub App key")
		}
		key, _ = parsed.(*rsa.PrivateKey)
	}
	if key == nil || key.N.BitLen() < 2048 {
		return "", errors.New("GitHub App requires an RSA private key of at least 2048 bits")
	}
	now := a.now()
	claims, _ := json.Marshal(value.Map{"iss": a.cfg.ClientID, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix()})
	enc := base64.RawURLEncoding.EncodeToString
	input := enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(claims)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return input + "." + enc(sig), nil
}

// Authentication exchanges never enter native result logs or mutation journals.
func (a *App) request(ctx context.Context, token, path string, body value.Map) (value.Map, error) {
	raw, err := a.response(ctx, token, path, body)
	if err != nil {
		return nil, err
	}
	m, err := value.Object(raw)
	if err != nil {
		return nil, errors.New("invalid GitHub App response")
	}
	return m, nil
}

func (a *App) response(ctx context.Context, token, path string, body value.Map) ([]byte, error) {
	method := "GET"
	var payload []byte
	if body != nil {
		method = "POST"
		payload, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid App endpoint")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(req)
	if err != nil {
		return nil, errors.New("GitHub App transport unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode == 429 || res.StatusCode == 403 {
		return nil, rateLimit(a.now(), res.Header)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub App access failed (HTTP %d)", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 || jsonunicode.Validate(raw) != nil {
		return nil, errors.New("incomplete GitHub App response")
	}
	return raw, nil
}

func permissions(p servicepolicy.Policy) value.Map {
	out := value.Map{"metadata": "read", "contents": "read", "issues": "read", "pull_requests": "read", "checks": "read", "statuses": "read", "actions": "read"}
	for key, flags := range map[string][]string{
		"contents":      {"push_commits"},
		"issues":        {"create_issues", "edit_issues"},
		"pull_requests": {"create_prs", "edit_pr", "mark_ready", "respond_to_feedback", "resolve_threads", "request_reviews", "post_review", "approve_prs"},
		"actions":       {"approve_fork_ci", "rerun_ci", "release_preview"},
	} {
		for _, flag := range flags {
			if p.Permissions[flag] {
				out[key] = "write"
			}
		}
	}
	if p.Releases == "automatic" || p.Releases == "explicit" {
		out["actions"] = "write"
		out["environments"] = "read"
	}
	if p.Merge == "explicit" || p.Merge == "repository_rules" || p.Merge == "owner_approval" || p.Releases == "automatic" || p.Releases == "explicit" {
		out["contents"] = "write"
	}
	return out
}

func (a *App) mint(ctx context.Context, name string, want value.Map) (*grant, error) {
	jwt, err := a.jwt()
	if err != nil {
		return nil, err
	}
	c := a.cfg
	app, err := a.request(ctx, jwt, "/app", nil)
	if err != nil {
		return nil, err
	}
	if value.Int(app["id"]) != c.AppID || app["slug"] != c.Slug || app["client_id"] != nil && app["client_id"] != c.ClientID {
		return nil, errors.New("GitHub App identity mismatch")
	}
	route := fmt.Sprintf("/app/installations/%d", c.InstallationID)
	installation, err := a.request(ctx, jwt, route, nil)
	if err != nil {
		return nil, err
	}
	if value.Int(installation["id"]) != c.InstallationID || value.Int(installation["app_id"]) != c.AppID || !strings.EqualFold(value.String(value.Obj(installation["account"])["login"]), c.Owner) || installation["suspended_at"] != nil {
		return nil, errors.New("wrong or suspended installation")
	}
	for key, required := range want {
		have := value.Obj(installation["permissions"])[key]
		if have != required && have != "write" {
			return nil, fmt.Errorf("installation lacks %s %s permission", key, required)
		}
	}
	body := value.Map{"permissions": want}
	if name != "" {
		body["repositories"] = []string{name}
	}
	issued, err := a.request(ctx, jwt, route+"/access_tokens", body)
	if err != nil {
		return nil, err
	}
	end, err := time.Parse(time.RFC3339, value.String(issued["expires_at"]))
	token := value.String(issued["token"])
	if err != nil || end.Before(a.now().Add(2*time.Minute)) || end.After(a.now().Add(65*time.Minute)) || token == "" || strings.ContainsAny(token, " \t\n\r\x00") || !value.Equal(issued["permissions"], want) {
		return nil, errors.New("invalid installation token scope or lifetime")
	}
	g := &grant{token: token, expiry: end, permissions: want}
	if name == "" {
		return g, nil
	}
	listing, err := a.request(ctx, token, "/installation/repositories?per_page=2", nil)
	if err != nil {
		return nil, err
	}
	repos := value.List(listing["repositories"])
	if len(repos) != 1 || value.Int(listing["total_count"]) != 1 {
		return nil, errors.New("expected a single repository token")
	}
	repo := value.Obj(repos[0])
	id := value.Int(repo["id"])
	full := c.Owner + "/" + name
	if id <= 0 || !strings.EqualFold(value.String(repo["full_name"]), full) || repo["archived"] != false || repo["disabled"] != false {
		return nil, errors.New("installation repository unavailable")
	}
	bot, err := a.request(ctx, token, "/users/"+c.Slug+"%5Bbot%5D", nil)
	if err != nil {
		return nil, err
	}
	if value.Int(bot["id"]) != c.BotID || bot["login"] != c.Slug+"[bot]" || bot["type"] != "Bot" {
		return nil, errors.New("installation bot identity mismatch")
	}
	g.identity = AppIdentity{c.AppID, c.BotID, c.InstallationID, id, "github.com/" + full}
	return g, nil
}

func (a *App) access(ctx context.Context, repo string, gate servicepolicy.Gate, refresh bool) (*grant, error) {
	name, ok := strings.CutPrefix(repo, "github.com/"+a.cfg.Owner+"/")
	if !ok || !appRepo.MatchString(name) || name == "." || name == ".." {
		return nil, errors.New("repository outside installation")
	}
	if err := servicepolicy.Check(gate.Bind(ctx), repo); err != nil {
		return nil, err
	}
	p, err := gate.Current()
	if err != nil {
		return nil, err
	}
	want := permissions(p)
	key := gate.Digest()
	a.mu.Lock()
	defer a.mu.Unlock()
	if g := a.grants[key]; !refresh && g != nil && g.expiry.After(a.now().Add(2*time.Minute)) {
		return g, nil
	}
	delete(a.grants, key)
	g, err := a.mint(ctx, name, want)
	if err != nil {
		return nil, err
	}
	if _, err := gate.Current(); err != nil {
		return nil, err
	}
	a.grants[key] = g
	return g, nil
}

func (a *App) Verify(ctx context.Context, repo, dir string, gate servicepolicy.Gate) (AppIdentity, error) {
	for _, path := range []string{a.path, a.cfg.KeyFile} {
		if err := storage.OutsideCheckout(path, dir); err != nil {
			return AppIdentity{}, err
		}
	}
	g, err := a.access(ctx, repo, gate, true)
	if err != nil {
		return AppIdentity{}, err
	}
	return g.identity, nil
}

// Discover only lists installation metadata. It cannot activate a checkout.
func (a *App) Discover(ctx context.Context, source servicepolicy.Source) ([]string, error) {
	if err := source.Validate(); err != nil {
		return nil, err
	}
	g, err := a.mint(ctx, "", value.Map{"metadata": "read"})
	if err != nil {
		return nil, err
	}
	out := []string{}
	total := -1
	seen := map[int]bool{}
	for page := 1; page <= 10000; page++ {
		listing, err := a.request(ctx, g.token, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), nil)
		if err != nil {
			return nil, err
		}
		n := value.Int(listing["total_count"])
		rows := value.List(listing["repositories"])
		if !value.Equal(listing["total_count"], n) || n < 0 || total >= 0 && total != n || rows == nil {
			return nil, errors.New("unstable installation listing")
		}
		total = n
		for _, item := range rows {
			repo := value.Obj(item)
			id := value.Int(repo["id"])
			name := strings.ToLower(value.String(repo["full_name"]))
			if id <= 0 || seen[id] || !strings.HasPrefix(name, a.cfg.Owner+"/") {
				return nil, errors.New("invalid installation repository page")
			}
			seen[id] = true
			key := "github.com/" + name
			if _, err := source.Load(key); err == nil && repo["archived"] == false && repo["disabled"] == false {
				out = append(out, key)
			}
		}
		if len(seen) == total {
			return out, nil
		}
		if len(rows) != 100 || len(seen) > total {
			break
		}
	}
	return nil, errors.New("incomplete installation listing")
}
