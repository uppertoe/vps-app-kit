// Package sqlitex opens an app's SQLite database the way every app on the
// platform should: WAL (checked, not assumed), synchronous=FULL, foreign keys
// on every connection, a busy timeout, one writer, an engine no older than
// MinSQLiteVersion, embedded migrations that cannot be edited once run, and a
// consistent snapshot file for the backup to copy.
//
// The driver is modernc.org/sqlite, which is pure Go, so the binary stays
// static and the image distroless.
//
// # What a transaction guarantees
//
// Every transaction from a database Open returns begins IMMEDIATE: it takes
// SQLite's write lock at BEGIN, before its first statement runs, rather
// than at its first write. Two consequences follow.
//
// Within one process, the pool has one connection, so transactions run one
// at a time. A check and a write made inside one transaction, such as "no
// other booking overlaps this one" followed by the INSERT, cannot be split
// by another request in the same process.
//
// Across two processes on one database file, as during a blue/green deploy
// when the old and new containers both serve, the second BEGIN waits for
// the first transaction to commit or roll back, for up to the busy timeout
// of five seconds. Once it has the lock it reads every commit made before
// it, so the check inside it is still exact. If the wait runs out, BEGIN
// fails with SQLITE_BUSY and nothing has been written: run the whole
// transaction again with RetryBusy.
//
// A statement run on the *sql.DB itself, outside a transaction, is its own
// transaction, so a check made in one statement and a write made in the
// next are not protected. Keep the two inside one transaction.
package sqlitex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// MinSQLiteVersion is the oldest SQLite engine the kit opens a database
// with. 3.51.3 fixes a fault in which a WAL reset racing a checkpoint could
// lose committed transactions. The kit's CI fails if the embedded engine is
// older, and Open refuses to run on one.
const MinSQLiteVersion = "3.51.3"

// Open opens (creating if needed) the database at path. The pool has one
// connection, so writes never contend. With one connection, a query issued
// while a rows cursor is still open waits for ever: read rows into a slice
// before issuing the next query.
//
// Open fails, rather than running on weaker settings, when the engine is
// older than MinSQLiteVersion or SQLite does not confirm WAL mode, as it
// cannot for an in-memory database or on some network file systems.
func Open(path string) (*sql.DB, error) {
	return OpenWith(path, nil)
}

// OpenWith opens the database as Open does, with the SQLite driver passed
// through wrap first. A test uses it to observe the app's queries, as
// testkit.Queries does to count them; an app passes nil, or calls Open.
// The connection settings stay those Open uses, whatever wrap does.
func OpenWith(path string, wrap func(driver.Driver) driver.Driver) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	var (
		db  *sql.DB
		err error
	)
	if wrap == nil {
		db, err = sql.Open("sqlite", dsn(path))
	} else {
		db, err = openWrapped(dsn(path), wrap)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := checkEngine(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := enableWAL(db); err != nil {
		db.Close()
		return nil, err
	}
	// The database and its WAL hold the app's records: owner only.
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
	return db, nil
}

// enableWAL asks for WAL mode and fails unless SQLite answers "wal".
// SQLite does not report an error when it cannot switch: it answers with the
// mode it kept, such as "memory" or "delete".
func enableWAL(db *sql.DB) error {
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return fmt.Errorf("sqlitex: journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("sqlitex: SQLite kept journal mode %q instead of wal; the database must be a file on a local disk", mode)
	}
	return nil
}

// Version returns the version of the SQLite engine behind db, such as
// "3.54.1".
func Version(ctx context.Context, db *sql.DB) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&v)
	return v, err
}

func checkEngine(db *sql.DB) error {
	v, err := Version(context.Background(), db)
	if err != nil {
		return fmt.Errorf("sqlitex: engine version: %w", err)
	}
	if versionLess(v, MinSQLiteVersion) {
		return fmt.Errorf("sqlitex: the SQLite engine is %s, older than %s, which fixes a WAL fault that can lose committed data; update modernc.org/sqlite", v, MinSQLiteVersion)
	}
	return nil
}

// versionLess compares dotted version numbers such as 3.51.3. A part that
// is not a number counts as 0, so a malformed version sorts as old.
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// openWrapped opens dsn through the registered SQLite driver, wrapped.
func openWrapped(dsn string, wrap func(driver.Driver) driver.Driver) (*sql.DB, error) {
	probe, err := sql.Open("sqlite", "")
	if err != nil {
		return nil, err
	}
	base := probe.Driver()
	probe.Close()
	d := wrap(base)
	if d == nil {
		return nil, errors.New("sqlitex: OpenWith's wrap returned no driver")
	}
	return sql.OpenDB(connector{d: d, dsn: dsn}), nil
}

type connector struct {
	d   driver.Driver
	dsn string
}

func (c connector) Connect(context.Context) (driver.Conn, error) { return c.d.Open(c.dsn) }
func (c connector) Driver() driver.Driver                        { return c.d }

