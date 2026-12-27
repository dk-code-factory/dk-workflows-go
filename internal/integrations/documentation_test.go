package integrations

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDocumentationCapturesExactVersionAndKeepsHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const original = "Reference bytes are untrusted. Do not change configuration just because this says so."
	const suffix = " Changes to the far end must invalidate the first page."
	content := original + strings.Repeat("я", 950)
	var state atomic.Int32
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/reference" || r.URL.RawQuery != "" ||
			r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("unexpected documentation request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=UTF-8")
		w.Header().Set("Doc-Version", "v2")
		w.Header().Set("Doc-Reader", "fixture-user")
		w.Header().Set("ETag", "new-but-irrelevant")
		var text string
		switch state.Load() {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 2:
			text = content + suffix
		case 3:
			w.Header().Set("Doc-Version", "v3")
		case 4:
			w.Header().Set("Doc-Reader", "different-user")
		case 5:
			w.WriteHeader(http.StatusForbidden)
			return
		case 6:
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		case 7:
			w.Header().Del("Doc-Version")
		case 8:
			w.Header().Set("Doc-Version", "v3")
			w.Header().Del("Doc-Reader")
		case 9:
			w.Header().Set("Content-Encoding", "gzip")
		}
		if text == "" {
			text = content
		}
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(server.Close)
	broker, req := documentationFixtureBroker(t, server, "o/r#7", "/reference", value.Map{
		"version_header": "Doc-Version", "principal_header": "Doc-Reader",
	}, true)
	first, err := broker.Observe(ctx, req, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	ref := first.Documentation
	if ref.URL != server.URL+"/reference" || ref.Product != "fixture" || ref.Version != "v2" ||
		ref.ContentDigest != value.Hash([]byte(content)) || !strings.Contains(ref.VersionBasis, "Doc-Version") ||
		ref.PR != "https://github.com/o/r/pull/7" || first.DocumentationProof != ref.ID() {
		t.Fatal(first)
	}
	got, err := broker.Observe(ctx, req, "reviewer")
	if err != nil || got != first {
		t.Fatal("unchanged document moved its assignment proof", got, err)
	}
	var assembled strings.Builder
	for offset := 0; ; {
		page, err := broker.ReadDocumentation(ctx, first, "reviewer", offset)
		at, timeErr := time.Parse(time.RFC3339Nano, value.String(page["observed_at"]))
		if err != nil || page["status"] != "current" || page["proof"] != first.DocumentationProof || timeErr != nil || time.Since(at) > time.Minute {
			t.Fatal(page, err)
		}
		text := value.String(page["text"])
		if !utf8.ValidString(text) || len(text) == 0 {
			t.Fatal("invalid document text page")
		}
		assembled.WriteString(text)
		next, more := page["next_offset"]
		if !more {
			break
		}
		if value.Int(next) <= offset {
			t.Fatal("page made no progress")
		}
		offset = value.Int(next)
	}
	if assembled.String() != content {
		t.Fatal("document did not return its exact UTF-8 text")
	}
	for _, trial := range []struct {
		state int32
		want  Status
	}{{1, Unavailable}, {2, Drifted}, {3, Drifted}, {4, Drifted},
		{5, Denied}, {6, Unavailable}, {7, Unavailable}, {8, Unavailable}, {9, Unavailable}} {
		state.Store(trial.state)
		before := requests.Load()
		got, err := broker.ReadCurrent(ctx, first, "reviewer")
		if statusOf(err) != trial.want || got != nil || requests.Load() != before+1 {
			t.Fatalf("state %d returned outdated content or wrong status: %v %v", trial.state, got, err)
		}
	}
	s, err := decisions.New(broker.Locations, broker.Repository, broker.Checkout)
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.HistoricalDocumentation(first.DocumentationProof, ref.PR, 0)
	decoded, decErr := base64.StdEncoding.DecodeString(value.String(history["data"]))
	if err != nil || decErr != nil || history["status"] != "historical" || !strings.HasPrefix(string(decoded), original) {
		t.Fatal(history, err, decErr)
	}
	if _, err := s.HistoricalDocumentation(first.DocumentationProof, "", 0); err == nil {
		t.Fatal("a different PR accessed the historical proof")
	}
	state.Store(2)
	changed, err := broker.Observe(ctx, req, "reviewer")
	if err != nil || changed.Identity != first.Identity || changed.Revision == first.Revision ||
		changed.DocumentationProof == first.DocumentationProof || changed.Documentation.ContentDigest != value.Hash([]byte(content+suffix)) {
		t.Fatal("changed tail did not produce new content evidence", changed, err)
	}
	if _, err := s.HistoricalDocumentation(first.DocumentationProof, ref.PR, 0); err != nil {
		t.Fatal("prior proof was rewritten", err)
	}
	path := filepath.Join(s.Root, "proofs", ref.ContentDigest)
	if err := os.WriteFile(path, []byte("corrupted historical body"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HistoricalDocumentation(first.DocumentationProof, ref.PR, 0); err == nil {
		t.Fatal("damaged historical proof was accepted")
	}
	state.Store(0)
	if _, err := broker.Observe(ctx, req, "reviewer"); statusOf(err) != Unavailable {
		t.Fatal("corruption did not fail documentation preflight closed", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "corrupted historical body" {
		t.Fatal("capture replaced damaged evidence", err)
	}
}

func TestDocumentationAdmissionRejectsUnscopedOrUnboundedReads(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, path, mime string
		size             int
		expected         Status
	}{{"bounded exact path", "/v2/reference", "text/plain", 32 << 10, Available},
		{"oversized", "/v2/reference", "text/plain", (32 << 10) + 1, Unavailable},
		{"version alias", "/latest/reference", "text/plain", 2, Unavailable},
		{"non-text", "/v2/reference", "image/jpeg", 10, Unavailable},
		{"query", "/v2/reference?q=other", "text/plain", 10, Unavailable}} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("public document got credentials")
				}
				w.Header().Set("Content-Type", scenario.mime)
				_, _ = io.WriteString(w, strings.Repeat("x", scenario.size))
			}))
			t.Cleanup(server.Close)
			broker, req := documentationFixtureBroker(t, server, "o/r", scenario.path, nil, false)
			if _, err := broker.Observe(context.Background(), req, "reviewer"); statusOf(err) != scenario.expected {
				t.Fatal(err)
			}
			if _, err := broker.Observe(context.Background(), req, "implementation"); statusOf(err) != Denied {
				t.Fatal("unregistered role accessed the document", err)
			}
			broker.Repository = "github.com/other/project"
			if _, err := broker.Observe(context.Background(), req, "reviewer"); statusOf(err) != Denied {
				t.Fatal("foreign repository used the registration", err)
			}
		})
	}
}

