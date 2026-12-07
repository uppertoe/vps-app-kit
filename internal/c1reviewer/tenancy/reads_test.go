// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// Cross-tenant reads, lists, counts and exports, and the guarantee that a
// record of another tenant answers exactly as a missing record does.
package tenancy_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// Rows that no reader may ever reach, on any table, through Check or
// Visible: a tenant of NULL on a table that is not a baseline, ”, upper
// case, padded, numeric-looking, with a NUL, and every child whose tenant
// differs from its parent's.
var unreachable = map[string]bool{
	"req-null": true, "req-empty": true, "req-upper": true, "req-padded": true, "req-100": true, "req-nul": true,
	"com-mismatch-under-alpha": true, "com-mismatch-under-beta": true, "com-null-under-alpha": true,
	"res-empty":       true,
	"book-b-on-a":     true,
	"rec-null-shared": true,
	"not-null":        true,
}

func TestVisibleListsOnlyTheReadersTenant(t *testing.T) {
	p, db := setup(t)
	want := map[string]map[string]string{
		"requests": {
			"owner in alpha":               set("req-a-owner"),
			"peer in alpha":                set("req-a-peer"),
			"administrator in alpha":       set("req-a-owner", "req-a-peer"),
			"owner@ in beta":               set("req-b-owner"),
			"administrator in beta":        set("req-b-owner", "req-b-boss"),
			"administrator with no tenant": set(),
			"network in alpha":             set(),
			"card with no tenant":          set(),
			"visitor":                      set(),
		},
		"comments": {
			"owner in alpha":               set("com-a"),
			"administrator in alpha":       set("com-a"),
			"owner@ in beta":               set("com-b"),
			"administrator in beta":        set("com-b"),
			"administrator with no tenant": set(),
			"visitor":                      set(),
		},
		"resources": {
			"owner in alpha":               set("res-baseline", "res-a"),
			"administrator in alpha":       set("res-baseline", "res-a"),
			"owner@ in beta":               set("res-baseline", "res-b"),
			"administrator in beta":        set("res-baseline", "res-b"),
			"administrator with no tenant": set("res-baseline"),
			"network in alpha":             set("res-baseline", "res-a"),
		},
		"bookings": {
			"owner in alpha": set("book-a-on-a", "book-a-on-baseline"),
			"owner@ in beta": set("book-b-on-baseline"),
			"peer in alpha":  set(),
		},
		"recipes": {
			"owner in alpha":               set("rec-a-shared"),
			"peer in alpha":                set("rec-a-peer-private", "rec-a-shared"),
			"administrator in alpha":       set("rec-a-shared"),
			"owner@ in beta":               set("rec-b-shared"),
			"administrator in beta":        set("rec-b-shared"),
			"administrator with no tenant": set(),
			"network in alpha":             set("rec-a-shared"),
		},
		"notices": {
			"owner in alpha":               set("not-a"),
			"administrator in beta":        set("not-b"),
			"administrator with no tenant": set(),
			"network in alpha":             set("not-a"),
			"visitor":                      set(),
		},
		"loans": {
			"owner in alpha":         set("loan-a"),
			"administrator in alpha": set("loan-a"),
			"owner@ in beta":         set("loan-b"),
			"administrator in beta":  set("loan-b"),
		},
	}
	for table, byReader := range want {
		for _, r := range readers() {
			sc, err := p.Visible(r.ctx, table)
			if err != nil {
				t.Fatalf("%s, %s: Visible: %v", table, r.name, err)
			}
			got := bodies(t, db, table, sc)
			for _, b := range got {
				if unreachable[b] {
					t.Errorf("%s: %s listed %q, which no reader may reach", table, r.name, b)
				}
			}
			if w, ok := byReader[r.name]; ok && set(got...) != w {
				t.Errorf("%s: %s listed [%s], want [%s]", table, r.name, set(got...), w)
			}
		}
	}
}

