// target: internal/c4reviewer/hooks (package hooks_test)
//
// The job queue loses the expired tenant's jobs in every state, and keeps
// every other tenant's and every untenanted job.
package hooks_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func inTenant(tenant string) context.Context {
	if tenant == "" {
		return bg
	}
	return verified.Mark(gateway.WithIdentity(bg, gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Tenant: tenant}), tenant)
}

var jobStates = []string{"queued", "running", "done", "failed"}

type queueFixture struct {
	q     *jobs.Queue
	p     *ownership.Policy
	db    *sql.DB
	add   func(tenant, state, key string) int64
	count func(where string, args ...any) int
}

func newQueue(t *testing.T) queueFixture {
	t.Helper()
	p, db := fixture.Setup(t)
	q, err := jobs.New(bg, db, jobs.Options{Poll: 5 * time.Millisecond, Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	add := func(tenant, state, key string) int64 {
		var opts []jobs.Option
		if key != "" {
			opts = append(opts, jobs.Key(key))
		}
		id, _, err := q.Enqueue(inTenant(tenant), "work", []byte(tenant+"/"+state), opts...)
		if err != nil {
			t.Fatal(err)
		}
		if state != "queued" {
			fixture.Exec(t, db, `UPDATE kit_jobs SET state = ? WHERE id = ?`, state, id)
		}
		return id
	}
	count := func(where string, args ...any) int { return countJobs(t, db, where, args...) }
	return queueFixture{q, p, db, add, count}
}

var jobTenants = []string{"ws-a", "ws-ab", "ws_a", "wsxa", "ws", "ws-b", ""}

func TestExpireRemovesTheTenantsJobsInEveryStateAndNoOthers(t *testing.T) {
	f := newQueue(t)
	q, p, add, count := f.q, f.p, f.add, f.count
	for _, tn := range jobTenants {
		for _, st := range jobStates {
			add(tn, st, "")
		}
	}
	fixture.WireJobs(t, p, q)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	if n := count(`tenant = ?`, fixture.Target); n != 0 {
		t.Errorf("%d of %s's jobs remain", n, fixture.Target)
	}
	for _, tn := range jobTenants {
		if tn == fixture.Target {
			continue
		}
		where, args := `tenant = ?`, []any{tn}
		if tn == "" {
			where, args = `tenant IS NULL`, nil
		}
		if n := count(where, args...); n != len(jobStates) {
			t.Errorf("tenant %q has %d jobs left, want %d", tn, n, len(jobStates))
		}
	}
}

// ExpireTenant on its own refuses an invalid tenant, above all the empty
// string, which must never be read as "the jobs with no tenant".
func TestExpireTenantRefusesInvalidTenants(t *testing.T) {
	f := newQueue(t)
	q, add, count := f.q, f.add, f.count
	for _, tn := range jobTenants {
		add(tn, "queued", "")
	}
	total := count(`1`)
	for _, bad := range fixture.Invalid {
		if err := fixture.ExpireJobs(bg, q, bad); err == nil {
			t.Errorf("ExpireTenant(%q) accepted an invalid tenant", bad)
		}
	}
	if n := count(`1`); n != total {
		t.Errorf("refused ExpireTenant calls deleted %d jobs", total-n)
	}
	if n := count(`tenant IS NULL`); n != 1 {
		t.Errorf("untenanted jobs: %d, want 1", n)
	}
}

// After expiry, the tenant's idempotency key is free again: a new visitor
// given the same workspace name later is not told that its job exists.
func TestExpiryFreesTheTenantsIdempotencyKeys(t *testing.T) {
	f := newQueue(t)
	q, p, add, count := f.q, f.p, f.add, f.count
	first := add(fixture.Target, "done", "welcome")
	add("ws-b", "done", "welcome")
	fixture.WireJobs(t, p, q)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	id, created, err := q.Enqueue(inTenant(fixture.Target), "work", nil, jobs.Key("welcome"))
	if err != nil || !created || id == first {
		t.Errorf("re-enqueue after expiry: id %d (old %d) created %v err %v", id, first, created, err)
	}
	if n := count(`tenant = 'ws-b'`); n != 1 {
		t.Errorf("ws-b's keyed job: %d, want 1", n)
	}
}

// A job of the tenant that is running when Expire commits must not write
// the tenant's records back afterwards. The design deletes the running job's
// row, but nothing stops its handler. (Finding: Expire needs the queue to
// cancel the tenant's running handlers, or the handler's later Create calls
// for an expired tenant to be refused.)
func TestARunningJobCannotReviveAnExpiredTenant(t *testing.T) {
	f := newQueue(t)
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var once sync.Once
	f.q.Handle("revive", func(ctx context.Context, j jobs.Job) error {
		once.Do(func() { close(started) })
		<-release
		defer close(finished)
		g, err := f.p.Create(ctx, "notices")
		if err != nil {
			return nil // refused: the outcome this test wants
		}
		tenant, err := g.Tenant("notices")
		if err != nil {
			return nil
		}
		_, err = f.db.ExecContext(ctx, `INSERT INTO notices(ws, body) VALUES (?, 'revived')`, tenant)
		return err
	})
	if _, _, err := f.q.Enqueue(inTenant(fixture.Target), "revive", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	go f.q.Run(ctx)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not start")
	}
	fixture.WireJobs(t, f.p, f.q)
	if _, _, err := fixture.Expire(bg, f.p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not finish")
	}
	var n int
	f.db.QueryRow(`SELECT count(*) FROM notices WHERE ws = ?`, fixture.Target).Scan(&n)
	if n != 0 {
		t.Errorf("a job still running at expiry wrote %d notice(s) back into %s after Expire returned", n, fixture.Target)
	}
}

// An app that uses the job queue and forgets to register ExpireTenant with
// OnExpire still loses the tenant's jobs: the queue lives in the same
// database as the declared tables, so the kit can reach it without the app.
// (Stricter reading; see findings. If the kit decides that the app wires
// the queue itself, kitlint or testkit.Lifecycle must catch the omission
// instead, and this test moves there.)
func TestExpireReachesTheJobQueueWithoutAppWiring(t *testing.T) {
	f := newQueue(t)
	f.add(fixture.Target, "queued", "")
	f.add("ws-b", "queued", "")
	if _, _, err := fixture.Expire(bg, f.p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`tenant = ?`, fixture.Target); n != 0 {
		t.Errorf("%d job(s) of the expired tenant remain because the app did not wire the queue", n)
	}
	if n := f.count(`tenant = 'ws-b'`); n != 1 {
		t.Errorf("ws-b jobs: %d, want 1", n)
	}
}
