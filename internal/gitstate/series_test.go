package gitstate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNumstatHandlesRenameBinaryAndHostileNames(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	issues, err := MessageLines("short\r\n\r\n"+strings.Repeat("界", 81)+"\u2028ok", "draft", 80)
	if err != nil || len(issues) != 1 || issues[0] != "draft: line 3 has 81 characters (maximum 80)" {
		t.Fatal(issues, err)
	}
}
func TestSeriesAndFinalDiffIgnoreCommitChurn(t *testing.T) {
	t.Parallel()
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

func seriesFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(context.Background(), dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--quiet")
	git("branch", "-M", "main")
	git("config", "user.name", "Fixture Author")
	git("config", "user.email", "fixture@example.invalid")
	git("commit", "--quiet", "--allow-empty", "-m", "Base")
	return dir, git
}

func TestSeriesPinsUTF8DespiteLogOutputEncoding(t *testing.T) {
	t.Parallel()
	dir, git := seriesFixture(t)
	base := git("rev-parse", "HEAD")
	git("config", "user.name", "René")
	git("commit", "--quiet", "--allow-empty", "-m", "Café\n\nRésumé")
	original, err := Series(context.Background(), dir, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	git("config", "i18n.logOutputEncoding", "ISO-8859-1")
	captured, err := Series(context.Background(), dir, base, "HEAD")
	if err != nil || !value.Equal(original, captured) {
		t.Fatal("capture changed with Git output encoding", captured, err)
	}
	commit := value.Obj(value.List(captured["commits"])[0])
	if commit["message"] != "Café\n\nRésumé\n" || value.Obj(commit["author"])["name"] != "René" {
		t.Fatal("lost UTF-8 commit metadata", commit)
	}
	if _, err := MessageLines(value.String(commit["message"]), "commit", 80); err != nil {
		t.Fatal(err)
	}
}

func TestPhysicalGitErrorsNameOperation(t *testing.T) {
	t.Parallel()
	dir, _ := seriesFixture(t)
	_, err := Resolve(context.Background(), dir, "missing-ref", "commit")
	var exit *exec.ExitError
	if err == nil || !strings.Contains(err.Error(), "rev-parse") || !errors.As(err, &exit) {
		t.Fatalf("missing Git operation or original process error: %v", err)
	}
}

func TestSeriesAndDiffIgnoreReplacementObjects(t *testing.T) {
	t.Parallel()
	dir, git := seriesFixture(t)
	base := git("rev-parse", "HEAD")
	file := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(file, []byte("reviewed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "source.txt")
	git("commit", "--quiet", "-m", "Reviewed tree")
	head := git("rev-parse", "HEAD")
	original, err := Series(context.Background(), dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed\nextra\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "source.txt")
	git("commit", "--quiet", "-m", "Changed tree")
	candidate := git("rev-parse", "HEAD")
	git("replace", candidate, head)
	captured, err := Series(context.Background(), dir, base, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRewrite(original, captured); err == nil {
		t.Fatal("replacement hid the candidate's changed physical tree")
	}
	last := value.Obj(value.List(captured["commits"])[1])
	if last["tree"] != captured["tree"] || last["message"] != "Changed tree\n" {
		t.Fatal("replacement changed captured commit metadata", captured)
	}
	if added, err := AddedLines(context.Background(), dir, head, candidate); err != nil || added != 2 {
		t.Fatal("replacement hid physical diff", added, err)
	}
}

func TestSeriesRejectsShallowMergeSideDespiteBaseAncestry(t *testing.T) {
	t.Parallel()
	dir, git := seriesFixture(t)
	base := git("rev-parse", "HEAD")
	git("commit", "--quiet", "--allow-empty", "-m", "Main")
	git("checkout", "--quiet", "-b", "side", base)
	git("commit", "--quiet", "--allow-empty", "-m", "Hidden side parent")
	hidden := git("rev-parse", "HEAD")
	git("commit", "--quiet", "--allow-empty", "-m", "Shallow side tip")
	boundary := git("rev-parse", "HEAD")
	git("checkout", "--quiet", "main")
	git("merge", "--quiet", "--no-ff", "side", "-m", "Merge side")
	if _, err := Series(context.Background(), dir, base, "HEAD"); err != nil {
		t.Fatal("complete merge was rejected", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "shallow"), []byte(boundary+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("merge-base", "--is-ancestor", base, "HEAD")
	if strings.Contains(git("rev-list", base+"..HEAD"), hidden) {
		t.Fatal("fixture did not truncate merge-side history")
	}
	if _, err := Series(context.Background(), dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), "non-shallow") {
		t.Fatal("incomplete merge-side history accepted", err)
	}
}

func TestCheckMessages(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := t.Context()
	git := func(args ...string) string {
		t.Helper()
		raw, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "fixture@example.invalid")
	git("config", "commit.gpgsign", "false")
	commit := func(msg string) string {
		git("commit", "--allow-empty", "-q", "-m", msg)
		return git("rev-parse", "HEAD")
	}
	base := commit("excluded long line")
	one := commit("short\n\n界界界界界界")
	two := commit("second")
	n, err := CheckMessages(ctx, dir, "", base, 5)
	if n != 2 || err == nil || err.Error() != one[:12]+": line 3 has 6 characters (maximum 5)\n"+two[:12]+": line 1 has 6 characters (maximum 5)" {
		t.Fatal(n, err)
	}
	if n, err = CheckMessages(ctx, dir, "", base, 6); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	git("checkout", "-q", "--detach", one)
	for _, ref := range []string{two, one, "--all", ""} {
		if _, err := CheckMessages(ctx, dir, "", ref, 80); err == nil {
			t.Fatal("accepted invalid base", ref)
		}
	}
}
