// target: jobs (package jobs_test)
//
// Reviewer tests for C1: the queue stores the tenant of the request that
// enqueued a job in a column of its own, restores it as the job's identity,
// and never reads a tenant from the payload.
package jobs_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func rvDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func rvQueue(t *testing.T, db *sql.DB, o jobs.Options) *jobs.Queue {
	t.Helper()
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	if o.Poll == 0 {
		o.Poll = 5 * time.Millisecond
	}
	if o.Backoff == nil {
		o.Backoff = func(int) time.Duration { return 0 }
	}
	q, err := jobs.New(context.Background(), db, o)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func rvRun(t *testing.T, q *jobs.Queue) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = q.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func rvWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func rvAs(id gateway.Identity) context.Context {
	return verified.MarkPerson(verified.Mark(gateway.WithIdentity(context.Background(), id), id.Tenant), id.Email, id.Roles)
}

// seen records the identity each job ran with, by its payload.
type seen struct {
	mu  sync.Mutex
	ids map[string]gateway.Identity
	has map[string]bool
}

func (s *seen) handler(ctx context.Context, j jobs.Job) error {
	id, ok := gateway.From(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids[string(j.Payload)] = id
	s.has[string(j.Payload)] = ok
	return nil
}

func (s *seen) get(p string) (gateway.Identity, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ran := s.ids[p]
	return id, s.has[p], ran
}

func newSeen() *seen {
	return &seen{ids: map[string]gateway.Identity{}, has: map[string]bool{}}
}

func TestJobRunsAsItsEnqueuersTenantOnly(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{})
	s := newSeen()
	q.Handle("work", s.handler)
	admin := gateway.Identity{Email: "admin@example.org", Name: "Admin", Roles: []string{"user", "admin"}, Reader: "person", Tenant: "alpha"}
	if _, _, err := q.Enqueue(rvAs(admin), "work", []byte(`{"tenant":"beta"}`)); err != nil {
		t.Fatal(err)
	}
	rvRun(t, q)
	rvWait(t, "the job", func() bool { _, _, ran := s.get(`{"tenant":"beta"}`); return ran })
	id, _, _ := s.get(`{"tenant":"beta"}`)
	if id.Tenant != "alpha" {
		t.Errorf("the job ran with tenant %q, want alpha (the payload's beta must never be read)", id.Tenant)
	}
	// The design restores gateway.Identity{Tenant: t}: the job does not act
	// as the person who enqueued it.
	if id.Email != "" || len(id.Roles) != 0 || id.Card != "" {
		t.Errorf("the job carries the enqueuer's address or roles: %+v", id)
	}
}

func TestEnqueueTxStoresTheTenantToo(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{})
	s := newSeen()
	q.Handle("work", s.handler)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.EnqueueTx(rvAs(gateway.Identity{Email: "a@example.org", Roles: []string{"user"}, Tenant: "beta"}), tx, "work", []byte("tx")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rvRun(t, q)
	rvWait(t, "the job", func() bool { _, _, ran := s.get("tx"); return ran })
	if id, _, _ := s.get("tx"); id.Tenant != "beta" {
		t.Errorf("EnqueueTx job ran with tenant %q", id.Tenant)
	}
}

func TestJobWithNoTenantRunsWithNoTenant(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{})
	s := newSeen()
	q.Handle("work", s.handler)
	for p, ctx := range map[string]context.Context{
		"none":      context.Background(),
		"no-tenant": rvAs(gateway.Identity{Email: "a@example.org", Roles: []string{"user"}}),
		"payload":   context.Background(),
	} {
		payload := p
		if p == "payload" {
			payload = `{"tenant":"alpha"}`
		}
		if _, _, err := q.Enqueue(ctx, "work", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	rvRun(t, q)
	for _, p := range []string{"none", "no-tenant", `{"tenant":"alpha"}`} {
		rvWait(t, p, func() bool { _, _, ran := s.get(p); return ran })
		if id, _, _ := s.get(p); id.Tenant != "" {
			t.Errorf("%s: the job ran with tenant %q", p, id.Tenant)
		}
	}
}

// A retried job, and one re-claimed after its worker died, keeps its
// tenant on every attempt.
func TestRetriedJobKeepsItsTenant(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{MaxAttempts: 3})
	var mu sync.Mutex
	var tenants []string
	var n atomic.Int32
	q.Handle("flaky", func(ctx context.Context, j jobs.Job) error {
		id, _ := gateway.From(ctx)
		mu.Lock()
		tenants = append(tenants, id.Tenant)
		mu.Unlock()
		if n.Add(1) < 3 {
			return io.ErrUnexpectedEOF
		}
		return nil
	})
	if _, _, err := q.Enqueue(rvAs(gateway.Identity{Email: "a@example.org", Roles: []string{"user"}, Tenant: "alpha"}), "flaky", nil); err != nil {
		t.Fatal(err)
	}
	rvRun(t, q)
	rvWait(t, "three attempts", func() bool { return n.Load() >= 3 })
	mu.Lock()
	defer mu.Unlock()
	for i, tn := range tenants {
		if tn != "alpha" {
			t.Errorf("attempt %d ran with tenant %q", i+1, tn)
		}
	}
}

// Jobs of two tenants run side by side by the same workers never swap or
// share an identity.
func TestInterleavedJobsKeepTheirOwnTenants(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{Workers: 4})
	s := newSeen()
	q.Handle("work", s.handler)
	want := map[string]string{}
	for i := 0; i < 40; i++ {
		tn := []string{"alpha", "beta", "gamma", ""}[i%4]
		p := string(rune('A'+i%26)) + "-" + string(rune('0'+i/26)) + "-" + tn
		want[p] = tn
		ctx := context.Background()
		if tn != "" {
			ctx = rvAs(gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Tenant: tn})
		}
		if _, _, err := q.Enqueue(ctx, "work", []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	rvRun(t, q)
	for p, tn := range want {
		rvWait(t, p, func() bool { _, _, ran := s.get(p); return ran })
		if id, _, _ := s.get(p); id.Tenant != tn {
			t.Errorf("job %s ran with tenant %q, want %q", p, id.Tenant, tn)
		}
	}
}

// An idempotency key is scoped to its tenant. Otherwise beta's Enqueue
// with the same key returns alpha's job: beta's work never runs, and beta
// learns that alpha holds a job under that key. See FINDINGS.md.
func TestIdempotencyKeyDoesNotCrossTenants(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{})
	a := rvAs(gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Tenant: "alpha"})
	b := rvAs(gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Tenant: "beta"})
	ida, createdA, err := q.Enqueue(a, "work", []byte("a"), jobs.Key("weekly-summary"))
	if err != nil || !createdA {
		t.Fatal(err)
	}
	idb, createdB, err := q.Enqueue(b, "work", []byte("b"), jobs.Key("weekly-summary"))
	if err != nil {
		t.Fatal(err)
	}
	if !createdB || idb == ida {
		t.Errorf("beta's job with alpha's key was folded into alpha's job %d (created %v)", ida, createdB)
	}
}

