package publication

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type revokingPublisher struct {
	*publisher
	revoke func()
}

func (p revokingPublisher) Check(ctx context.Context, m value.Map, verified bool) error {
	if !verified {
		p.revoke()
	}
	return p.publisher.Check(ctx, m, verified)
}

func TestServiceRevocationAtDispatch(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: filepath.Join(dir, "policy.json")}
	save := func(profile string) {
		t.Helper()
		if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"`+profile+`"}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("developer")
	gate, err := source.Admit("github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := gate.Bind(t.Context())
	j := journal(t)
	op, err := j.Prepare(ctx, "edit-pr", "https://github.com/o/r/pull/1", value.Map{"head": "head"}, value.Map{"edit_pr": true})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	p := &publisher{ready: true, fail: true}
	if _, err := j.Execute(ctx, path, revokingPublisher{p, func() { save("observe") }}, false); err == nil || p.sends != 0 {
		t.Fatal("revocation overlooked", err, p)
	}
	save("developer")
	if _, err := j.Execute(ctx, path, p, false); err == nil || p.sends != 1 {
		t.Fatal("expected uncertain send", err, p)
	}
	save("observe")
	p.observed = true
	if _, err := j.Execute(ctx, path, p, true); err != nil || p.sends != 1 {
		t.Fatal("lost reconciliation", err, p)
	}
}
