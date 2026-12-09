// target: internal/c6reviewer/fixture (package fixture)
//
// Queue and manifest helpers: a database in a temporary directory, a fast
// queue whose log is recorded, direct reads of kit_jobs, and app.yaml
// texts with and without tenancy.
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
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Token is a valid EVENTS_TOKEN: 40 printable bytes.
const Token = "tok-0123456789abcdefghijklmnopqrstuvwxyz"

// Head is the start of a valid app.yaml.
const Head = `name: dinghies
title: Dinghy bookings
subdomain: dinghies
data_class: personal
roles:
  - name: admin
    label: Administrator
`

// Tenancy declares tenancy.
const Tenancy = `tenancy:
  label: Workspace
`

// Records declares one tenanted table.
const Records = `records:
  - table: bookings
    label: Bookings
    owner: member_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
`

// RecordsPlain is Records without the tenant column, for an app with no
// tenancy.
const RecordsPlain = `records:
  - table: bookings
    label: Bookings
    owner: member_email
    read: managed:admin
    change: managed:admin
`

// ParseYAML parses an app.yaml.
func ParseYAML(s string) (*manifest.Manifest, error) { return manifest.Parse([]byte(s)) }

// TenantedWith returns a parsed tenanted manifest declaring events (an
// events: line or block, or "" for none).
func TenantedWith(t *testing.T, eventsYAML string) *manifest.Manifest {
	t.Helper()
	m, err := ParseYAML(Head + Tenancy + Records + eventsYAML)
	if err != nil {
		t.Fatalf("a valid manifest was refused: %v", err)
	}
	return m
}

// AllEvents is an events: line declaring the whole vocabulary.
const AllEvents = "events: [booking.made, booking.cancelled, request.submitted, request.resolved, access.refused]\n"

// LogBuf records everything a logger writes.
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

// CaptureDefaultLog sends slog.Default to a debug-level buffer until the
// test ends. The design says a dropped event is "logged at debug level"
// without naming the logger; the default logger is the kit's fallback
// everywhere else.
func CaptureDefaultLog(t *testing.T) *LogBuf {
	t.Helper()
	lb := &LogBuf{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lb, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return lb
}

// OpenDB opens a fresh database.
func OpenDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// NewQueue makes a queue that polls fast, would retry after 100 ms and
// allows five attempts, so that a retry, if one happened, would be seen
// within a test. The queue logs to the returned buffer at debug level.
func NewQueue(t *testing.T, db *sql.DB, workers int) (*jobs.Queue, *LogBuf) {
	t.Helper()
	lb := &LogBuf{}
	q, err := jobs.New(context.Background(), db, jobs.Options{
		Workers:     workers,
		Poll:        10 * time.Millisecond,
		Backoff:     func(int) time.Duration { return 100 * time.Millisecond },
		MaxAttempts: 5,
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
		case <-time.After(15 * time.Second):
			t.Error("queue did not stop")
		}
	})
}

// Eventually waits up to d for cond.
func Eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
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
	Key       sql.NullString
}

// Rows returns every kit_jobs row of kind ("" for all).
func Rows(t *testing.T, db *sql.DB, kind string) []Row {
	t.Helper()
	q := `SELECT id, kind, payload, state, attempts, last_error, tenant, idem_key FROM kit_jobs`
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
		if err := rs.Scan(&r.ID, &r.Kind, &r.Payload, &r.State, &r.Attempts, &r.LastError, &r.Tenant, &r.Key); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// RawDump returns every byte stored in kit_jobs as text, so a test can look
// for a phrase in any column.
func RawDump(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b bytes.Buffer
	rs, err := db.Query(`SELECT quote(kind)||quote(payload)||quote(idem_key)||quote(last_error)||quote(tenant), payload FROM kit_jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	for rs.Next() {
		var q string
		var p []byte
		if err := rs.Scan(&q, &p); err != nil {
			t.Fatal(err)
		}
		b.WriteString(q)
		b.Write(p)
		b.WriteByte('\n')
	}
	return b.String()
}

// Member is a request context for a signed-in member of tenant, carrying
// every identity field the gateway can set, each holding text that must
// never reach an event: an address, a display name, a role.
func Member(tenant string) context.Context {
	return verified.Mark(gateway.WithIdentity(context.Background(), gateway.Identity{
		Email:  "alice.secret@members.example.org",
		Name:   "Alice FREE-TEXT-NAME",
		Roles:  []string{"user", "admin"},
		Reader: "person",
		Tenant: tenant,
	}), tenant)
}

// Leaks are strings from Member that must never appear in a payload, a
// request or a log.
var Leaks = []string{"alice.secret", "members.example.org", "FREE-TEXT-NAME", "admin", "person"}
