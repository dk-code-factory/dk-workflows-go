// Package scheduler keeps scheduling and ownership in SQLite. Workflow evidence
// remains in the original XDG stores, referenced by immutable workflow IDs.
package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	_ "modernc.org/sqlite"
)

type Store struct {
	db  *sql.DB
	now func() time.Time
}

const schema = `
CREATE TABLE settings (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 capacity INTEGER NOT NULL CHECK(capacity BETWEEN 1 AND 64),
 mode TEXT NOT NULL DEFAULT 'active' CHECK(mode IN ('active','paused','draining'))
) STRICT;
CREATE TABLE jobs (
 seq INTEGER PRIMARY KEY,
 id TEXT NOT NULL UNIQUE,
 repo TEXT NOT NULL,
 admission TEXT NOT NULL,
 digest TEXT NOT NULL,
 spec BLOB NOT NULL,
 priority INTEGER NOT NULL CHECK(priority BETWEEN 0 AND 9),
 created INTEGER NOT NULL,
 updated INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('queued','running','interrupted','blocked','succeeded','failed','canceled')),
 claim TEXT,
 workflow TEXT UNIQUE,
 UNIQUE(repo,admission),
 CHECK((claim IS NOT NULL)=(state='running'))
) STRICT;
CREATE INDEX state ON jobs(state);
CREATE TABLE dependencies(
 job TEXT NOT NULL REFERENCES jobs(id),
 predecessor TEXT NOT NULL REFERENCES jobs(id),
 PRIMARY KEY(job,predecessor)
) STRICT;
CREATE TABLE resources(
 job TEXT NOT NULL REFERENCES jobs(id),
 resource TEXT NOT NULL,
 PRIMARY KEY(job,resource)
) STRICT;
CREATE INDEX resource_owner ON resources(resource,job);
PRAGMA user_version=1;
`

// Open uses an immediate transaction for read/decide/write operations even
// across separate connections. No caller holds a transaction during execution.
func Open(ctx context.Context, loc storage.Locations, capacity int) (*Store, error) {
	if capacity == 0 {
		capacity = 4
	}
	if capacity < 1 || capacity > 64 {
		return nil, errors.New("invalid workflow capacity")
	}
	root, err := loc.Path("tasks")
	if err != nil {
		return nil, err
	}
	root, err = storage.ResolveExisting(root)
	if err != nil {
		return nil, err
	}
	root = filepath.Join(root, "service")
	for dir := root; filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
			return nil, errors.New("scheduler requires private storage outside Git checkouts")
		}
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private scheduler directory required")
	}
	path := filepath.Join(root, "queue.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		if err = f.Close(); err != nil {
			return nil, err
		}
	} else if !os.IsExist(err) {
		return nil, err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("unsafe scheduler database file")
		}
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("_txlock", "immediate")
	for _, pragma := range []string{"busy_timeout(5000)", "foreign_keys(1)", "synchronous(FULL)"} {
		q.Add("_pragma", pragma)
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.initialize(ctx, capacity); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize(ctx context.Context, capacity int) error {
	var mode string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("scheduler WAL unavailable")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO settings(singleton,capacity) VALUES(1,?)", capacity); err != nil {
			return err
		}
	case 1, 2, 3, 4, 5, 6, 7, 8, 9, 10:
		var stored int
		if err = tx.QueryRowContext(ctx, "SELECT capacity FROM settings WHERE singleton=1").Scan(&stored); err != nil {
			return err
		}
		if stored != capacity {
			return errors.New("scheduler capacity differs from retained global limit " + strconv.Itoa(stored))
		}
	default:
		return errors.New("unsupported scheduler schema")
	}
	if version < 2 {
		if _, err = tx.ExecContext(ctx, `CREATE TABLE repositories(repo TEXT PRIMARY KEY,directory TEXT NOT NULL UNIQUE) STRICT; PRAGMA user_version=2;`); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err = tx.ExecContext(ctx, `
 ALTER TABLE jobs ADD COLUMN phase TEXT NOT NULL DEFAULT 'new' CHECK(phase IN ('new','reserved','admitted','legacy'));
 ALTER TABLE jobs ADD COLUMN recovering INTEGER NOT NULL DEFAULT 0 CHECK(recovering IN (0,1));
 UPDATE jobs SET phase=CASE WHEN workflow IS NULL THEN 'legacy' ELSE 'admitted' END WHERE state IN ('running','interrupted');
 PRAGMA user_version=3;`); err != nil {
			return err
		}
	}
	if version < 4 {
		if _, err = tx.ExecContext(ctx, `ALTER TABLE repositories ADD COLUMN installation TEXT NOT NULL DEFAULT ''; PRAGMA user_version=4;`); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err = tx.ExecContext(ctx, pollSchema); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err = tx.ExecContext(ctx, `ALTER TABLE jobs ADD COLUMN sample BLOB;
 ALTER TABLE jobs ADD COLUMN started INTEGER;
 CREATE TRIGGER first_start AFTER UPDATE OF state ON jobs WHEN NEW.state='running' AND NEW.started IS NULL BEGIN UPDATE jobs SET started=NEW.updated WHERE id=NEW.id; END;
 PRAGMA user_version=6;`); err != nil {
			return err
		}
	}
	if version < 7 {
		if _, err = tx.ExecContext(ctx, limitSchema); err != nil {
			return err
		}
	}
	if version < 8 {
		if _, err = tx.ExecContext(ctx, handoffSchema); err != nil {
			return err
		}
	}
	if version < 9 {
		if _, err = tx.ExecContext(ctx, parentSchema); err != nil {
			return err
		}
	}
	if version < 10 {
		if _, err = tx.ExecContext(ctx, monitorSchema); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) Close() error { return s.db.Close() }
