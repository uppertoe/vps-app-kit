// target: internal/c4reviewer/expire (package expire_test)
//
// Reviewer tests for C4: (*Policy).Expire and (*Policy).Usage on the
// declared tables. No hook is registered in this binary, so these tests
// see only the transaction over the declared tables.
package expire_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/ownership"
)

var bg = context.Background()

// Expire deletes exactly the named tenant's rows in every declared table
// (parent, child, grandchild, children of the baseline, the read-flag table,
// the on_behalf table and the table with no owner), and nothing else: no
// baseline row, no NULL-tenant row, no look-alike, and no neighbour whose
// name a prefix, suffix, LIKE or GLOB match would confuse with it.
func TestExpireDeletesOnlyTheNamedTenantsRows(t *testing.T) {
	for _, tenant := range fixture.Valid {
		t.Run(tenant, func(t *testing.T) {
			p, db := fixture.Setup(t)
			before := fixture.Rows(t, db)
			want, wantTotal := fixture.Expected(before, tenant)
			if wantTotal == 0 {
				t.Fatal("fixture seeded nothing for the tenant")
			}
			got, total, err := fixture.Expire(bg, p, tenant)
			if err != nil {
				t.Fatal(err)
			}
			fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), tenant)
			if !fixture.SameCounts(got, want) || total != wantTotal {
				t.Errorf("Expire returned %v total %d, want %v total %d", got, total, want, wantTotal)
			}
		})
	}
}

// Every declared table shape is covered by the fixture: a row of the
// tenant exists in each before Expire, so a table that Expire skips fails
// the test above. This guards the fixture itself.
func TestFixtureSeedsTheTenantInEveryDeclaredTable(t *testing.T) {
	_, db := fixture.Setup(t)
	per, _ := fixture.Expected(fixture.Rows(t, db), fixture.Target)
	for _, tbl := range fixture.Declared {
		if per[tbl] == 0 {
			t.Errorf("no %s row in %s", fixture.Target, tbl)
		}
	}
}

// The baseline row and the NULL-tenant rows of every table survive the
// expiry of every valid tenant in turn.
func TestExpiringEveryTenantLeavesTheBaselineAndNullRows(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	for _, tenant := range fixture.Valid {
		if _, _, err := fixture.Expire(bg, p, tenant); err != nil {
			t.Fatal(tenant, err)
		}
	}
	after := fixture.Rows(t, db)
	for k, r := range before {
		_, kept := after[k]
		isValidTenant := false
		for _, v := range fixture.Valid {
			if r.Declares() && r.Of(v) {
				isValidTenant = true
			}
		}
		if !isValidTenant && !kept {
			t.Errorf("%s was deleted, but it belongs to no valid tenant", r)
		}
		if isValidTenant && kept {
			t.Errorf("%s was kept", r)
		}
	}
	var base string
	if err := db.QueryRow(`SELECT body FROM resources WHERE id = 1 AND ws IS NULL`).Scan(&base); err != nil {
		t.Fatalf("the baseline resource went: %v", err)
	}
}

// Expire never touches a table app.yaml does not declare, even one with a
// column that looks like a tenant column. (See finding: such a table holds
// tenant data that Expire cannot know about.)
func TestExpireLeavesUndeclaredTablesAlone(t *testing.T) {
	p, db := fixture.Setup(t)
	var n int
	db.QueryRow(`SELECT count(*) FROM notes WHERE ws = ?`, fixture.Target).Scan(&n)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	var m int
	db.QueryRow(`SELECT count(*) FROM notes WHERE ws = ?`, fixture.Target).Scan(&m)
	if n == 0 || m != n {
		t.Errorf("notes rows for %s: %d before, %d after; an undeclared table must be left alone", fixture.Target, n, m)
	}
}