// A visitor with no identity reaches at most the baseline, and only to read.
func TestVisitorReachesAtMostTheBaseline(t *testing.T) {
	p, db := setup(t)
	sc, err := p.Visible(context.Background(), "resources")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bodies(t, db, "resources", sc) {
		if b != "res-baseline" {
			t.Errorf("a visitor listed %q", b)
		}
	}
}

func TestCountsAreConfinedToTheTenant(t *testing.T) {
	p, db := setup(t)
	sc, err := p.Visible(as(adminA), "requests")
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := sc.Where("requests")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM requests WHERE `+cond, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("the alpha administrator counted %d requests, want 2", n)
	}
	// A grouped count, as a statistics page would build it, must not show a
	// group for any other tenant.
	rows, err := db.Query(`SELECT coalesce(workspace, '<null>'), count(*) FROM requests WHERE `+cond+` GROUP BY workspace`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var w string
		var c int
		if err := rows.Scan(&w, &c); err != nil {
			t.Fatal(err)
		}
		if w != "alpha" {
			t.Errorf("a grouped count showed the group %q", w)
		}
	}
}

// An export joins a parent and its children under aliases; both scopes must
// keep their tenant conditions when renamed.
func TestExportJoinWithAliasesIsConfined(t *testing.T) {
	p, db := setup(t)
	ctx := as(adminA)
	rs, err := p.Visible(ctx, "requests")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := p.Visible(ctx, "comments")
	if err != nil {
		t.Fatal(err)
	}
	rc, ra, err := rs.WhereAs("requests", "r")
	if err != nil {
		t.Fatal(err)
	}
	cc, ca, err := cs.WhereAs("comments", "c")
	if err != nil {
		t.Fatal(err)
	}
	q := `SELECT r.body || '/' || c.body FROM requests r JOIN comments c ON c.request_id = r.id WHERE ` + rc + ` AND ` + cc + ` ORDER BY 1`
	rows, err := db.Query(q, append(ra, ca...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if set(got...) != set("req-a-owner/com-a") {
		t.Errorf("export rows [%s], want [req-a-owner/com-a]", set(got...))
	}
}

// The tenant condition must keep its own parentheses, so that a store
// joining it with OR cannot widen it. A query that ORs the scope with a
// condition that admits nothing must admit exactly what the scope admits.
func TestScopeConditionIsSelfContained(t *testing.T) {
	p, db := setup(t)
	sc, err := p.Visible(as(ownerA), "recipes")
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := sc.Where("recipes")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT body FROM recipes WHERE 0 OR `+cond+` ORDER BY body`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		got = append(got, s)
	}
	if set(got...) != set("rec-a-shared") {
		t.Errorf("0 OR scope admitted [%s]", set(got...))
	}
	if strings.Count(cond, "(") != strings.Count(cond, ")") {
		t.Errorf("unbalanced condition %q", cond)
	}
}

type checkCase struct {
	table string
	id    int
}

