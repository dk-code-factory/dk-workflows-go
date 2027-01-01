package scheduler

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestOfflineRestore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	loc := storage.Locations{Home: root + "/original"}
	q, err := Open(ctx, loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	j := submit(t, q, spec("retain"))
	if err = q.Mode(ctx, "paused"); err != nil {
		t.Fatal(err)
	}
	if err = q.Close(); err != nil {
		t.Fatal(err)
	}
	tasks, _ := loc.Path("tasks")
	ops, _ := loc.Path("operations")
	evidence := []byte("original response")
	if err = storage.Atomic(ops+"/proof", evidence); err != nil {
		t.Fatal(err)
	}
	release, err := storage.TryLock(tasks + "/service/daemon.lock")
	if err != nil {
		t.Fatal(err)
	}
	dest := root + "/backup"
	if _, err = loc.Backup(ctx, dest); err == nil {
		t.Fatal("live backup allowed")
	}
	release()
	digest, err := loc.Backup(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = loc.Backup(ctx, dest); err == nil {
		t.Fatal("backup overwritten")
	}
	stage := storage.Locations{Home: root + "/restore"}
	if _, err = storage.Restore(ctx, dest, stage.Home, "wrong"); err == nil {
		t.Fatal("wrong manifest accepted")
	}
	roots, err := storage.Restore(ctx, dest, stage.Home, digest)
	if err != nil || roots["operations"] != ops {
		t.Fatal(roots, err)
	}
	restored := open(t, stage)
	state, err := restored.Status(ctx)
	if err != nil || state.Mode != "paused" {
		t.Fatal(state, err)
	}
	got, err := restored.Get(ctx, j.ID)
	if err != nil || got.ID != j.ID || got.State != "queued" {
		t.Fatal(got, err)
	}
	if _, err = storage.Restore(ctx, dest, stage.Home, digest); err == nil {
		t.Fatal("overwrote restored database")
	}
	if err = os.WriteFile(dest+"/operations/proof", []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = storage.Restore(ctx, dest, root+"/damaged", digest); err == nil {
		t.Fatal("damaged evidence accepted")
	}
	other, _ := stage.Path("operations")
	for _, file := range []string{ops + "/proof", other + "/proof"} {
		raw, e := os.ReadFile(file)
		if e != nil || string(raw) != string(evidence) {
			t.Fatal(file, e)
		}
	}
	if err = os.Symlink(ops+"/proof", tasks+"/link"); err != nil {
		t.Fatal(err)
	}
	if _, err = loc.Backup(ctx, root+"/linked"); err == nil {
		t.Fatal("symlink copied")
	}
}
func TestOfflineUpgrade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	dir, _ := loc.Path("tasks")
	dir += "/service"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := dir + "/queue.sqlite"
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, schema+`
 INSERT INTO settings VALUES(1,4,'paused');
 INSERT INTO jobs(id,repo,admission,digest,spec,priority,created,updated,state,claim)
 VALUES('old','github.com/o/r','original','digest',X'7B7D',0,1,1,'running','owner');`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	q := open(t, loc)
	var phase, mode, admission, check string
	if err = q.db.QueryRowContext(ctx, "SELECT phase,mode,admission FROM jobs,settings WHERE id='old'").Scan(&phase, &mode, &admission); err != nil || phase != "legacy" || mode != "paused" || admission != "original" {
		t.Fatal(err, phase, mode, admission)
	}
	if err = q.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Fatal(err, check)
	}
	if _, err = q.db.ExecContext(ctx, "PRAGMA user_version=999"); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(ctx, loc, 4); err == nil {
		s.Close()
		t.Fatal("unknown version accepted")
	}
}
