package sqlitex_test

// Contract tests for sqlitex.Counters and LogEvery, written from the
// contract before the code: the counters move under real contention, a long
// transaction is caught and then reset, the WAL is measured, nothing about
// a query reaches a log line, and LogWaitsEvery still works.

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func openDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sqlitex.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db, path
}

// holdTx runs a transaction that writes one row and stays open for d.
func holdTx(t *testing.T, db *sql.DB, d time.Duration, commit bool) {
	t.Helper()
	// t.Error, not t.Fatal: holdTx also runs on other goroutines.
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := tx.Exec(`INSERT INTO t (body) VALUES (?)`, "held"); err != nil {
		t.Error(err)
	}
	time.Sleep(d)
	if commit {
		err = tx.Commit()
	} else {
		err = tx.Rollback()
	}
	if err != nil {
		t.Error(err)
	}
}

type slogLogger = slog.Logger

func newJSONLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestCountersCarryNoText(t *testing.T) {
	typ := reflect.TypeOf(sqlitex.CounterSnapshot{})
	want := map[string]reflect.Type{
		"Waits": reflect.TypeOf(int64(0)), "WaitTime": reflect.TypeOf(time.Duration(0)),
		"BusyRetries": reflect.TypeOf(int64(0)), "LongestTx": reflect.TypeOf(time.Duration(0)),
		"SlowTx": reflect.TypeOf(int64(0)), "WALBytes": reflect.TypeOf(int64(0)),
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if k := f.Type.Kind(); k == reflect.String || k == reflect.Slice || k == reflect.Map || k == reflect.Interface || k == reflect.Pointer || k == reflect.Struct {
			t.Errorf("CounterSnapshot.%s is a %s; counters hold numbers only, never SQL or arguments", f.Name, f.Type)
		}
		if w, ok := want[f.Name]; ok && f.Type != w {
			t.Errorf("CounterSnapshot.%s is %s, want %s", f.Name, f.Type, w)
		}
		delete(want, f.Name)
	}
	for name := range want {
		t.Errorf("CounterSnapshot has no field %s", name)
	}
}

// One pool has one connection, so two goroutines' transactions queue.
func TestWaitsUnderContention(t *testing.T) {
	db, _ := openDB(t)
	before := sqlitex.Counters(db)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			holdTx(t, db, 60*time.Millisecond, true)
		}()
	}
	wg.Wait()
	after := sqlitex.Counters(db)
	if after.Waits-before.Waits < 1 {
		t.Errorf("Waits rose by %d with three writers queued on one connection", after.Waits-before.Waits)
	}
	if after.WaitTime-before.WaitTime <= 0 {
		t.Errorf("WaitTime rose by %v", after.WaitTime-before.WaitTime)
	}
}

// Two processes' handles on one file: the second sees SQLITE_BUSY while the
// first holds the write lock, and RetryBusy's reruns are counted.
func TestBusyRetriesUnderRealContention(t *testing.T) {
	db, path := openDB(t)
	other, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(30)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	other.SetMaxOpenConns(1)
	defer other.Close()

	before := sqlitex.Counters(db)
	held := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Error(err)
			close(held)
			return
		}
		tx.Exec(`INSERT INTO t (body) VALUES ('a')`)
		close(held)
		time.Sleep(150 * time.Millisecond)
		tx.Commit()
	}()
	<-held
	attempts := 0
	err = sqlitex.RetryBusy(context.Background(), func() error {
		attempts++
		tx, err := other.BeginTx(context.Background(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`INSERT INTO t (body) VALUES ('b')`); err != nil {
			return err
		}
		return tx.Commit()
	})
	<-done
	if err != nil {
		t.Fatalf("RetryBusy: %v after %d attempts", err, attempts)
	}
	if attempts < 2 {
		t.Skipf("the second writer never met SQLITE_BUSY (%d attempt); the machine was too quick to show contention", attempts)
	}
	after := sqlitex.Counters(db)
	if got := after.BusyRetries - before.BusyRetries; got < int64(attempts-1) {
		t.Errorf("BusyRetries rose by %d, want at least %d (one per rerun)", got, attempts-1)
	}
}