// A queue whose kit_jobs table was made by the release before tenancy, and
// still holds a queued job, upgrades in place; the old job runs with no
// tenant, never with one taken from elsewhere.
func TestOldQueueTableUpgradesAndOldJobsHaveNoTenant(t *testing.T) {
	db := rvDB(t)
	if _, err := db.Exec(`CREATE TABLE kit_jobs (
	id INTEGER PRIMARY KEY, kind TEXT NOT NULL, payload BLOB NOT NULL, idem_key TEXT UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'done', 'failed')),
	attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL, run_at INTEGER NOT NULL,
	locked_by TEXT, locked_until INTEGER, last_error TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	INSERT INTO kit_jobs (kind, payload, state, max_attempts, run_at, created_at, updated_at)
	VALUES ('work', CAST('{"tenant":"alpha"}' AS BLOB), 'queued', 3, 0, 0, 0);`); err != nil {
		t.Fatal(err)
	}
	q := rvQueue(t, db, jobs.Options{})
	s := newSeen()
	q.Handle("work", s.handler)
	rvRun(t, q)
	rvWait(t, "the old job", func() bool { _, _, ran := s.get(`{"tenant":"alpha"}`); return ran })
	if id, _, _ := s.get(`{"tenant":"alpha"}`); id.Tenant != "" {
		t.Errorf("the old job ran with tenant %q", id.Tenant)
	}
}

// Enqueue never stores a tenant the claim regex would refuse, whatever an
// identity built in code carries: it refuses the job, or stores no tenant.
func TestEnqueueNeverStoresAnInvalidTenant(t *testing.T) {
	db := rvDB(t)
	q := rvQueue(t, db, jobs.Options{})
	s := newSeen()
	q.Handle("work", s.handler)
	bad := []string{"ALPHA", "1e2", "100", "a:b", "alpha\x00", "аlpha", " alpha"}
	accepted := map[string]bool{}
	for i, tn := range bad {
		p := string(rune('a' + i))
		if _, _, err := q.Enqueue(rvAs(gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Tenant: tn}), "work", []byte(p)); err == nil {
			accepted[p] = true
		}
	}
	rvRun(t, q)
	for i, tn := range bad {
		p := string(rune('a' + i))
		if !accepted[p] {
			continue
		}
		rvWait(t, p, func() bool { _, _, ran := s.get(p); return ran })
		if id, _, _ := s.get(p); id.Tenant != "" {
			t.Errorf("a job enqueued with the tenant %q ran with tenant %q", tn, id.Tenant)
		}
	}
}
