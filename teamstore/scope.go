package teamstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// teamColumn matches, in a column's name once camel case is split into words
// and lower-cased, a word that says whose records a row holds: team, teams,
// teamid, team_id, team_key, tenant and workspace, with anything after the
// last three. A word that merely contains one, such as teamwork or steam, is
// not matched.
var teamColumn = regexp.MustCompile(`(^|_)(teams?(_?(id|key))?|tenant[a-z0-9]*|workspace[a-z0-9]*)($|_)`)

// looksLikeATeam reports whether a column is named for a team: teamId and
// TeamID as well as team_id.
func looksLikeATeam(column string) bool {
	var b strings.Builder
	for i, r := range column {
		if i > 0 && r >= 'A' && r <= 'Z' && column[i-1] >= 'a' && column[i-1] <= 'z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return teamColumn.MatchString(strings.ToLower(b.String()))
}

// CheckScope compares the tables that app.yaml declares, and where each lives,
// with the tables that exist, and returns every disagreement. Run it at
// start-up, after the app's own migrations and before serving, and refuse to
// start when it returns an error.
//
// Where a table lives follows from the migration directory: a table made by a
// migration in Options.Migrations is in each team's file, and one made by the
// app's own migrations is in appDB. app.yaml says only the exception, scope:
// app. The check refuses:
//
//   - a table in appDB that is not a kit table and is not declared scope: app,
//     so that a table an author forgot to declare cannot hold team data in the
//     shared database;
//   - a column that holds a team (team, team_id, tenant and so on) in a
//     scope: app table, so that rows of one team cannot be filed in the shared
//     database under a team label;
//   - a declared team table that is in appDB, or a scope: app table that is in
//     a team's file;
//   - a declared table that is in neither.
//
// The team files' tables are read from a scratch file that the check migrates
// and then deletes, so it needs no team to exist.
func (s *Store) CheckScope(ctx context.Context, appDB *sql.DB, m *manifest.Manifest) error {
	if m == nil || !m.TeamFiles() {
		return errors.New("teamstore: CheckScope needs an app.yaml whose teams.storage is files")
	}
	appTables, err := tablesOf(ctx, appDB)
	if err != nil {
		return err
	}
	teamTables, err := s.scratchTables(ctx)
	if err != nil {
		return err
	}
	declared := map[string]manifest.Record{}
	for _, r := range m.Records {
		declared[r.Table] = r
	}
	kit := map[string]bool{}
	for _, t := range manifest.KitTables {
		kit[t] = true
	}
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf("teamstore: "+format, a...)) }

	names := make([]string, 0, len(appTables))
	for t := range appTables {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		if kit[t] {
			continue
		}
		r, ok := declared[t]
		switch {
		case !ok || !r.AppScope():
			if ok {
				add("%s is a team table in app.yaml, but the app's own migrations made it in the shared database; make it in migrations/team, or declare it scope: app with a reason", t)
			} else {
				add("the shared database holds the table %s, which app.yaml does not declare scope: app; move it to the team migrations, or declare it under records with scope: app and a reason", t)
			}
		default:
			for _, c := range appTables[t] {
				if looksLikeATeam(c) {
					add("%s is scope: app, so every team shares it, and its column %s looks like a team; a record of one team does not belong in the shared database, so move the table to the team migrations", t, c)
				}
			}
		}
	}
	for _, r := range m.Records {
		_, inApp := appTables[r.Table]
		_, inTeam := teamTables[r.Table]
		switch {
		case r.AppScope() && inTeam:
			add("%s is declared scope: app, but the team migrations make it in each team's file", r.Table)
		case r.AppScope() && !inApp:
			add("%s is declared scope: app, but the app's database has no such table", r.Table)
		case !r.AppScope() && !inTeam && !inApp:
			add("%s is declared in app.yaml, but neither the team migrations nor the app's migrations make it", r.Table)
		}
	}
	return errors.Join(errs...)
}

// scratchTables migrates Options.Migrations on a file that exists only for the
// call, and returns the tables it made, with their columns.
func (s *Store) scratchTables(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	err := s.WithScratch(ctx, func(db *sql.DB) (err error) {
		out, err = tablesOf(ctx, db)
		return err
	})
	return out, err
}

// WithScratch runs fn on a new file that the team migrations have been run
// on, and deletes the file afterwards. It holds no team's records, so start-up
// checks can read the team tables' columns from it. fn must not keep the
// database.
func (s *Store) WithScratch(ctx context.Context, fn func(*sql.DB) error) error {
	dir, err := os.MkdirTemp("", "teamstore-scratch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, err := sqlitex.Open(filepath.Join(dir, "scratch.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if s.o.Migrations != nil {
		if err := sqlitex.Migrate(ctx, db, s.o.Migrations); err != nil {
			return fmt.Errorf("teamstore: the team migrations do not run on a new file: %w", err)
		}
	}
	return fn(db)
}

// tablesOf lists the tables of db with their columns, leaving out SQLite's own.
func tablesOf(ctx context.Context, db *sql.DB) (map[string][]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, n := range names {
		cols, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, n)
		if err != nil {
			return nil, err
		}
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				cols.Close()
				return nil, err
			}
			out[n] = append(out[n], c)
		}
		cols.Close()
		if err := cols.Err(); err != nil {
			return nil, err
		}
		if _, ok := out[n]; !ok {
			out[n] = nil
		}
	}
	return out, nil
}
