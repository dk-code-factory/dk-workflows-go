package publication

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFeedbackPermissionsAreIndependentAndCurrent(t *testing.T) {
	t.Parallel()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	path, err := loader.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	writePermissions := func(reply, resolve bool) {
		t.Helper()
		if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-fix": value.Map{"options": value.Map{"permissions": value.Map{"reply_to_feedback": reply, "resolve_threads": resolve}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	writePermissions(true, false)
	authorize := ConfigAuthorization(loader, "dk-workflows:dk-pr-fix", "github.com/o/r", "", nil)
	for _, kind := range []string{"reply-comment", "reply-inline"} {
		if err := authorize(context.Background(), kind, nil); err != nil {
			t.Fatal(kind, err)
		}
	}
	if err := authorize(context.Background(), "resolve-thread", nil); err == nil || !strings.Contains(err.Error(), "resolve_threads") {
		t.Fatal("reply permission granted resolution", err)
	}
	writePermissions(false, true)
	if err := authorize(context.Background(), "resolve-thread", nil); err != nil {
		t.Fatal(err)
	}
	if err := authorize(context.Background(), "reply-inline", nil); err == nil || !strings.Contains(err.Error(), "reply_to_feedback") {
		t.Fatal("delivered authorizer ignored changed permissions", err)
	}
}
