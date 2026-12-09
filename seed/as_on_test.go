//go:build kitseed || kittest

package seed_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/seed"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

const head = "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"

func teamsEnv(t *testing.T) {
	t.Setenv(gateway.EnvAssertion, "enforce")
	t.Setenv(ownership.SettingTeam, "true")
}

var person = gateway.Identity{Email: "seed@example.org", Roles: []string{"user"}, Team: "ws-a"}

// A seeding command acts as a team through seed.As, in an app whose teams keep
// their records in rows: Create takes the team from the context.
func TestAsSeedsARowsApp(t *testing.T) {
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(head + "teams: {label: Team}\nrecords:\n  - {table: notes, label: Notes, owner: author_email, team: team, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	ctx := seed.As(context.Background(), person)
	g, err := p.Create(ctx, "notes")
	if err != nil {
		t.Fatalf("Create as the seeded team: %v", err)
	}
	owner, _ := g.Owner("notes")
	team, err := g.Team("notes")
	if err != nil || team != "ws-a" || owner != person.Email {
		t.Errorf("owner %q team %q, %v", owner, team, err)
	}
	// Without it, a context built with gateway.WithIdentity names no team.
	if _, err := p.Create(gateway.WithIdentity(context.Background(), person), "notes"); err == nil {
		t.Error("an identity without the verified mark created a record")
	}
}

// And in an app whose teams keep their records in files: the file is made with
// Ensure, as the router does, and the store's Tx and Read reach only that
// team's file.
func TestAsSeedsAFilesApp(t *testing.T) {
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{
		"0001_notes.sql": {Data: []byte(`CREATE TABLE notes (id TEXT PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL)`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m, err := manifest.Parse([]byte(head + "teams: {label: Team, storage: files}\nrecords:\n  - {table: notes, label: Notes, owner: author_email, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ownership.NewWithStore(context.Background(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	ctx := seed.As(context.Background(), person)
	if err := st.Ensure(ctx); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO notes VALUES ('n1', ?, 'hello')`, person.Email)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(ctx, "notes", "n1", ownership.Read); err != nil {
		t.Errorf("Check as the seeded team: %v", err)
	}
	other := seed.As(context.Background(), gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Team: "ws-b"})
	if err := st.Ensure(other); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(other, "notes", "n1", ownership.Read); err == nil {
		t.Error("another seeded team reached the first team's record")
	}
}

func TestAsUsesTheGatewayTeam(t *testing.T) {
	for _, tc := range []struct {
		name, team, old, want string
	}{
		{"empty", "", "", ""},
		{"current only", "ws-a", "", "ws-a"},
		{"old only", "", "ws-a", "ws-a"},
		{"agree", "ws-a", "ws-a", "ws-a"},
		{"conflict", "ws-a", "ws-b", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := seed.As(context.Background(), gateway.Identity{Team: tc.team, Tenant: tc.old}) // retired-term-ok: deprecated alias
			id, present := gateway.From(ctx)
			team, marked := verified.Team(ctx)
			if !present || !marked || id.Team != tc.want || team != tc.want {
				t.Errorf("gateway team %q (present %t), verified team %q (marked %t), want %q", id.Team, present, team, marked, tc.want)
			}
		})
	}
}