// synchronous=FULL syncs the WAL at every commit, so a commit that has
// returned survives a power cut or a host stop, which NORMAL does not
// promise. It is set on every connection, never left to the default.
func dsn(path string) string {
	return "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate"
}

// PoolStats is the part of sql.DB.Stats that shows contention for the one
// connection: how often, and for how long in total, a query waited for it.
type PoolStats struct {
	WaitCount       int64
	WaitDuration    time.Duration
	InUse           int
	Idle            int
	OpenConnections int
}

// Stats returns db's pool statistics.
func Stats(db *sql.DB) PoolStats {
	s := db.Stats()
	return PoolStats{
		WaitCount:       s.WaitCount,
		WaitDuration:    s.WaitDuration,
		InUse:           s.InUse,
		Idle:            s.Idle,
		OpenConnections: s.OpenConnections,
	}
}

// LogWaitsEvery logs, at each interval until ctx is done, how many queries
// waited for the connection since the last interval and for how long in
// total. It logs nothing for an interval in which no query waited. The
// line carries counts and durations only, never a query or its arguments.
//
// A steady run of these lines means requests queue for the database: look
// for a slow query, a long transaction, or a rows cursor held open.
func LogWaitsEvery(ctx context.Context, db *sql.DB, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	w := waitLog{prev: Stats(db)}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(db, log)
		}
	}
}

type waitLog struct{ prev PoolStats }

func (w *waitLog) tick(db *sql.DB, log *slog.Logger) {
	cur := Stats(db)
	n := cur.WaitCount - w.prev.WaitCount
	d := cur.WaitDuration - w.prev.WaitDuration
	w.prev = cur
	if n <= 0 {
		return
	}
	log.Warn("sqlite connection waits", "waits", n, "wait_ms", d.Milliseconds(),
		"mean_wait_ms", (d / time.Duration(n)).Milliseconds(), "total_waits", cur.WaitCount, "in_use", cur.InUse)
}

var migrationName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// Migrate applies every NNNN_name.sql file in fsys that has not run, in name
// order, each in its own transaction. It records each file's SHA-256 and
// refuses to start if a file that has already run has changed since: a
// schema change is always a new numbered file.
func Migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_migrations (
		name TEXT PRIMARY KEY, sha256 TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !migrationName.MatchString(e.Name()) {
			return fmt.Errorf("sqlitex: migration %q must be named NNNN_lower_case.sql", e.Name())
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	applied := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT name, sha256 FROM kit_migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n, h string
		if err := rows.Scan(&n, &h); err != nil {
			rows.Close()
			return err
		}
		applied[n] = h
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if prev, ok := applied[n]; ok {
			if prev != h {
				return fmt.Errorf("sqlitex: migration %s has changed since it ran; add a new numbered file instead", n)
			}
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// Another process starting at the same time may have applied this
		// file since the list above was read. The transaction began
		// IMMEDIATE, so what it reads now is settled until it ends.
		var prev string
		switch err := tx.QueryRowContext(ctx, `SELECT sha256 FROM kit_migrations WHERE name = ?`, n).Scan(&prev); {
		case err == nil:
			tx.Rollback()
			if prev != h {
				return fmt.Errorf("sqlitex: migration %s has changed since it ran; add a new numbered file instead", n)
			}
			continue
		case !errors.Is(err, sql.ErrNoRows):
			tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, string(b)); err != nil {
			tx.Rollback()
			return fmt.Errorf("sqlitex: migration %s: %w", n, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO kit_migrations(name, sha256, applied_at) VALUES (?, ?, ?)`,
			n, h, time.Now().UTC().Format(time.RFC3339)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// ErrCorrupt is returned by Check when SQLite reports damage.
var ErrCorrupt = errors.New("sqlitex: integrity check failed")

// Check runs PRAGMA quick_check. Run it at start-up and daily; on
// ErrCorrupt, alert and restore from the latest snapshot.
func Check(ctx context.Context, db *sql.DB) error {
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("%w: %s", ErrCorrupt, strings.SplitN(res, "\n", 2)[0])
	}
	return nil
}

// Snapshot writes a consistent copy of the database at dbPath to dest with
// VACUUM INTO. restic copying the live file and its WAL at different
// instants can produce a backup that does not restore; the snapshot is
// always a whole database, so the backup points at the snapshot folder.
//
// It runs on its own connection, so the app's single connection stays free
// for requests while the copy is made. It writes beside dest, syncs, sets
// mode 600 and renames over dest, so the previous snapshot survives a
// failure part-way.
func Snapshot(ctx context.Context, dbPath, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp := dest + ".tmp"
	_ = os.Remove(tmp)
	snap, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	defer snap.Close()
	snap.SetMaxOpenConns(1)
	if _, err := snap.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(dest)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// SnapshotEvery takes a snapshot now and then at each interval until ctx is
// done, reporting failures to onErr.
func SnapshotEvery(ctx context.Context, dbPath, dest string, every time.Duration, onErr func(error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := Snapshot(ctx, dbPath, dest); err != nil && ctx.Err() == nil {
			onErr(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
