package ownership

import (
	"context"
	"database/sql"

	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// A parent permission fixture with a child table and a
// table whose records an administrator adds for someone else.
const teamChildManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
  - table: loans
    label: Loans
    owner: borrower_email
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
`

const teamChildSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, body TEXT NOT NULL);
INSERT INTO requests(id, author_email, body) VALUES (1, 'owner@example.org', 'a'), (2, 'peer@example.org', 'b');
INSERT INTO comments(id, request_id, body) VALUES (1, 1, 'c-a'), (2, 2, 'c-b');
`

func teamChildSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(teamChildSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamChildManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func visibleKeys(t *testing.T, p *Policy, db *sql.DB, ctx context.Context, table string) string {
	t.Helper()
	sc, err := p.Visible(ctx, table)
	if err != nil {
		t.Fatal(err)
	}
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
