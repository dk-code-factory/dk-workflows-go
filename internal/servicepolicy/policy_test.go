package servicepolicy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const repo = "github.com/o/client-go"

func document(row string) []byte {
	return []byte(`{"version":1,"repositories":{"o/client-*":{` + row + `}}}`)
}
func fixture(t *testing.T, row string) (Gate, Source) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Source{Path: filepath.Join(dir, "policy.json")}
	if err := os.WriteFile(s.Path, document(row), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := s.Admit(repo, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return g, s
}

func TestOperatorPresets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		profile                string
		edit, review, initiate bool
		merge, release         string
	}{
		{"observe", false, false, false, "disabled", "disabled"},
		{"assisted", true, false, false, "disabled", "disabled"},
		{"developer", true, true, false, "owner_approval", "prepare"},
		{"autonomous", true, true, true, "owner_approval", "prepare"},
	} {
		g, _ := fixture(t, `"profile":"`+tc.profile+`"`)
		p, err := g.Current()
		if err != nil || p.Permissions["edit_code"] != tc.edit || p.Permissions["post_review"] != tc.review || p.Intake["initiate_improvements"] != tc.initiate || p.Merge != tc.merge || p.Releases != tc.release || p.Permissions["approve_prs"] || p.Permissions["approve_fork_ci"] {
			t.Fatal(p, err)
		}
		if (g.Intake("issue", []string{"bot:implement"}) == nil) != tc.review || g.Intake("issue", []string{"bot:implement now"}) == nil || g.Intake("requested", nil) != nil {
			t.Fatal(tc.profile)
		}
	}
	for _, key := range actions {
		for _, enabled := range []bool{false, true} {
			p, err := resolve(document(fmt.Sprintf(`"profile":"observe","permissions":{"%s":%t}`, key, enabled)), repo)
			if err != nil || p.Permissions[key] != enabled {
				t.Fatal(key, err)
			}
			for k, v := range p.Permissions {
				if k != key && v {
					t.Fatal("coupled override", key, k)
				}
			}
		}
	}
}

