package teamstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const filesManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
teams:
  label: Team
  storage: files
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
  - table: categories
    label: Categories
    scope: app
    reason: The categories are the same list for every team
    read: public
    change: role:admin
`

var teamMigrations = fstest.MapFS{
	"0001_requests.sql": {Data: []byte(`CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT NOT NULL, body TEXT)`)},
}

func appDB(t *testing.T, sqlText ...string) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range sqlText {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func parse(t *testing.T, text string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCheckScopeAcceptsADeclaredLayout(t *testing.T) {
	s := newStore(t, func(o *Options) { o.Migrations = teamMigrations })
	db := appDB(t,
		`CREATE TABLE kit_migrations (name TEXT PRIMARY KEY, sha256 TEXT, applied_at TEXT)`,
		`CREATE TABLE kit_jobs (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE categories (id TEXT PRIMARY KEY, label TEXT)`)
	if err := s.CheckScope(context.Background(), db, parse(t, filesManifest)); err != nil {
		t.Fatal(err)
	}
}

func TestCheckScopeRefuses(t *testing.T) {
	cases := []struct {
		name   string
		app    []string
		team   fstest.MapFS
		manif  string
		wantIn []string
	}{
		{
			name:   "an undeclared table in the app's database",
			app:    []string{`CREATE TABLE categories (id TEXT PRIMARY KEY)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT)`},
			wantIn: []string{"notes", "does not declare scope: app"},
		},
		{
			name:   "a team column in an app-scope table",
			app:    []string{`CREATE TABLE categories (id TEXT PRIMARY KEY, team TEXT)`},
			wantIn: []string{"categories", "column team", "looks like a team"},
		},
		{
			name:   "a team id column in an app-scope table",
			app:    []string{`CREATE TABLE categories (id TEXT PRIMARY KEY, Team_ID TEXT)`},
			wantIn: []string{"categories", "Team_ID"},
		},
		{
			name:   "a declared team table made in the app's database",
			app:    []string{`CREATE TABLE categories (id TEXT PRIMARY KEY)`, `CREATE TABLE requests (id TEXT PRIMARY KEY)`},
			wantIn: []string{"requests", "make it in migrations/team"},
		},
		{
			name: "a scope: app table made in each team's file",
			app:  []string{`CREATE TABLE categories (id TEXT PRIMARY KEY)`},
			team: fstest.MapFS{
				"0001_requests.sql":   teamMigrations["0001_requests.sql"],
				"0002_categories.sql": {Data: []byte(`CREATE TABLE categories (id TEXT PRIMARY KEY)`)},
			},
			wantIn: []string{"categories", "team migrations make it in each team's file"},
		},
		{
			name:   "a scope: app table that is nowhere",
			app:    nil,
			wantIn: []string{"categories", "no such table"},
		},
		{
			name:   "a team table that is nowhere",
			app:    []string{`CREATE TABLE categories (id TEXT PRIMARY KEY)`},
			team:   fstest.MapFS{},
			wantIn: []string{"requests", "neither the team migrations nor the app's migrations"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mig := c.team
			if mig == nil {
				mig = teamMigrations
			}
			s := newStore(t, func(o *Options) { o.Migrations = mig })
			text := c.manif
			if text == "" {
				text = filesManifest
			}
			err := s.CheckScope(context.Background(), appDB(t, c.app...), parse(t, text))
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range c.wantIn {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the message %q does not say %q", err, w)
				}
			}
		})
	}
}

func TestCheckScopeNeedsFileStorage(t *testing.T) {
	s := newStore(t, nil)
	rows := strings.Replace(filesManifest, "  storage: files\n", "", 1)
	rows = strings.Replace(rows, "    scope: app\n", "", 1)
	rows = strings.ReplaceAll(rows, "    read: managed:admin\n", "    team: team\n    read: managed:admin\n")
	rows = strings.Replace(rows, "    read: public\n", "    team: team\n    read: public\n", 1)
	if err := s.CheckScope(context.Background(), appDB(t), parse(t, rows)); err == nil {
		t.Error("CheckScope accepted an app that keeps teams in rows")
	}
	if err := s.CheckScope(context.Background(), appDB(t), nil); err == nil {
		t.Error("CheckScope accepted no manifest")
	}
}

func TestTheScratchFileIsGone(t *testing.T) {
	s := newStore(t, func(o *Options) { o.Migrations = teamMigrations })
	db := appDB(t, `CREATE TABLE categories (id TEXT PRIMARY KEY)`)
	if err := s.CheckScope(context.Background(), db, parse(t, filesManifest)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Teams(); len(got) != 0 {
		t.Errorf("the check made a team: %v", got)
	}
}

func TestWhichColumnsLookLikeATeam(t *testing.T) {
	for _, c := range []string{"team", "Team", "teams", "TEAMS", "team_id", "Team_ID", "teamid", "teamId", "TeamID", "team_key", "teamkey",
		"authorTeam", "author_team", "my_team_id", "tenant", "tenant_id", "tenantKey", "Tenant", "tenants", "workspace", "workspace_id", "workspaceId", "Workspace", "workspace_name"} {
		if !looksLikeATeam(c) {
			t.Errorf("%q is not taken for a team", c)
		}
	}
	for _, c := range []string{"id", "label", "body", "teamwork", "steam", "teamster", "teamsheet", "title", "author_email", "estate", "tenancy_note_text", "networkspace"} {
		if looksLikeATeam(c) {
			t.Errorf("%q is taken for a team", c)
		}
	}
}

func TestCheckScopeRefusesEachSpellingOfATeamColumn(t *testing.T) {
	s := newStore(t, func(o *Options) { o.Migrations = teamMigrations })
	for _, col := range []string{"teamId", "TEAMID", "teams", "tenant_key", "workspace", "WorkspaceId"} {
		db := appDB(t, `CREATE TABLE categories (id TEXT PRIMARY KEY, `+col+` TEXT)`)
		err := s.CheckScope(context.Background(), db, parse(t, filesManifest))
		if err == nil || !strings.Contains(err.Error(), "column "+col) {
			t.Errorf("column %s: %v", col, err)
		}
	}
}
