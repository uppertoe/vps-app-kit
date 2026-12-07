package ownership

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func scopeKeys(t *testing.T, db *sql.DB, sc Scope, table string) string {
	t.Helper()
	cond, args, err := sc.Where(table)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT id FROM "`+table+`" WHERE `+cond+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		out = append(out, id)
	}
	return strings.Join(out, ",")
}

// VisibleUnder narrows Visible's scope to the records under the parent the
// Grant names, inside the scope's own condition.
func TestVisibleUnderNarrowsToTheParent(t *testing.T) {
	p, db := tenantChildSetup(t)
	if _, err := db.Exec(`INSERT INTO requests(id, author_email, workspace, body) VALUES (3, 'owner@example.org', 'ws-a', 'a2');
		INSERT INTO comments(id, request_id, workspace, body) VALUES (4, 3, 'ws-a', 'c-a2')`); err != nil {
		t.Fatal(err)
	}
	for _, a := range []Action{Read, Edit} {
		g, err := p.Check(as(adminA), "requests", 1, a)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := p.VisibleUnder(as(adminA), "comments", g)
		if err != nil {
			t.Fatal(err)
		}
		if got := scopeKeys(t, db, sc, "comments"); got != "1" {
			t.Errorf("%v: comments under request 1 are %q, want 1 (not 4, under request 3, nor 3, in another tenant)", a, got)
		}
		cond, _, _ := sc.Where("comments")
		if !strings.Contains(cond, `"comments"."request_id" = ?`) {
			t.Errorf("the scope's condition does not name the parent's key: %s", cond)
		}
	}
	if got := visibleKeys(t, p, db, as(adminA), "comments"); got != "1,4" {
		t.Errorf("Visible changed: %q", got)
	}
}

// VisibleUnder takes only a Grant from Check on the child's own parent.
func TestVisibleUnderRefusesEveryOtherGrant(t *testing.T) {
	resetRegistry(t)
	p, _ := tenantChildSetup(t)
	ctx := as(adminA)
	checked, err := p.Check(ctx, "requests", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	created, err := p.Create(ctx, "requests")
	if err != nil {
		t.Fatal(err)
	}
	under, err := p.CreateUnder(ctx, "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	loan, err := p.Create(ctx, "loans")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		table string
		g     Grant
	}{
		"the zero Grant":                  {"comments", Grant{}},
		"a Grant from Unrestricted":       {"comments", Everyone{table: "requests"}.Grant(1, Read)},
		"a Grant from Create":             {"comments", created},
		"a Grant from CreateUnder":        {"comments", under},
		"a Grant on another table":        {"comments", loan},
		"a table that is not a child":     {"loans", checked},
		"a Grant for the child's own row": {"comments", mustReadGrant(t, p, ctx, "comments", 1)},
	} {
		if sc, err := p.VisibleUnder(ctx, c.table, c.g); err == nil {
			t.Errorf("%s: VisibleUnder answered a scope %+v", name, sc)
		}
	}
	if _, err := p.VisibleUnder(context.Background(), "nosuch", checked); err == nil {
		t.Error("VisibleUnder accepted an undeclared table")
	}
}

func mustReadGrant(t *testing.T, p *Policy, ctx context.Context, table string, id any) Grant {
	t.Helper()
	g, err := p.Check(ctx, table, id, Read)
	if err != nil {
		t.Fatal(err)
	}
	return g
}
