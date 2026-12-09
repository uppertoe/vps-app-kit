package ownership

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Expire never reaches a row outside the tenant through a foreign key that
// is not a declared child_of link (the C4 code review's probe): an
// undeclared table whose key into a tenanted table cascades or sets NULL is
// refused, deleting and changing nothing, while one that only references
// the tenant's own rows, or that would stop the delete itself, is fine.
func TestExpireRefusesACascadeOutsideChildOf(t *testing.T) {
	const yaml = "name: probe\ntitle: Probe\nsubdomain: probe\ndata_class: personal\ntenancy:\n  label: Workspace\n  global:\n    - {table: attachments, reason: The test needs a table the policy does not scope}\nrecords:\n  - {table: requests, label: Requests, owner: author_email, tenant: ws, read: private, change: private}\n  - {table: notes, label: Notes, owner: author_email, tenant: ws, read: private, change: private}\n"
	for _, c := range []struct {
		name, ddl, rows string
		refused         bool
	}{
		{"undeclared cascade", "CREATE TABLE attachments (id INTEGER PRIMARY KEY, request_id INTEGER REFERENCES requests(id) ON DELETE CASCADE, body TEXT)", "INSERT INTO attachments VALUES (1, 1, 'x')", true},
		{"undeclared set null", "CREATE TABLE attachments (id INTEGER PRIMARY KEY, request_id INTEGER REFERENCES requests(id) ON DELETE SET NULL, body TEXT)", "INSERT INTO attachments VALUES (1, 1, 'x')", true},
		{"declared, another tenant", "CREATE TABLE attachments (id INTEGER PRIMARY KEY)", "UPDATE notes SET request_id = 1 WHERE id = 2", true},
		{"declared, the same tenant", "CREATE TABLE attachments (id INTEGER PRIMARY KEY)", "UPDATE notes SET request_id = 1 WHERE id = 1", false},
		{"undeclared cascade on a unique column", "CREATE TABLE attachments (id INTEGER PRIMARY KEY, request_body TEXT REFERENCES requests(body) ON DELETE CASCADE)", "INSERT INTO attachments VALUES (1, 'r-a')", true},
		{"undeclared, other tenant's request only", "CREATE TABLE attachments (id INTEGER PRIMARY KEY, request_id INTEGER REFERENCES requests(id) ON DELETE CASCADE, body TEXT)", "INSERT INTO attachments VALUES (1, 2, 'x')", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tenancyEnv(t)
			db, err := sqlitex.Open(filepath.Join(t.TempDir(), "p.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, ws TEXT, body TEXT UNIQUE);
				CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, ws TEXT, request_id INTEGER REFERENCES requests(id) ON DELETE CASCADE);
				INSERT INTO requests VALUES (1, 'a@example.org', 'ws-a', 'r-a'), (2, 'a@example.org', 'ws-b', 'r-b');
				INSERT INTO notes VALUES (1, 'a@example.org', 'ws-a', NULL), (2, 'a@example.org', 'ws-b', NULL);
				` + c.ddl + `; ` + c.rows); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Parse([]byte(yaml))
			if err != nil {
				t.Fatal(err)
			}
			p, err := New(context.Background(), db, m)
			if err != nil {
				t.Fatal(err)
			}
			dump := func() string {
				var s string
				_ = db.QueryRow(`SELECT (SELECT group_concat(id||':'||coalesce(ws,'-'), ',') FROM requests) || '|' || (SELECT group_concat(id||':'||coalesce(request_id,'-'), ',') FROM notes) || '|' || coalesce((SELECT group_concat(id, ',') FROM attachments), '')`).Scan(&s)
				return s
			}
			before := dump()
			_, err = p.Expire(context.Background(), "ws-a")
			switch {
			case c.refused && !errors.Is(err, ErrChildElsewhere):
				t.Fatalf("Expire: %v, want ErrChildElsewhere", err)
			case c.refused && dump() != before:
				t.Fatalf("a refused Expire changed rows: %s, then %s", before, dump())
			case !c.refused && err != nil:
				t.Fatalf("Expire: %v", err)
			}
		})
	}
}