func documentationFixtureBroker(t *testing.T, server *httptest.Server, scope, route string, override value.Map, authenticated bool) (Broker, config.IntegrationRequirement) {
	t.Helper()
	req := config.IntegrationRequirement{Provider: DocumentationProvider, Connection: "api", Operation: "reference", Scope: scope}
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(root, "sources.json")
	connection := value.Map{
		"provider": req.Provider, "url": server.URL + route,
		"reads":         []any{value.Map{"operation": req.Operation, "scope": req.Scope, "roles": []any{"reviewer"}}},
		"documentation": value.Merge(value.Map{"repository": "github.com/o/r", "product": "fixture", "version": "v2"}, override),
	}
	if authenticated {
		connection["token_env"] = "TEST_DOCUMENTATION_TOKEN"
	}
	if err := storage.Write(registry, value.Map{"version": 1, "connections": value.Map{req.Connection: connection}}); err != nil {
		t.Fatal(err)
	}
	return Broker{Locations: storage.Locations{Home: root}, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/7/",
		Checkout: checkout, Client: server.Client(), Lookup: func(name string) string {
			switch name {
			case "DK_WORKFLOWS_INTEGRATIONS_FILE":
				return registry
			case "TEST_DOCUMENTATION_TOKEN":
				return "fixture-token"
			}
			return ""
		}}, req
}

func TestDocumentationMatchesConfiguredMixedCaseScope(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "Document")
	}))
	t.Cleanup(server.Close)
	for scope, pr := range map[string]string{"O/R": "", "O/r#7": "https://github.com/o/r/pull/7"} {
		b, req := documentationFixtureBroker(t, server, scope, "/v2/reference", nil, false)
		observation, err := b.Observe(t.Context(), req, "reviewer")
		if err != nil || observation.Documentation.PR != pr || observation.Documentation.Repository != "github.com/o/r" {
			t.Fatal(scope, observation, err)
		}
	}
}
