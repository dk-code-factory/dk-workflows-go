package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestChanges(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()
	const repo = "github.com/o/r"
	source := servicepolicy.Source{Path: t.TempDir() + "/policy"}
	if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"observe"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := source.Admit(repo, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mode atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/repos/o/r/issues" || q.Get("since") != now.Add(-time.Second).Format(time.RFC3339) || q.Get("state") != "all" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("unexpected poll request")
		}
		var batch []Change
		if q.Get("page") == "1" {
			for n := 1; n <= 50; n++ {
				batch = append(batch, Change{Number: n, Updated: now, State: "open"})
			}
		} else {
			switch mode.Load() {
			case 1:
				w.WriteHeader(503)
				return
			case 2:
				w.Header().Set("Retry-After", "90")
				w.WriteHeader(429)
				return
			case 3:
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(now.Unix()+110))
				w.WriteHeader(403)
				return
			case 4:
				fmt.Fprint(w, "null")
				return
			}
			n := 51
			if mode.Load() == 5 {
				n = 1
			}
			batch = []Change{{Number: n, Updated: now, Pull: &struct{}{}, State: "closed"}}
		}
		if err := json.NewEncoder(w).Encode(batch); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	id := AppIdentity{Repository: repo}
	app := App{cfg: AppConfig{Owner: "o"}, now: func() time.Time { return now }, base: server.URL, http: server.Client(), grants: map[string]*grant{gate.Digest(): {identity: id, token: "test", expiry: now.Add(time.Hour)}}}
	bound, err := app.Attach(t.Context(), repo, gate, value.MustDigest(id))
	if err != nil {
		t.Fatal(err)
	}
	for n := range 6 {
		mode.Store(int32(n))
		changes, err := app.Changes(t.Context(), bound, now.Unix())
		if n == 0 {
			if err != nil || len(changes) != 51 || changes[50].Pull == nil || changes[50].State != "closed" {
				t.Fatal(len(changes), err)
			}
		} else if err == nil || changes != nil {
			t.Fatalf("partial result for mode %d", n)
		}
		if n == 2 || n == 3 {
			var limit *RateLimit
			if !errors.As(err, &limit) || limit.Until.Unix() != now.Unix()+map[int]int64{2: 90, 3: 111}[n] {
				t.Fatal(n, err)
			}
		}
	}
}
