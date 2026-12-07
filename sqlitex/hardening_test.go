package sqlitex

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEmbeddedSQLiteVersion fails when the engine modernc.org/sqlite embeds
// is older than MinSQLiteVersion. CI runs it as its own step, so a
// dependency update that brings an older engine is refused by name.
func TestEmbeddedSQLiteVersion(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, err := Version(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if versionLess(v, MinSQLiteVersion) {
		t.Fatalf("the embedded SQLite is %s, older than %s (the WAL-reset fix); update modernc.org/sqlite", v, MinSQLiteVersion)
	}
	t.Logf("embedded SQLite %s", v)
}

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"3.51.2", "3.51.3", true},
		{"3.51.3", "3.51.3", false},
		{"3.54.1", "3.51.3", false},
		{"3.9.0", "3.51.3", true},
		{"4.0", "3.51.3", false},
		{"3.51", "3.51.3", true},
		{"garbage", "3.51.3", true},
	} {
		if got := versionLess(c.a, c.b); got != c.want {
			t.Errorf("versionLess(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestOpenSettings(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode string
	var sync, fk int
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode %q %v, want wal", mode, err)
	}
	if err := db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 2 {
		t.Fatalf("synchronous %d %v, want 2 (FULL)", sync, err)
	}
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys %d %v, want 1", fk, err)
	}
}

// SQLite answers PRAGMA journal_mode=WAL with the mode it kept when it
// cannot switch, without an error. An in-memory database is one such case.
func TestOpenRefusesWithoutWAL(t *testing.T) {
	db, err := Open(":memory:")
	if err == nil {
		db.Close()
		t.Fatal("Open must fail when SQLite does not confirm WAL")
	}
	if !strings.Contains(err.Error(), "instead of wal") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWaitLog(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	w := counterLog{prev: Counters(db)}

	w.tick(ctx, db, log)
	if buf.Len() != 0 {
		t.Fatalf("logged with no waits: %s", buf.String())
	}

	// Hold the one connection, so the next query must wait for it.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var one int
		done <- db.QueryRow("SELECT 1").Scan(&one)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for Stats(db).WaitCount == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if Stats(db).WaitCount == 0 {
		t.Fatal("the query did not wait for the held connection")
	}
	w.tick(ctx, db, log)
	out := buf.String()
	if !strings.Contains(out, `"msg":"sqlite counters"`) || !strings.Contains(out, `"waits":1`) {
		t.Fatalf("wait line: %s", out)
	}
	buf.Reset()
	w.tick(ctx, db, log)
	if buf.Len() != 0 {
		t.Fatalf("logged again with no new waits: %s", buf.String())
	}
}