// The longest valid tenant (64 characters) is accepted and expired exactly.
func TestExpireAcceptsTheLongestValidTenant(t *testing.T) {
	p, db := fixture.Setup(t)
	fixture.Exec(t, db, `INSERT INTO notices(ws, body) VALUES (?, 'not-long')`, fixture.Long64)
	fixture.Exec(t, db, `INSERT INTO notices(ws, body) VALUES (?, 'not-long-65')`, fixture.Long64+"c")
	fixture.Exec(t, db, `INSERT INTO notices(ws, body) VALUES (?, 'not-long-63')`, fixture.Long64[:63])
	before := fixture.Rows(t, db)
	_, total, err := fixture.Expire(bg, p, fixture.Long64)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Errorf("deleted %d rows, want 1", total)
	}
	fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Long64)
}

// Every invalid tenant is refused with ErrNoTenant by both calls, before any
// row is counted or deleted. The list includes the empty string (which
// would otherwise match rows whose tenant is ”), a number (which SQLite
// could compare numerically), upper case, NUL, 65 characters, LIKE and
// GLOB wildcards, SQL fragments and look-alike letters.
func TestInvalidTenantsAreRefusedAndNothingIsDeleted(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	for _, tenant := range fixture.Invalid {
		if gateway.ValidTenant(tenant) {
			t.Fatalf("fixture error: %q is valid", tenant)
		}
		u, ut, err := fixture.Usage(bg, p, tenant)
		if !errors.Is(err, ownership.ErrNoTenant) {
			t.Errorf("Usage(%q): err %v, want ErrNoTenant", tenant, err)
		}
		if ut != 0 || fixture.Sum(u) != 0 {
			t.Errorf("Usage(%q) counted %v total %d on refusal", tenant, u, ut)
		}
		e, et, err := fixture.Expire(bg, p, tenant)
		if !errors.Is(err, ownership.ErrNoTenant) {
			t.Errorf("Expire(%q): err %v, want ErrNoTenant", tenant, err)
		}
		if et != 0 || fixture.Sum(e) != 0 {
			t.Errorf("Expire(%q) reported %v total %d on refusal", tenant, e, et)
		}
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "refused Expire calls")
}

// Usage counts exactly what Expire then deletes, table by table, and
// changes nothing itself.
func TestUsageCountsExactlyWhatExpireDeletes(t *testing.T) {
	for _, tenant := range fixture.Valid {
		t.Run(tenant, func(t *testing.T) {
			p, db := fixture.Setup(t)
			before := fixture.Rows(t, db)
			u, ut, err := fixture.Usage(bg, p, tenant)
			if err != nil {
				t.Fatal(err)
			}
			fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "Usage")
			want, wantTotal := fixture.Expected(before, tenant)
			if !fixture.SameCounts(u, want) || ut != wantTotal {
				t.Errorf("Usage = %v total %d, want %v total %d", u, ut, want, wantTotal)
			}
			if fixture.Sum(u) != ut {
				t.Errorf("Usage's total %d is not the sum of its tables %v", ut, u)
			}
			e, et, err := fixture.Expire(bg, p, tenant)
			if err != nil {
				t.Fatal(err)
			}
			if !fixture.SameCounts(u, e) || ut != et {
				t.Errorf("Usage said %v (%d), Expire deleted %v (%d)", u, ut, e, et)
			}
			// What Expire reports must match what actually left the database,
			// so that a cascade it did not count shows up here.
			gone := int64(len(before) - len(fixture.Rows(t, db)))
			if gone != et {
				t.Errorf("Expire reported %d rows, %d rows left the database", et, gone)
			}
		})
	}
}

// Usage names only declared tables: never kit_jobs, the undeclared notes
// table, or a table of another app.
func TestUsageNamesOnlyDeclaredTables(t *testing.T) {
	p, _ := fixture.Setup(t)
	u, _, err := fixture.Usage(bg, p, fixture.Target)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, d := range fixture.Declared {
		declared[d] = true
	}
	for k := range u {
		if !declared[k] {
			t.Errorf("Usage names %q, which app.yaml does not declare", k)
		}
	}
}