func TestLongTransactionCaughtAndReset(t *testing.T) {
	db, _ := openDB(t)
	sqlitex.Counters(db) // reset LongestTx
	before := sqlitex.Counters(db)
	if before.LongestTx != 0 {
		t.Errorf("LongestTx %v straight after a read, want 0", before.LongestTx)
	}
	holdTx(t, db, 5*time.Millisecond, true)
	holdTx(t, db, sqlitex.SlowTxThreshold+50*time.Millisecond, true)
	holdTx(t, db, 5*time.Millisecond, true)
	c := sqlitex.Counters(db)
	if c.LongestTx < sqlitex.SlowTxThreshold+50*time.Millisecond {
		t.Errorf("LongestTx %v, want at least %v", c.LongestTx, sqlitex.SlowTxThreshold+50*time.Millisecond)
	}
	if c.SlowTx-before.SlowTx != 1 {
		t.Errorf("SlowTx rose by %d, want 1 (one slow transaction among three)", c.SlowTx-before.SlowTx)
	}
	if again := sqlitex.Counters(db); again.LongestTx != 0 {
		t.Errorf("LongestTx %v on the next read, want 0: reading it resets it", again.LongestTx)
	}
	if again := sqlitex.Counters(db); again.SlowTx != c.SlowTx {
		t.Errorf("SlowTx went from %d to %d with no transaction: it is cumulative", c.SlowTx, again.SlowTx)
	}

	// A rolled-back transaction is timed too.
	holdTx(t, db, sqlitex.SlowTxThreshold+20*time.Millisecond, false)
	if c2 := sqlitex.Counters(db); c2.LongestTx < sqlitex.SlowTxThreshold || c2.SlowTx != c.SlowTx+1 {
		t.Errorf("a slow rollback: LongestTx %v, SlowTx %d (was %d)", c2.LongestTx, c2.SlowTx, c.SlowTx)
	}
}

func TestSlowThresholdIsAdjustable(t *testing.T) {
	db, _ := openDB(t)
	old := sqlitex.SlowTxThreshold
	sqlitex.SlowTxThreshold = 10 * time.Millisecond
	defer func() { sqlitex.SlowTxThreshold = old }()
	before := sqlitex.Counters(db)
	holdTx(t, db, 30*time.Millisecond, true)
	if got := sqlitex.Counters(db).SlowTx - before.SlowTx; got != 1 {
		t.Errorf("with SlowTxThreshold 10ms, a 30ms transaction added %d slow transactions", got)
	}
}

func TestWALGrowth(t *testing.T) {
	db, path := openDB(t)
	before := sqlitex.Counters(db)
	body := strings.Repeat("x", 4000)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if _, err := tx.Exec(`INSERT INTO t (body) VALUES (?)`, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	after := sqlitex.Counters(db)
	if after.WALBytes <= before.WALBytes || after.WALBytes < 1<<20 {
		t.Errorf("WALBytes went from %d to %d after writing about 1.2 MB", before.WALBytes, after.WALBytes)
	}
	fi, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if after.WALBytes != fi.Size() {
		t.Errorf("WALBytes %d, but %s-wal is %d bytes", after.WALBytes, filepath.Base(path), fi.Size())
	}
	// A checkpoint that truncates the WAL brings it back down.
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if c := sqlitex.Counters(db); c.WALBytes >= after.WALBytes {
		t.Errorf("WALBytes %d after a truncating checkpoint, was %d", c.WALBytes, after.WALBytes)
	}
}

func TestDatabaseSqlitexDidNotOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`CREATE TABLE t (x)`)
	tx, _ := db.Begin()
	tx.Exec(`INSERT INTO t VALUES (1)`)
	time.Sleep(sqlitex.SlowTxThreshold + 20*time.Millisecond)
	tx.Commit()
	c := sqlitex.Counters(db)
	if c.WALBytes != -1 || c.LongestTx != 0 || c.SlowTx != 0 {
		t.Errorf("a database sqlitex did not open: %+v, want WALBytes -1, LongestTx 0, SlowTx 0", c)
	}
}

// OpenWith applies the caller's wrap outside the timer, so transactions are
// still timed.
type passDriver struct{ driver.Driver }

func TestOpenWithStillTimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wrapped.db")
	wrapped := 0
	db, err := sqlitex.OpenWith(path, func(d driver.Driver) driver.Driver { wrapped++; return passDriver{d} })
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`)
	sqlitex.Counters(db)
	holdTx(t, db, sqlitex.SlowTxThreshold+30*time.Millisecond, true)
	if c := sqlitex.Counters(db); c.LongestTx < sqlitex.SlowTxThreshold || c.WALBytes < 0 {
		t.Errorf("OpenWith: %+v, want the transaction timed and the WAL measured", c)
	}
	if wrapped == 0 {
		t.Errorf("OpenWith never called the caller's wrap")
	}
}

// logLines returns every JSON record written to buf.
func logLines(buf *syncBuffer) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLogEveryIsQuietThenSpeaks(t *testing.T) {
	db, _ := openDB(t)
	buf := &syncBuffer{}
	log := newJSONLogger(buf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sqlitex.LogEvery(ctx, db, 20*time.Millisecond, log); close(done) }()

	// Quiet: ordinary small work, nothing slow, a small WAL.
	for i := 0; i < 5; i++ {
		db.Exec(`INSERT INTO t (body) VALUES (?)`, "quiet")
	}
	time.Sleep(150 * time.Millisecond)
	if lines := logLines(buf); len(lines) != 0 {
		t.Errorf("LogEvery logged while everything was small: %v", lines)
	}

	// A slow transaction carrying canary SQL and a canary argument.
	tx, _ := db.Begin()
	tx.Exec(`INSERT INTO t (body) VALUES (?) /* canary-sql-comment */`, "canary-argument-4417")
	time.Sleep(sqlitex.SlowTxThreshold + 30*time.Millisecond)
	tx.Commit()
	time.Sleep(120 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("LogEvery did not return after its context was cancelled")
	}

	lines := logLines(buf)
	var hit map[string]any
	for _, l := range lines {
		if l["msg"] == "sqlite counters" {
			hit = l
		}
	}
	if hit == nil {
		t.Fatalf("no \"sqlite counters\" line after a slow transaction: %v", lines)
	}
	if hit["level"] != "WARN" {
		t.Errorf("level %v after a slow transaction, want WARN", hit["level"])
	}
	for _, k := range []string{"waits", "wait_ms", "busy_retries", "slow_tx", "longest_tx_ms", "wal_bytes"} {
		if _, ok := hit[k]; !ok {
			t.Errorf("the line has no %s field: %v", k, hit)
		}
	}
	if n, _ := hit["slow_tx"].(float64); n < 1 {
		t.Errorf("slow_tx %v, want at least 1", hit["slow_tx"])
	}
	raw := buf.String()
	for _, bad := range []string{"canary", "INSERT", "insert into", "VALUES"} {
		if strings.Contains(raw, bad) {
			t.Errorf("a log line contains %q:\n%s", bad, raw)
		}
	}
}

func TestLogEveryWarnsOfALargeWAL(t *testing.T) {
	db, _ := openDB(t)
	db.Exec(`INSERT INTO t (body) VALUES ('x')`)
	old := sqlitex.WALWarnBytes
	sqlitex.WALWarnBytes = 1
	defer func() { sqlitex.WALWarnBytes = old }()
	buf := &syncBuffer{}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	sqlitex.LogEvery(ctx, db, 20*time.Millisecond, newJSONLogger(buf))
	var hit map[string]any
	for _, l := range logLines(buf) {
		if l["msg"] == "sqlite counters" {
			hit = l
		}
	}
	if hit == nil {
		t.Fatalf("no line with the WAL over WALWarnBytes: %s", buf.String())
	}
	if hit["level"] != "INFO" {
		t.Errorf("level %v for a large WAL alone, want INFO", hit["level"])
	}
}

// The old name still compiles and now reports through LogEvery.
func TestLogWaitsEveryStillWorks(t *testing.T) {
	db, _ := openDB(t)
	buf := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var f func(context.Context, *sql.DB, time.Duration, *slogLogger) = sqlitex.LogWaitsEvery
	go func() { f(ctx, db, 20*time.Millisecond, newJSONLogger(buf)); close(done) }()
	holdTx(t, db, sqlitex.SlowTxThreshold+30*time.Millisecond, true)
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	found := false
	for _, l := range logLines(buf) {
		if l["msg"] == "sqlite counters" {
			found = true
		}
	}
	if !found {
		t.Errorf("LogWaitsEvery logged no \"sqlite counters\" line after a slow transaction: %s", buf.String())
	}
}
