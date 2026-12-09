package jobs

import (
	"context"
	"sync"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

func inTenant(tenant string) context.Context {
	return verified.Mark(gateway.WithIdentity(context.Background(), gateway.Identity{Email: "a@example.org", Roles: []string{"user", "admin"}, Tenant: tenant}), tenant)
}

type seen struct {
	job   Job
	id    gateway.Identity
	hadID bool
}

// A job enqueued in a tenant runs as nobody in that tenant: the handler's
// identity names the tenant and no person or role, and a payload that names
// another tenant changes nothing.
func TestAJobKeepsItsTenant(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	var mu sync.Mutex
	got := map[int64]seen{}
	q.Handle("sync", func(ctx context.Context, j Job) error {
		id, ok := gateway.From(ctx)
		mu.Lock()
		got[j.ID] = seen{job: j, id: id, hadID: ok}
		mu.Unlock()
		return nil
	})
	start(t, q)
	a, _, err := q.Enqueue(inTenant("ws-a"), "sync", []byte(`{"tenant":"ws-b","workspace":"ws-b"}`))
	if err != nil {
		t.Fatal(err)
	}
	none, _, err := q.Enqueue(context.Background(), "sync", []byte(`{"tenant":"ws-b"}`))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "both jobs", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 2 })
	ga := got[a]
	if ga.job.Tenant != "ws-a" || !ga.hadID || ga.id.Tenant != "ws-a" || ga.id.Email != "" || len(ga.id.Roles) != 0 || ga.id.Named() {
		t.Errorf("a job enqueued in ws-a ran with %+v (identity %+v)", ga.job, ga.id)
	}
	gn := got[none]
	if gn.job.Tenant != "" || gn.hadID {
		t.Errorf("a job enqueued with no identity ran with %+v and an identity %v", gn.job, gn.hadID)
	}
}

// A Key is unique within a tenant: the same key in another tenant makes a
// job of its own, and the handler sees the key as it was given.
func TestAKeyIsUniqueWithinATenant(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	a1, c1, err := q.Enqueue(inTenant("ws-a"), "sync", nil, Key("nightly"))
	if err != nil || !c1 {
		t.Fatal(c1, err)
	}
	b1, c2, err := q.Enqueue(inTenant("ws-b"), "sync", nil, Key("nightly"))
	if err != nil || !c2 || b1 == a1 {
		t.Fatalf("the same key in ws-b: id %d created %v, %v; want a job of its own", b1, c2, err)
	}
	a2, c3, err := q.Enqueue(inTenant("ws-a"), "sync", nil, Key("nightly"))
	if err != nil || c3 || a2 != a1 {
		t.Fatalf("the key again in ws-a: id %d created %v, %v; want job %d", a2, c3, err, a1)
	}
	var mu sync.Mutex
	keys := map[string]string{}
	q.Handle("sync", func(ctx context.Context, j Job) error {
		mu.Lock()
		keys[j.Tenant] = j.Key
		mu.Unlock()
		return nil
	})
	start(t, q)
	eventually(t, "both jobs", func() bool { mu.Lock(); defer mu.Unlock(); return len(keys) == 2 })
	if keys["ws-a"] != "nightly" || keys["ws-b"] != "nightly" {
		t.Fatalf("handlers saw keys %q", keys)
	}
}

// A tenant that is not a tenant identifier is refused, rather than stored.
func TestEnqueueRefusesABadTenant(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	for _, bad := range []string{"0100", "Ws-A", "a\x1fb"} {
		if _, _, err := q.Enqueue(inTenant(bad), "sync", nil); err == nil {
			t.Errorf("tenant %q accepted", bad)
		}
	}
}

// A database made before the tenant column gains it.
func TestOldQueueGainsTheTenantColumn(t *testing.T) {
	db := openDB(t, dbPath(t))
	if _, err := db.Exec(`CREATE TABLE kit_jobs (id INTEGER PRIMARY KEY, kind TEXT NOT NULL, payload BLOB NOT NULL, idem_key TEXT UNIQUE,
		state TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL, run_at INTEGER NOT NULL,
		locked_by TEXT, locked_until INTEGER, last_error TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	q := newQueue(t, db, Options{})
	if _, _, err := q.Enqueue(inTenant("ws-a"), "sync", nil); err != nil {
		t.Fatal(err)
	}
	newQueue(t, db, Options{}) // a second start finds the column already there
}

// A job with no tenant cannot take the key a tenant's job holds: a Key that
// holds the separator is refused.
func TestAKeyCannotReachAcrossTheTenantSeparator(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	a, _, err := q.Enqueue(inTenant("alpha"), "sync", nil, Key("weekly"))
	if err != nil {
		t.Fatal(err)
	}
	id, created, err := q.Enqueue(context.Background(), "sync", nil, Key("alpha\x1fweekly"))
	if err == nil && (!created || id == a) {
		t.Fatalf("a job with no tenant reached alpha's job %d through its key (got %d, created %v)", a, id, created)
	}
	if err == nil {
		t.Fatal("a key holding the tenant separator was accepted")
	}
}

// A tenant's job whose row was deleted between the claim and the run (an
// expiry in that gap found nothing to cancel) does not run.
func TestAJobExpiredAfterItsClaimDoesNotRun(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	ran := false
	q.Handle("sync", func(context.Context, Job) error { ran = true; return nil })
	if _, _, err := q.Enqueue(inTenant("ws-a"), "sync", nil); err != nil {
		t.Fatal(err)
	}
	j, ok, err := q.claim(context.Background(), "w1", []string{"sync"})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := q.ExpireTenant(context.Background(), "ws-a"); err != nil {
		t.Fatal(err)
	}
	q.run(context.Background(), "w1", j)
	if ran {
		t.Fatal("a job whose tenant expired after its claim ran")
	}
}