func TestOperatorPolicySelection(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"version":1,"repositories":{"o/cl*":{"profile":"autonomous"},"o/client-*":{"profile":"assisted"},"o/client-go":{"profile":"observe"}}}`)
	for name, want := range map[string]string{repo: "observe", "github.com/o/client-java": "assisted", "github.com/o/cli": "autonomous"} {
		p, err := resolve(raw, name)
		if err != nil || p.Profile != want {
			t.Fatal(name, p, err)
		}
	}
	for _, name := range []string{"o/client-go", "github.com/e/client-go", "github.com/o/client-../foo", "github.com/o/client-go.git", "github.com/o/client-GO", "github.com/o/client-go#1"} {
		if _, err := resolve(raw, name); err == nil {
			t.Fatal(name)
		}
	}
	for _, row := range []string{`"profile":"unknown"`, `"profile":"observe","Profile":"developer"`, `"profile":"observe","prof\u0069le":"developer"`, `"profile":"observe","permissions":{"edit_code":"true"}`, `"profile":"observe","permissions":{"typo":true}`, `"profile":"observe","intake":null`, `"profile":"observe","merge":{"mode":"automatic"}`, `"profile":"observe","releases":{"mode":"owner_approval"}`, `"profile":"observe","permissions":[]`} {
		if _, err := resolve(document(row), repo); err == nil {
			t.Fatal(row)
		}
	}
	for _, doc := range []string{`{"version":2,"repositories":{"o/client-*":{"profile":"developer"}}}`, `{"version":1,"repositories":{"*/client-go":{"profile":"developer"}}}`, `{"version":1,"repositories":{"o/client-go":{"profile":"developer"},"o/unrelated":{"bad":true}}}`} {
		if _, err := resolve([]byte(doc), repo); err == nil {
			t.Fatal(doc)
		}
	}
}

func TestOperatorRevocation(t *testing.T) {
	t.Parallel()
	g, s := fixture(t, `"profile":"assisted"`)
	if _, err := s.Admit(repo, filepath.Dir(s.Path)); err == nil {
		t.Fatal("checkout supplied policy")
	}
	ctx := g.Bind(t.Context())
	if Local(ctx, "apply") != nil || Check(ctx, "github.com/o/client-java", "edit_code") == nil || Local(ctx, "ready") == nil {
		t.Fatal("authority mismatch")
	}
	p, _ := g.Current()
	p.Permissions["approve_prs"] = true
	if Check(ctx, repo, "approve_prs") == nil {
		t.Fatal("mutated snapshot expanded authority")
	}
	for _, profile := range []string{"observe", "autonomous"} {
		if err := os.WriteFile(s.Path, document(`"profile":"`+profile+`"`), 0600); err != nil {
			t.Fatal(err)
		}
		if Local(context.WithoutCancel(ctx), "apply") == nil || g.Intake("requested", nil) == nil {
			t.Fatal("stale grant", profile)
		}
	}
	original := s.Path + ".saved"
	if err := os.Rename(s.Path, original); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Current(); err == nil {
		t.Fatal("missing policy")
	}
	if err := os.Symlink(original, s.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(repo); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestOperatorPublication(t *testing.T) {
	t.Parallel()
	g, _ := fixture(t, `"profile":"developer","intake":{"issues":"labeled","issue_label":"accepted","requested":false},"merge":{"mode":"explicit","method":"squash"},"releases":{"mode":"automatic"}`)
	ctx := g.Bind(t.Context())
	if g.Intake("issue", []string{"accepted"}) != nil || g.Intake("requested", nil) == nil || g.Release("automatic") != nil || g.Release("explicit") == nil || g.Merge("owner_approval", "squash") == nil {
		t.Fatal("route mismatch")
	}
	for kind, allowed := range map[string]bool{"ci-approve": false, "post-review": false, "merge-pr": true, "ci-repair-push": true, "edit-pr": true, "unknown": false} {
		req := value.Map{"kind": kind, "target": "https://" + repo + "/pull/2", "approved": value.Map{"method": "squash", "event": "APPROVE", "permissions": value.Map{"approve_prs": true}, "profile": "autonomous"}}
		if (Dispatch(ctx, req) == nil) != allowed {
			t.Fatal(kind)
		}
		req["target"] = "https://github.com/o/client-java/pull/2"
		if Dispatch(ctx, req) == nil {
			t.Fatal("wrong repository", kind)
		}
	}
	for _, mode := range []string{"disabled", "explicit", "owner_approval", "repository_rules"} {
		gate, _ := fixture(t, `"profile":"observe","merge":{"mode":"`+mode+`","method":"merge"}`)
		if (gate.Merge(mode, "merge") == nil) != (mode != "disabled") || gate.Merge(mode, "squash") == nil {
			t.Fatal(mode)
		}
	}
	for _, mode := range []string{"disabled", "prepare", "explicit", "automatic"} {
		gate, _ := fixture(t, `"profile":"observe","releases":{"mode":"`+mode+`"}`)
		if (gate.Release(mode) == nil) != (mode != "disabled") || gate.Release("invented") == nil {
			t.Fatal(mode)
		}
	}
}

func TestIndependentIntake(t *testing.T) {
	t.Parallel()
	g, _ := fixture(t, `"profile":"assisted","intake":{"requested":false,"issues":"labeled","issue_label":"accepted","owned_prs":true}`)
	if g.CheckIntake() == nil {
		t.Fatal("direct request enabled")
	}
	if _, err := g.ForEvent("incoming_prs", nil); err == nil {
		t.Fatal("unselected event enabled")
	}
	labels := []string{"accepted"}
	event, err := g.ForEvent("issue", labels)
	if err != nil {
		t.Fatal(err)
	}
	labels[0] = "changed"
	if event.CheckIntake() != nil || g.CheckIntake() == nil {
		t.Fatal("intake was not isolated")
	}
	if _, err := g.ForEvent("owned_prs", nil); err != nil {
		t.Fatal(err)
	}
}

func TestLimitsAreOperatorBound(t *testing.T) {
	t.Parallel()
	old, s := fixture(t, `"profile":"developer"`)
	save := func(global string) {
		if err := os.WriteFile(s.Path, []byte(`{"version":1,"limits":`+global+`,"repositories":{"o/client-*":{"profile":"developer","limits":{"daily_attempts":9,"workflow_attempts":0}}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{`{}`, `{"daily_attempts":-1}`, `{"consecutive_failures":2}`, `{"provider_concurrency":0}`, `{"daily_attempts":1.5}`, `{"workflow_attempts":1}`} {
		save(bad)
		if s.Validate() == nil {
			t.Fatal(bad)
		}
	}
	save(`{"daily_attempts":20,"provider_concurrency":2,"consecutive_failures":3,"cooldown_seconds":90}`)
	if _, err := old.Current(); err == nil {
		t.Fatal("stale policy")
	}
	p, err := s.Load(repo)
	if err != nil || p.Limits == nil || *p.Limits.Daily != 20 || *p.Limits.Repository != 9 || *p.Limits.Workflow != 0 || p.Limits.Concurrent != 2 || p.Limits.Failures != 3 || p.Limits.Cooldown != 90 {
		t.Fatal(p, err)
	}
}
