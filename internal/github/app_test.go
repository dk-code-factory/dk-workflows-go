package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestGitHubAppOnboarding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "app.json")
	cfg := AppConfig{AppID: 123, ClientID: "client-id", Slug: "fixture", BotID: 99, Owner: "o", InstallationID: 42, KeyFile: root + "/key"}
	if err := storage.Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); err != nil {
		t.Fatal(err)
	}
	app, err := LoadApp(path)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "github.com/o/client-go"
	source := servicepolicy.Source{Path: root + "/policy"}
	if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/client-*":{"profile":"observe"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gate, err := source.Admit(repo, dir)
	if err != nil {
		t.Fatal(err)
	}
	var issued atomic.Int32
	var mode atomic.Value
	mode.Store("")
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	app.now = func() time.Time { return time.Unix(clock.Load(), 0) }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := mode.Load().(string)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		write := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		if strings.HasPrefix(r.URL.Path, "/app") {
			parts := strings.Split(token, ".")
			if len(parts) != 3 {
				t.Error("missing JWT")
				w.WriteHeader(401)
				return
			}
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
			claims, _ := value.Object(raw)
			if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, hash[:], sig) != nil || claims["iss"] != "client-id" || int64(value.Int(claims["iat"])) != clock.Load()-60 || int64(value.Int(claims["exp"])) != clock.Load()+480 {
				t.Error("invalid App proof")
			}
		} else if !strings.HasPrefix(token, "fixture-token-") {
			t.Error("missing installation grant")
		}
		switch r.URL.Path {
		case "/app":
			if current == "redirect" {
				http.Redirect(w, r, "/unexpected", 302)
				return
			}
			if current == "unavailable" {
				http.Error(w, "fixture-token-sensitive", 503)
				return
			}
			write(value.Map{"id": 123, "client_id": "client-id", "slug": "fixture"})
		case "/app/installations/42":
			perms := permissions(servicepolicy.Policy{})
			if current == "missing" {
				delete(perms, "contents")
			}
			id := 42
			if current == "wrong installation" {
				id++
			}
			m := value.Map{"app_id": 123, "id": id, "account": value.Map{"login": "o"}, "permissions": perms}
			if current == "suspended" {
				m["suspended_at"] = "now"
			}
			write(m)
		case "/app/installations/42/access_tokens":
			var body value.Map
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("token request")
			}
			perms := value.Obj(body["permissions"])
			if body["repositories"] == nil {
				if !value.Equal(perms, value.Map{"metadata": "read"}) {
					t.Error("broad discovery")
				}
			} else if !value.Equal(body["repositories"], []string{"client-go"}) || !value.Equal(perms, permissions(servicepolicy.Policy{})) {
				t.Error("unexpected scope")
			}
			if current == "excess" {
				perms["contents"] = "write"
			}
			expires := app.now().Add(time.Hour)
			if current == "expired" {
				expires = app.now()
			}
			write(value.Map{"token": fmt.Sprintf("fixture-token-%d", issued.Add(1)), "permissions": perms, "expires_at": expires.UTC().Format(time.RFC3339)})
		case "/installation/repositories":
			if r.URL.Query().Get("per_page") == "100" {
				rows := []any{}
				if r.URL.Query().Get("page") == "1" {
					for n := range 100 {
						rows = append(rows, value.Map{"id": n + 1, "full_name": fmt.Sprintf("o/other-%d", n), "archived": false, "disabled": false})
					}
				} else {
					rows = append(rows, value.Map{"id": 101, "full_name": "o/client-future", "archived": false, "disabled": false})
				}
				write(value.Map{"total_count": 101, "repositories": rows})
				return
			}
			id := 14
			if current == "replacement" {
				id++
			}
			n := 1
			if current == "broad" {
				n++
			}
			write(value.Map{"total_count": n, "repositories": []any{value.Map{"id": id, "full_name": "o/client-go", "archived": false, "disabled": false}}})
		case "/users/fixture[bot]":
			id := 99
			if current == "wrong bot" {
				id++
			}
			write(value.Map{"id": id, "login": "fixture[bot]", "type": "Bot"})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	app.base = server.URL
	app.http.Transport = server.Client().Transport
	if _, err := app.Attach(ctx, repo, gate, ""); err == nil || issued.Load() != 0 {
		t.Fatal("unenrolled access")
	}
	if _, err := app.Verify(ctx, repo, root, gate); err == nil {
		t.Fatal("checkout key accepted")
	}
	identity, err := app.Verify(ctx, repo, dir, gate)
	if err != nil || identity.RepositoryID != 14 || identity.BotID != 99 {
		t.Fatal(identity, err)
	}
	pin := value.MustDigest(identity)
	authorized, err := app.Attach(ctx, repo, gate, pin)
	if err != nil {
		t.Fatal(err)
	}
	bound := authorized.Bind(ctx)
	cli := CLI{Host: "github.com", Directory: dir}
	if id, err := CurrentAccount(bound, cli); err != nil || id != 99 {
		t.Fatal(id, err)
	}
	if _, err := CurrentAccount(gate.Bind(ctx), cli); err == nil {
		t.Fatal("ambient account fallback")
	}
	if _, err := app.Attach(ctx, repo, gate, "wrong"); err == nil {
		t.Fatal("pin bypass")
	}
	for _, route := range []string{"repos/o/client-go-other", "repos/o/client-go/%2e%2e/other", "https://github.com/o/client-go", "user/repos"} {
		if _, _, err := cli.appEnvironment(bound, "GET", route); err == nil {
			t.Fatal(route)
		}
	}
	if _, err := authorized.Installation().GitEnvironment(bound, "https://github.com/o/client-go.git", true); err == nil {
		t.Fatal("read-only push")
	}
	if _, err := authorized.Installation().GitEnvironment(bound, "https://github.com/o/other.git", false); err == nil {
		t.Fatal("foreign repository")
	}
	clock.Add(59 * 60)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			env, _, err := cli.appEnvironment(bound, "GET", "repos/o/client-go/pulls")
			if err != nil || !strings.Contains(strings.Join(env, "\n"), "GH_TOKEN=fixture-token-2") {
				t.Error("token renewal failed", err)
			}
		})
	}
	wg.Wait()
	if issued.Load() != 2 {
		t.Fatal("duplicate renewal")
	}
	found, err := app.Discover(ctx, source)
	if err != nil || !value.Equal(found, []string{"github.com/o/client-future"}) {
		t.Fatal(found, err)
	}
	for _, failure := range []string{"redirect", "unavailable", "suspended", "wrong installation", "missing", "excess", "expired", "broad", "wrong bot"} {
		mode.Store(failure)
		if _, err := app.Verify(ctx, repo, dir, gate); err == nil || strings.Contains(err.Error(), "fixture-token") {
			t.Fatal(failure, err)
		}
	}
	mode.Store("replacement")
	clock.Add(3600)
	if _, err := CurrentAccount(bound, cli); err == nil {
		t.Fatal("replacement accepted")
	}
	if err := os.Chmod(cfg.KeyFile, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadApp(path); err == nil {
		t.Fatal("public key file accepted")
	}
}

func TestInstallationReadIsolation(t *testing.T) {
	t.Parallel()
	if env, actor, err := (CLI{Host: "github.com"}).appEnvironment(context.Background(), "GET", "user"); err != nil || actor != nil || env != nil {
		t.Fatal("interactive transport changed")
	}
}
