package ownership

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

func assignmentFixture(t *testing.T) (*Policy, *teamstore.Store) {
	t.Helper()
	m := strings.Replace(filesManifest, "roles:\n", "roles:\n  - name: volunteer\n    label: Volunteer\n", 1)
	m = strings.Replace(m, "    owner: author_email", "    assignee: {column: assignee_email, role: volunteer}\n    owner: author_email", 1)
	m += "  - table: notes\n    label: Notes\n    child_of: requests\n    parent: request_id\n    read: role:admin\n    change: role:admin\n"
	migrations := fstest.MapFS{
		"0001_requests.sql":   filesMigrations["0001_requests.sql"],
		"0002_assignment.sql": {Data: []byte("ALTER TABLE requests ADD COLUMN assignee_email TEXT; CREATE TABLE notes (id TEXT PRIMARY KEY, request_id TEXT NOT NULL REFERENCES requests(id), body TEXT NOT NULL);")},
	}
	p, st, _ := filesSetupFor(t, m, migrations, "ws-a", "ws-b")
	return p, st
}

func TestAssignmentCheckedAtTheStatement(t *testing.T) {
	p, st := assignmentFixture(t)
	worker := gateway.Identity{Team: "ws-a", Email: "worker@example.org", Roles: []string{"user", "volunteer"}}
	ctx := as(worker)
	second := worker
	second.Email = "other@example.org"
	cross := worker
	cross.Team = "ws-b"
	member := worker
	member.Roles = []string{"user"}
	manager := worker
	manager.Roles = []string{"user", "admin", "volunteer"}
	write := func(c context.Context, query string, args ...any) {
		t.Helper()
		if err := st.Tx(c, func(tx *sql.Tx) error { _, err := tx.ExecContext(c, query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []context.Context{ctx, as(cross)} {
		write(c, `INSERT INTO requests(id,author_email,assignee_email,body) VALUES ('r',?,?, 'resolved'),('mine',?,NULL,'resolved'),('peer',?,?, 'resolved')`, ownerA.Email, worker.Email, worker.Email, ownerA.Email, second.Email)
		write(c, `INSERT INTO comments VALUES ('k','r','comment')`)
		write(c, `INSERT INTO notes VALUES ('n','r','internal')`)
	}
	for _, tc := range []struct {
		actor   gateway.Identity
		key     string
		action  Action
		allowed bool
	}{
		{worker, "r", Read, true}, {worker, "r", Edit, true}, {second, "r", Read, false}, {second, "peer", Edit, true},
		{worker, "mine", Read, false}, {worker, "mine", Edit, false}, {worker, "mine", EditOwn, true}, {worker, "r", EditOwn, false},
		{member, "r", Edit, false}, {member, "mine", Read, true}, {manager, "peer", Edit, true}, {manager, "peer", EditOwn, false},
		{ownerA, "r", EditOwn, true},
	} {
		_, err := p.Check(as(tc.actor), "requests", tc.key, tc.action)
		if (err == nil) != tc.allowed || (err != nil && !errors.Is(err, ErrNotFound)) {
			t.Errorf("%s %v on %s with %v: %v", tc.actor.Email, tc.action, tc.key, tc.actor.Roles, err)
		}
	}
	if _, err := p.Check(ctx, "notes", "n", Read); !errors.Is(err, ErrNotFound) {
		t.Errorf("worker read an internal note: %v", err)
	}
	if _, err := p.CreateUnder(ctx, "notes", "r"); !errors.Is(err, ErrNotFound) {
		t.Errorf("worker could add an internal note: %v", err)
	}
	if _, err := p.Check(as(manager), "notes", "n", Read); err != nil {
		t.Errorf("manager could not read an internal note: %v", err)
	}
	check := func(table, key string, action Action) Grant {
		t.Helper()
		g, err := p.Check(ctx, table, key, action)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	read := check("requests", "r", Read)
	edit := check("requests", "r", Edit)
	confirm := check("requests", "mine", EditOwn)
	child := check("comments", "k", Read)
	list, err := p.Visible(ctx, "requests")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := p.VisibleUnder(ctx, "comments", read)
	if err != nil {
		t.Fatal(err)
	}
	add, err := p.CreateUnder(ctx, "comments", "r")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(err error) {
		t.Helper()
		if !errors.Is(err, ErrNoGrant) {
			t.Errorf("expected ErrNoGrant, got %v", err)
		}
	}
	for _, g := range []Grant{read, child, edit, confirm} {
		_, err := g.Record(g.table, g.action)
		refused(err)
		_, _, err = g.Where(g.table, g.action)
		refused(err)
	}
	_, err = add.Parent("comments")
	refused(err)
	_, _, err = add.Under("comments")
	refused(err)
	_, _, err = list.Where("requests")
	refused(err)
	_, _, err = read.WhereContext(ctx, "requests", EditOwn)
	refused(err)
	_, _, err = edit.WhereContext(ctx, "requests", EditOwn)
	refused(err)
	_, _, err = confirm.WhereContext(ctx, "requests", Edit)
	refused(err)
	_, _, err = confirm.WhereContext(ctx, "requests", Read)
	refused(err)
	_, _, err = read.WhereContext(ctx, "comments", Read)
	refused(err)
	_, err = p.Check(ctx, "comments", "k", EditOwn)
	refused(err)
	_, err = p.Check(ctx, "categories", "c", EditOwn)
	refused(err)
	_, _, err = (Everyone{table: "requests"}).Grant("r", EditOwn).WhereContext(ctx, "requests", EditOwn)
	refused(err)
	if _, err = p.VisibleUnder(ctx, "comments", confirm); err == nil {
		t.Error("EditOwn opened the thread")
	}
	for _, wrong := range []context.Context{as(second), as(cross), as(worker), verified.MarkPerson(ctx, worker.Email, "", member.Roles), gateway.WithIdentity(context.Background(), worker)} {
		_, _, err = read.WhereAsContext(wrong, "requests", Read, "r")
		refused(err)
		_, _, err = thread.WhereContext(wrong, "comments")
		refused(err)
		_, _, err = add.UnderContext(wrong, "comments")
		refused(err)
		if _, err = p.VisibleUnder(wrong, "comments", read); err == nil {
			t.Error("a foreign grant opened the thread")
		}
	}
	if _, err = p.Check(gateway.WithIdentity(as(second), worker), "requests", "r", Edit); !errors.Is(err, ErrNotFound) {
		t.Errorf("trusted an unverified assignee: %v", err)
	}
	// The accessor verified the request above. These returned fragments
	// contain SQL and arguments for that request only. Executing them sees
	// the live assignment and file identity, independently of the accessor.
	type predicate struct {
		from, where string
		args        []any
	}
	var predicates []predicate
	save := func(from string) func(string, []any, error) {
		return func(w string, a []any, e error) {
			t.Helper()
			if e != nil {
				t.Fatal(e)
			}
			predicates = append(predicates, predicate{from, w, a})
		}
	}
	for _, g := range []Grant{read, edit, child} {
		save(g.table + " AS item")(g.WhereAsContext(ctx, g.table, g.action, "item"))
	}
	save("requests")(list.WhereContext(ctx, "requests"))
	save("comments")(thread.WhereContext(ctx, "comments"))
	save("requests")(add.UnderContext(ctx, "comments"))
	count := func(c context.Context, want int) {
		t.Helper()
		for _, q := range predicates {
			var n int
			if err := st.Read(c, func(rd teamstore.Reader) error {
				return rd.QueryRowContext(c, "SELECT count(*) FROM "+q.from+" WHERE "+q.where, q.args...).Scan(&n)
			}); err != nil || n != want {
				t.Errorf("count %s: got %d, %v; want %d", q.from, n, err, want)
			}
		}
	}
	count(ctx, 1)
	count(as(cross), 0)
	// A query embedding the condition may already use kit_team as a CTE
	// name. That alias cannot stand in for the second file's metadata.
	q := predicates[0]
	var n int
	crossCtx := as(cross)
	if err := st.Read(crossCtx, func(rd teamstore.Reader) error {
		return rd.QueryRowContext(crossCtx, "WITH kit_team(team) AS (VALUES ('ws-a')) SELECT count(*) FROM "+q.from+" WHERE "+q.where, q.args...).Scan(&n)
	}); err != nil || n != 0 {
		t.Errorf("file metadata shadowed: count %d, %v", n, err)
	}

	write(ctx, `UPDATE requests SET assignee_email = ? WHERE id='r'`, second.Email)
	count(ctx, 0)
	w, a, err := edit.WhereContext(ctx, "requests", Edit)
	if err != nil {
		t.Fatal(err)
	}
	under, ua, err := add.UnderContext(ctx, "comments")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		if e := Changed(tx.Exec("UPDATE requests SET body='changed' WHERE "+w, a...)); !errors.Is(e, ErrNotFound) {
			t.Errorf("stale edit: %v", e)
		}
		if e := Changed(tx.Exec("INSERT INTO comments SELECT 'new',requests.id,'new' FROM requests WHERE "+under, ua...)); !errors.Is(e, ErrNotFound) {
			t.Errorf("stale parent: %v", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAssigneeSchema(t *testing.T) {
	for _, tc := range []struct {
		column string
		valid  bool
	}{
		{"assignee_email TEXT", true}, {"assignee_email TEXT DEFAULT NULL", true},
		{"worker TEXT", false}, {"assignee_email INTEGER", false}, {"assignee_email TEXT NOT NULL", false},
		{"assignee_email TEXT DEFAULT 'worker@example.org'", false}, {"assignee_email TEXT COLLATE NOCASE", false},
		{"assignee_email TEXT COLLATE RTRIM", false}, {"assignee_email TEXT GENERATED ALWAYS AS (author_email)", false},
	} {
		t.Run(tc.column, func(t *testing.T) {
			db, err := sqlitex.Open(filepath.Join(t.TempDir(), "fixture.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec("CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT," + tc.column + ")"); err != nil {
				t.Fatal(err)
			}
			err = checkAssigneeColumn(t.Context(), db, table{name: "requests", assignee: manifest.Assignee{Column: "assignee_email"}})
			if (err == nil) != tc.valid {
				t.Errorf("schema %q: %v", tc.column, err)
			}
		})
	}
}

func TestGoPolicyRefusesAmbiguousDeclarations(t *testing.T) {
	p, st := assignmentFixture(t)
	for _, tc := range []struct{ kind, name string }{
		{"table", "requests"}, {"table", "comments"}, {"role", "admin"}, {"role", "volunteer"},
	} {
		t.Run(tc.kind+"-"+tc.name, func(t *testing.T) {
			m, err := manifest.Parse([]byte(filesManifest))
			if err != nil {
				t.Fatal(err)
			}
			m.Roles = append(m.Roles, manifest.RoleDecl{Name: "volunteer", Label: "Volunteer"})
			m.Records[0].Assignee = &manifest.Assignee{Column: "assignee_email", Role: "volunteer"}
			if tc.kind == "table" {
				record, ok := m.RecordFor(tc.name)
				if !ok {
					t.Fatal(tc.name)
				}
				record.Assignee = nil
				record.ChildOf, record.Parent = "", ""
				record.Owner, record.Read, record.Change = "author_email", "private", "private"
				m.Records = append([]manifest.Record{record}, m.Records...)
			} else {
				m.Roles = append(m.Roles, manifest.RoleDecl{Name: tc.name, Card: true})
			}
			got, err := NewWithStore(t.Context(), p.db, st, m)
			if got != nil || err == nil || !strings.Contains(err.Error(), tc.name) || !strings.Contains(err.Error(), "declared twice") {
				t.Errorf("ambiguous %s %s: %v, %v", tc.kind, tc.name, got, err)
			}
		})
	}
}
