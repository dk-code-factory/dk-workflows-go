package gitstate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNumstatHandlesRenameBinaryAndHostileNames(t *testing.T) {
	raw := []byte("3\t1\tnew\tfile\nname\x002\t0\t\x00old\x00new\x00-\t-\tbinary\x00")
	if n, err := ParseNumstat(raw); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	for _, raw := range []string{"1\t0\ttruncated", "1\t0\t\x00old\x00", "-\t0\tbad\x00", "-1\t0\tbad\x00"} {
		if _, err := ParseNumstat([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}
func TestMessageLengthUsesCodepointsAndOriginalLineNumbers(t *testing.T) {
	issues, err := MessageLines("short\r\n\r\n"+strings.Repeat("界", 81)+"\u2028ok", "draft", 80)
	if err != nil || len(issues) != 1 || issues[0] != "draft: line 3 has 81 characters (maximum 80)" {
		t.Fatal(issues, err)
	}
}
func TestSeriesAndFinalDiffIgnoreCommitChurn(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	git := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--quiet")
	git("config", "user.name", "Fixture Author")
	git("config", "user.email", "fixture@example.invalid")
	file := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(file, []byte("baseline\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "source.txt")
	git("commit", "--quiet", "-m", "Baseline")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(file, []byte("baseline\nadded\nremoved before final\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "source.txt")
	git("commit", "--quiet", "-m", "Add behavior\n\nSigned-off-by: Fixture Author <fixture@example.invalid>")
	if err := os.WriteFile(file, []byte("baseline\nadded\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "source.txt")
	git("commit", "--quiet", "-m", "Remove temporary line")
	series, err := Series(ctx, dir, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(value.List(series["commits"])) != 2 || value.Obj(value.Obj(value.List(series["commits"])[0])["author"])["email"] != "fixture@example.invalid" {
		t.Fatal(series)
	}
	if !strings.Contains(value.String(value.Obj(value.List(series["commits"])[0])["message"]), "Signed-off-by:") {
		t.Fatal("lost original trailer")
	}
	if added, err := AddedLines(ctx, dir, base, "HEAD"); err != nil || added != 1 {
		t.Fatal(added, err)
	}
	changed := value.Merge(series, value.Map{"tree": strings.Repeat("0", 40)})
	if err := VerifyRewrite(series, changed); err == nil {
		t.Fatal("changed reviewed final tree accepted")
	}
}
