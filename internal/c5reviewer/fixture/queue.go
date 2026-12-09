// target: internal/c5reviewer/fixture (package fixture)
//
// Queue helpers: a database in a temporary directory, a fast queue whose
// log is recorded, and direct reads of kit_jobs.
package fixture

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// LogBuf records everything the queue logs.
type LogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *LogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *LogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// OpenDB opens a fresh database.
func OpenDB(t *testing.T) *sql.DB {
	t.Helper()
	db, _ := OpenDBAt(t)
	return db
}

// OpenDBAt opens a fresh database and returns its file's path.
func OpenDBAt(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sqlitex.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, path
}

// NewQueue makes a queue that polls fast, retries after 150 ms and logs to the
// returned buffer.
func NewQueue(t *testing.T, db *sql.DB, maxAttempts int) (*jobs.Queue, *LogBuf) {
	t.Helper()
	lb := &LogBuf{}
	q, err := jobs.New(context.Background(), db, jobs.Options{
		Poll:        10 * time.Millisecond,
		Backoff:     func(int) time.Duration { return 150 * time.Millisecond }, // long enough to observe a job between attempts
		MaxAttempts: maxAttempts,
		Log:         slog.New(slog.NewTextHandler(lb, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return q, lb
}

// Start runs q until the test ends.
func Start(t *testing.T, q *jobs.Queue) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = q.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("queue did not stop")
		}
	})
}

// Eventually waits up to five seconds for cond.
func Eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Row is one kit_jobs row.
type Row struct {
	ID        int64
	Kind      string
	Payload   []byte
	State     string
	Attempts  int
	LastError sql.NullString
	Tenant    sql.NullString
}

// Rows returns every kit_jobs row of kind ("" for all).
func Rows(t *testing.T, db *sql.DB, kind string) []Row {
	t.Helper()
	q := `SELECT id, kind, payload, state, attempts, last_error, tenant FROM kit_jobs`
	var args []any
	if kind != "" {
		q += ` WHERE kind = ?`
		args = append(args, kind)
	}
	rs, err := db.Query(q+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []Row
	for rs.Next() {
		var r Row
		if err := rs.Scan(&r.ID, &r.Kind, &r.Payload, &r.State, &r.Attempts, &r.LastError, &r.Tenant); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// InTenant is a request context for a member of tenant.
func InTenant(tenant string) context.Context {
	return verified.Mark(gateway.WithIdentity(context.Background(), gateway.Identity{
		Email: "member@" + Domain, Roles: []string{"user"}, Tenant: tenant,
	}), tenant)
}

// RawDump returns every byte stored in kit_jobs, as text, so a test can
// look for an address or a phrase in any column (payload, last_error, key).
func RawDump(t *testing.T, db *sql.DB) string {
	t.Helper()
	rs, err := db.Query(`SELECT quote(kind)||quote(payload)||quote(idem_key)||quote(last_error)||quote(tenant), payload, coalesce(last_error, '') FROM kit_jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var b bytes.Buffer
	for rs.Next() {
		var q string
		var p []byte
		var e string
		if err := rs.Scan(&q, &p, &e); err != nil {
			t.Fatal(err)
		}
		b.WriteString(q)
		b.Write(p)
		b.WriteString(e)
		b.WriteByte('\n')
	}
	return b.String()
}