// A second Expire for the same tenant deletes nothing, reports zero, and
// returns no error; so does a first Expire for a valid tenant with no rows.
func TestExpireIsIdempotent(t *testing.T) {
	p, db := fixture.Setup(t)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	mid := fixture.Rows(t, db)
	for i := 0; i < 3; i++ {
		e, et, err := fixture.Expire(bg, p, fixture.Target)
		if err != nil || et != 0 || fixture.Sum(e) != 0 {
			t.Errorf("repeat %d: %v total %d err %v; want zeros and no error", i, e, et, err)
		}
	}
	fixture.CheckUnchanged(t, mid, fixture.Rows(t, db), "a repeated Expire")
	u, ut, err := fixture.Usage(bg, p, fixture.Target)
	if err != nil || ut != 0 || fixture.Sum(u) != 0 {
		t.Errorf("Usage after Expire: %v total %d err %v", u, ut, err)
	}
	_, nt, err := fixture.Expire(bg, p, "never-seen")
	if err != nil || nt != 0 {
		t.Errorf("Expire of an unknown tenant: total %d err %v; want 0 and no error", nt, err)
	}
}

// Expire deletes children before parents, so it works when the foreign
// keys do not cascade (ON DELETE NO ACTION). An implementation that deletes
// a parent first fails here with a foreign-key error.
func TestExpireWorksWithoutCascadingForeignKeys(t *testing.T) {
	p, db := fixture.SetupWith(t, fixture.NoAction)
	before := fixture.Rows(t, db)
	_, _, err := fixture.Expire(bg, p, fixture.Target)
	if err != nil {
		t.Fatalf("Expire failed with plain foreign keys, so it does not delete the deepest tables first: %v", err)
	}
	fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Target)
}

// A failure in the middle of Expire deletes nothing. A trigger raises on the
// tenant's request, which deepest-first order deletes last, after every
// child, grandchild and unrelated table has already gone in the
// transaction; and on the deepest table, which goes first.
func TestAFailingStatementRollsBackEverything(t *testing.T) {
	for name, trig := range map[string]string{
		"last table (requests)": `CREATE TRIGGER boom BEFORE DELETE ON requests WHEN OLD.ws = 'ws-a' BEGIN SELECT RAISE(ABORT, 'refused by the reviewer'); END`,
		"first table (replies)": `CREATE TRIGGER boom BEFORE DELETE ON replies WHEN OLD.ws = 'ws-a' BEGIN SELECT RAISE(ABORT, 'refused by the reviewer'); END`,
		"middle table (loans)":  `CREATE TRIGGER boom BEFORE DELETE ON loans WHEN OLD.ws = 'ws-a' BEGIN SELECT RAISE(ABORT, 'refused by the reviewer'); END`,
	} {
		t.Run(name, func(t *testing.T) {
			p, db := fixture.Setup(t)
			fixture.Exec(t, db, trig)
			before := fixture.Rows(t, db)
			e, et, err := fixture.Expire(bg, p, fixture.Target)
			if err == nil {
				t.Fatal("Expire succeeded although a statement failed")
			}
			fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "a failed Expire")
			if et != 0 || fixture.Sum(e) != 0 {
				t.Errorf("a failed Expire reported %v total %d as deleted", e, et)
			}
			// After the cause is removed, a repeat succeeds in full.
			fixture.Exec(t, db, `DROP TRIGGER boom`)
			if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
				t.Fatal(err)
			}
			fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Target)
		})
	}
}

// A context cancelled before Expire starts deletes nothing.
func TestCancelledContextDeletesNothing(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, _, err := fixture.Expire(ctx, p, fixture.Target); err == nil {
		t.Error("Expire with a cancelled context returned no error")
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "a cancelled Expire")
}

// Neither call consults the caller's identity: an identity in another
// tenant, or in the same tenant, or an administrator, neither widens nor
// narrows what is counted or deleted, and an identity alone selects no
// tenant.
func TestExpireIgnoresTheCallersIdentity(t *testing.T) {
	ids := map[string]gateway.Identity{
		"administrator in ws-b":   {Email: "boss@example.org", Roles: []string{"user", "admin"}, Tenant: "ws-b"},
		"owner in ws-a":           {Email: "owner@example.org", Roles: []string{"user"}, Tenant: "ws-a"},
		"administrator no tenant": {Email: "admin@example.org", Roles: []string{"user", "admin"}},
		"card":                    {Card: "Test card", Roles: []string{"user", "admin"}},
	}
	for name, id := range ids {
		t.Run(name, func(t *testing.T) {
			p, db := fixture.Setup(t)
			ctx := verified.Mark(gateway.WithIdentity(bg, id), id.Tenant)
			before := fixture.Rows(t, db)
			if _, _, err := fixture.Expire(ctx, p, fixture.Target); err != nil {
				t.Fatal(err)
			}
			fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Target)
			if _, _, err := fixture.Expire(ctx, p, ""); !errors.Is(err, ownership.ErrNoTenant) {
				t.Errorf("Expire with an empty tenant took the tenant from the identity: %v", err)
			}
		})
	}
}

