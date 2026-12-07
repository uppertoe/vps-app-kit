// target: internal/c4reviewer/hooks (package hooks_test)
//
// Reviewer tests for C4: hooks registered with ownership.OnExpire, and the
// job queue's ExpireTenant. OnExpire is package-level in the design, so this
// binary is the only one that registers hooks for these tests (see
// fixture.SetHooks).
package hooks_test

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
)

var bg = context.Background()

// Hooks run after the transaction commits: a hook that reads the database
// sees the tenant's rows already gone. With one connection, a hook run
// inside the transaction would wait for it and time out here instead.
func TestHooksRunAfterCommit(t *testing.T) {
	p, db := fixture.Setup(t)
	var seen atomic.Int64
	seen.Store(-1)
	var ran atomic.Int32
	fixture.SetHooks(t, p, func(ctx context.Context, tenant string) error {
		ran.Add(1)
		qctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var n int64
		if err := db.QueryRowContext(qctx, `SELECT count(*) FROM requests WHERE ws = ?`, tenant).Scan(&n); err != nil {
			return err
		}
		seen.Store(n)
		return nil
	})
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatalf("Expire: %v (a hook run inside the transaction cannot read the database)", err)
	}
	if ran.Load() != 1 {
		t.Fatalf("hook ran %d times, want 1", ran.Load())
	}
	if seen.Load() != 0 {
		t.Errorf("the hook saw %d of the tenant's requests; it ran before the commit", seen.Load())
	}
}

// Each hook receives exactly the tenant expired, and a context carrying no
// identity: a hook cannot act as anyone.
func TestHooksReceiveTheTenantAndNoIdentity(t *testing.T) {
	p, _ := fixture.Setup(t)
	var got []string
	var hadIdentity bool
	fixture.SetHooks(t, p, func(ctx context.Context, tenant string) error {
		got = append(got, tenant)
		if _, ok := gateway.From(ctx); ok {
			hadIdentity = true
		}
		return nil
	})
	ctx := gateway.WithIdentity(bg, gateway.Identity{Email: "boss@example.org", Roles: []string{"user", "admin"}, Tenant: "ws-b"})
	if _, _, err := fixture.Expire(ctx, p, "ws_a"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "ws_a" {
		t.Errorf("hook received %q, want [ws_a]", got)
	}
	if hadIdentity {
		t.Error("the hook's context carries the caller's identity; Expire is not request-scoped")
	}
}

// Hooks never run when Expire refuses or rolls back: an invalid tenant, a
// failing statement, or Usage.
func TestHooksDoNotRunWhenNothingWasCommitted(t *testing.T) {
	p, db := fixture.Setup(t)
	var ran atomic.Int32
	fixture.SetHooks(t, p, func(context.Context, string) error { ran.Add(1); return nil })
	for _, bad := range []string{"", "WS-A", "%", "ws-a\x00"} {
		fixture.Expire(bg, p, bad)
	}
	fixture.Usage(bg, p, fixture.Target)
	fixture.Exec(t, db, `CREATE TRIGGER boom BEFORE DELETE ON requests WHEN OLD.ws = 'ws-a' BEGIN SELECT RAISE(ABORT, 'no'); END`)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err == nil {
		t.Fatal("Expire succeeded through the trigger")
	}
	if ran.Load() != 0 {
		t.Errorf("a hook ran %d times although nothing was committed", ran.Load())
	}
}

// A hook error is returned, the rows are already gone, and a repeated
// Expire reports zero rows and runs the hook again, so the Front desk can
// retry until it succeeds.
func TestHookErrorIsReturnedAndARepeatRetriesTheHook(t *testing.T) {
	p, db := fixture.Setup(t)
	boom := errors.New("cache unavailable")
	var calls atomic.Int32
	fixture.SetHooks(t, p, func(context.Context, string) error {
		if calls.Add(1) == 1 {
			return boom
		}
		return nil
	})
	before := fixture.Rows(t, db)
	_, _, err := fixture.Expire(bg, p, fixture.Target)
	if !errors.Is(err, boom) {
		t.Fatalf("Expire returned %v, want the hook's error", err)
	}
	fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Target)
	_, total, err := fixture.Expire(bg, p, fixture.Target)
	if err != nil || total != 0 {
		t.Errorf("repeat: total %d err %v, want 0 and no error", total, err)
	}
	if calls.Load() != 2 {
		t.Errorf("hook ran %d times over two Expire calls, want 2", calls.Load())
	}
}

// When one registered hook fails, the others still run, so a failing cache
// hook cannot leave the tenant's jobs behind. (Stricter reading; see
// findings.) Two raw hooks are registered for the rest of this binary, so
// each checks a switch that only this test turns on.

func TestEveryHookRunsWhenOneFails(t *testing.T) {
	p, _ := fixture.Setup(t)
	var secondRuns atomic.Int32
	fixture.RegisterRaw(p, func(context.Context, string) error { return errors.New("first hook fails") })
	fixture.RegisterRaw(p, func(context.Context, string) error { secondRuns.Add(1); return nil })
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err == nil {
		t.Error("Expire hid the first hook's error")
	}
	if secondRuns.Load() != 1 {
		t.Errorf("the second hook ran %d times after the first failed, want 1", secondRuns.Load())
	}
}

// Hooks registered for one app's policy must not run for another policy
// on another database in the same process. The design's package-level
// OnExpire cannot tell them apart. (Finding: make OnExpire a Policy method,
// or pass the policy to the hook.)
func TestAHookIsScopedToItsPolicy(t *testing.T) {
	p1, _ := fixture.Setup(t) // whose hook this is
	p2, _ := fixture.Setup(t)
	var forP1 atomic.Int32
	fixture.SetHooks(t, p1, func(context.Context, string) error { forP1.Add(1); return nil })
	if _, _, err := fixture.Expire(bg, p2, fixture.Target); err != nil {
		t.Fatal(err)
	}
	if forP1.Load() != 0 {
		t.Errorf("a hook registered while p1 was in use ran for p2's Expire (%d times); OnExpire is process-wide", forP1.Load())
	}
}

// helpers for the jobs tests
func countJobs(t *testing.T, db *sql.DB, where string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kit_jobs WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