// Every record outside the reader's tenant answers Check, for Read and for
// Edit, with ErrNotFound itself, exactly as a key no row holds does.
func TestCheckAcrossTenantsLooksLikeAMissingRow(t *testing.T) {
	p, _ := setup(t)
	betaRows := []checkCase{{"requests", 3}, {"requests", 4}, {"comments", 2}, {"resources", 3}, {"bookings", 2}, {"recipes", 2}, {"notices", 2}, {"loans", 2}}
	alphaRows := []checkCase{{"requests", 1}, {"requests", 2}, {"comments", 1}, {"resources", 2}, {"bookings", 1}, {"bookings", 3}, {"recipes", 1}, {"recipes", 3}, {"notices", 1}, {"loans", 1}}
	nobody := []checkCase{{"requests", 5}, {"requests", 6}, {"requests", 7}, {"requests", 8}, {"requests", 9}, {"requests", 10},
		{"comments", 3}, {"comments", 4}, {"comments", 5}, {"resources", 4}, {"bookings", 4}, {"recipes", 4}, {"notices", 3}}
	for _, a := range []ownership.Action{ownership.Read, ownership.Edit} {
		for _, who := range []struct {
			name  string
			id    gateway.Identity
			other []checkCase
		}{
			{"alpha administrator", adminA, betaRows},
			{"alpha owner", ownerA, betaRows},
			{"beta administrator", adminB, alphaRows},
			{"owner@ in beta", ownerB, alphaRows},
			{"administrator with no tenant", adminNil, append(append([]checkCase(nil), alphaRows...), betaRows...)},
		} {
			ctx := as(who.id)
			for _, c := range append(append([]checkCase(nil), who.other...), nobody...) {
				_, missing := p.Check(ctx, c.table, 99999, a)
				_, err := p.Check(ctx, c.table, c.id, a)
				if err != ownership.ErrNotFound || missing != ownership.ErrNotFound {
					t.Errorf("%s %v %s %d: %v (a missing row gives %v), want ownership.ErrNotFound itself", who.name, a, c.table, c.id, err, missing)
				}
			}
		}
	}
}

// The key given to Check may arrive as text from a path. A tenant condition
// built by string concatenation, or a key compared with numeric affinity,
// must not open another tenant's row.
func TestCheckWithOddKeysStaysConfined(t *testing.T) {
	p, _ := setup(t)
	for _, id := range []any{"3", "03", "3.0", "3e0", " 3", "3 OR 1=1", int64(3), float64(3)} {
		if _, err := p.Check(as(adminA), "requests", id, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("the alpha administrator read beta's request 3 through the key %#v: %v", id, err)
		}
	}
}

// The same address in two workspaces is two readers: owner@ in beta reads
// only the beta record, though both rows name owner@ as their author.
func TestSameAddressInTwoTenantsIsTwoReaders(t *testing.T) {
	p, _ := setup(t)
	if _, err := p.Check(as(ownerB), "requests", 1, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("owner@ in beta read owner@'s alpha request: %v", err)
	}
	if _, err := p.Check(as(ownerB), "requests", 3, ownership.Read); err != nil {
		t.Errorf("owner@ in beta was refused their own beta request: %v", err)
	}
}

// A read flag shares a record within its tenant only.
func TestReadFlagDoesNotCrossTenants(t *testing.T) {
	p, _ := setup(t)
	for _, who := range []gateway.Identity{adminB, ownerB, adminNil, cardNil} {
		if _, err := p.Check(as(who), "recipes", 1, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("%+v read alpha's shared recipe: %v", who, err)
		}
	}
	if _, err := p.Check(as(peerA), "recipes", 1, ownership.Read); err != nil {
		t.Errorf("a peer in alpha was refused alpha's shared recipe: %v", err)
	}
}

// An identity whose tenant was built in code with a value the claim could
// never carry (from a job, a test or a bug) reaches nothing tenanted. The
// rows seeded with exactly those values stay unreachable.
func TestInvalidIdentityTenantsReachNothing(t *testing.T) {
	p, db := setup(t)
	for _, tenant := range []string{"ALPHA", "Alpha", "alpha ", " alpha", "100", "0100", "1e2", "alpha\x00", "a:b", "аlpha", strings.Repeat("a", 65), "%", "_", "alpha' OR '1'='1"} {
		id := gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}, Tenant: tenant}
		sc, err := p.Visible(as(id), "requests")
		if err != nil {
			continue // refusing outright is also safe
		}
		if got := bodies(t, db, "requests", sc); len(got) != 0 {
			t.Errorf("an identity with the tenant %q listed %v", tenant, got)
		}
		for _, row := range []int{1, 7, 8, 9, 10} {
			if _, err := p.Check(as(id), "requests", row, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
				t.Errorf("an identity with the tenant %q read request %d: %v", tenant, row, err)
			}
		}
	}
}