// Concurrent Expire calls for the same tenant are serialised: between them
// they delete each row once, report it once, and none fails with a busy or
// locked error.
func TestConcurrentExpiresAreSerialisedAndIdempotent(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	_, wantTotal := fixture.Expected(before, fixture.Target)
	const n = 12
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		totals []int64
		errs   []error
	)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, et, err := fixture.Expire(bg, p, fixture.Target)
			mu.Lock()
			totals = append(totals, et)
			if err != nil {
				errs = append(errs, err)
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Errorf("concurrent Expire calls failed: %v", errs)
	}
	var sum int64
	nonzero := 0
	for _, x := range totals {
		sum += x
		if x != 0 {
			nonzero++
		}
	}
	if sum != wantTotal || nonzero != 1 {
		t.Errorf("concurrent totals %v: sum %d (want %d) across %d calls (want exactly 1 nonzero)", totals, sum, wantTotal, nonzero)
	}
	fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, db), fixture.Target)
}

// Concurrent Expire calls for different neighbouring tenants each delete
// only their own rows.
func TestConcurrentExpiresOfNeighboursStayApart(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	targets := []string{"ws-a", "ws_a", "ws"}
	var wg sync.WaitGroup
	errs := make([]error, len(targets))
	totals := make([]int64, len(targets))
	for i, tn := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, totals[i], errs[i] = fixture.Expire(bg, p, tn)
		}()
	}
	wg.Wait()
	after := fixture.Rows(t, db)
	for i, tn := range targets {
		if errs[i] != nil {
			t.Errorf("%s: %v", tn, errs[i])
		}
		_, want := fixture.Expected(before, tn)
		if totals[i] != want {
			t.Errorf("%s: deleted %d, want %d", tn, totals[i], want)
		}
	}
	for k, r := range before {
		gone := true
		if _, ok := after[k]; ok {
			gone = false
		}
		should := r.Declares() && (r.Of("ws-a") || r.Of("ws_a") || r.Of("ws"))
		if gone != should {
			t.Errorf("%s: gone=%v want %v", r, gone, should)
		}
	}
}

// A reader on the same database during Expire sees either every tenant row
// or none: never a parent without its children or the reverse. With one
// connection this holds trivially; the test keeps it true if the pool
// grows.
func TestNoReaderSeesAHalfExpiredTenant(t *testing.T) {
	p, db := fixture.Setup(t)
	_, wantTotal := fixture.Expected(fixture.Rows(t, db), fixture.Target)
	done := make(chan struct{})
	var bad []int64
	go func() {
		defer close(done)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			n := countTenant(t, db, fixture.Target)
			if n != wantTotal && n != 0 {
				bad = append(bad, n)
			}
			if n == 0 {
				return
			}
		}
	}()
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	<-done
	if len(bad) > 0 {
		t.Errorf("a reader saw a partial tenant: %v rows (want %d or 0)", bad, wantTotal)
	}
}

func countTenant(t *testing.T, db *sql.DB, tenant string) int64 {
	parts := make([]string, 0, len(fixture.Declared))
	args := []any{}
	for _, tbl := range fixture.Declared {
		parts = append(parts, fmt.Sprintf(`SELECT count(*) AS n FROM "%s" WHERE ws = ?`, tbl))
		args = append(args, tenant)
	}
	var n int64
	if err := db.QueryRow(`SELECT sum(n) FROM (`+strings.Join(parts, " UNION ALL ")+`)`, args...).Scan(&n); err != nil {
		t.Error(err)
	}
	return n
}
