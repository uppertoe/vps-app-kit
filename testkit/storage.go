package testkit

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// prepareFiles checks that requests, seeds and inspections use the same store.
// The router uses the store registered by ownership.NewWithStore.
func (r *runner) prepareFiles(t *testing.T) {
	t.Helper()
	if r.o.TeamStore == nil || r.o.TeamStore != teamfiles.Store() {
		t.Fatal("matrix fixture: pass the team store given to ownership.NewWithStore as Options.TeamStore")
	}
	if r.o.Queries != nil {
		t.Fatal("matrix fixture: Options.Queries counts only the app database and cannot measure lists with team files")
	}
	for _, key := range []string{Owner, Outsider} {
		who := r.ids[key]
		if err := r.o.TeamStore.Ensure(who.Context(t.Context())); err != nil {
			t.Fatalf("matrix fixture: opening the file for %s: %v", who.Team, err)
		}
	}
}

func (r *runner) sharedTable(table string) bool {
	return r.o.Manifest.ScopeOf(table) == manifest.ScopeApp
}

func (r *runner) inTeamFile(table string) bool {
	return r.o.Manifest.ScopeOf(table) == manifest.ScopeTeam
}

// read runs the inspection while the team's file is held. App tables and
// apps with row storage use the ordinary database.
func (r *runner) read(ctx context.Context, table string, who Identity, inspect func(context.Context, teamstore.Reader) error) error {
	if !r.o.Manifest.TeamFiles() || r.sharedTable(table) {
		return inspect(ctx, r.o.DB)
	}
	if !r.inTeamFile(table) {
		return fmt.Errorf("no storage scope for table %q", table)
	}
	ctx = who.Context(ctx)
	return r.o.TeamStore.Read(ctx, func(rd teamstore.Reader) error { return inspect(ctx, rd) })
}

// probeRows snapshots the addressed row wherever a write could put it.
func (r *runner) probeRows(t *testing.T, table, key string) [2]string {
	t.Helper()
	if r.inTeamFile(table) {
		return [2]string{r.rowIn(t, table, key, r.ids[Owner]), r.rowIn(t, table, key, r.ids[Outsider])}
	}
	return [2]string{r.rowIn(t, table, key, Identity{})}
}

func (r *runner) recordOwner(table, key string) Identity {
	if r.inTeamFile(table) {
		return r.ids[r.info[table+"\x00"+key].owner]
	}
	return Identity{}
}

func (r *runner) scan(t *testing.T, table, key, query string, args, dest []any) error {
	t.Helper()
	who := r.recordOwner(table, key)
	return r.read(t.Context(), table, who, func(ctx context.Context, rd teamstore.Reader) error {
		return rd.QueryRowContext(ctx, query, args...).Scan(dest...)
	})
}

func (r *runner) setFlag(t *testing.T, rec manifest.Record, key string, who Identity, flag bool) {
	t.Helper()
	q := `UPDATE "` + rec.Table + `" SET "` + rec.ReadFlag + `" = ? WHERE "` + rec.IDColumn() + `" = ?`
	var err error
	if r.inTeamFile(rec.Table) {
		err = r.o.TeamStore.Tx(who.Context(t.Context()), func(tx *sql.Tx) error {
			_, err := tx.Exec(q, flag, key)
			return err
		})
	} else {
		_, err = r.o.DB.Exec(q, flag, key)
	}
	if err != nil {
		t.Fatalf("matrix fixture: setting %s.%s: %v", rec.Table, rec.ReadFlag, err)
	}
}

type savedRecord struct {
	assignee                sql.NullString
	owner, team, recordedBy string
	sameParent              bool
}

// saved searches both fixture files, including after a refusal: a write may
// have put its marker in either file, or in both.
func (r *runner) saved(t *testing.T, table, marker, parent string) (savedRecord, bool) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	readers := []Identity{{}}
	if r.inTeamFile(table) {
		readers = []Identity{r.ids[Owner], r.ids[Outsider]}
	}
	var result savedRecord
	found := false
	for _, who := range readers {
		var next savedRecord
		err := r.read(t.Context(), table, who, func(ctx context.Context, rd teamstore.Reader) error {
			var err error
			next, err = findMarker(ctx, rd, rec, marker, parent)
			return err
		})
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			t.Fatalf("matrix fixture: inspecting %s for a saved record: %v", table, err)
		}
		if who.Team != "" {
			next.team = who.Team
		}
		if found {
			fail(t, "a write saved its %s record in both %s and %s", table, result.team, next.team)
		}
		result, found = next, true
	}
	return result, found
}

// findMarker reads the owner, team, recorder and parent of a record when
// any of its columns contains the marker the request sent.
func findMarker(ctx context.Context, rd teamstore.Reader, rec manifest.Record, marker, parent string) (savedRecord, error) {
	var result savedRecord
	rows, err := rd.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, rec.Table)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var conds []string
	var args []any
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return result, err
		}
		conds = append(conds, `instr(CAST("`+strings.ReplaceAll(col, `"`, `""`)+`" AS TEXT), ?) > 0`)
		args = append(args, marker)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if len(conds) == 0 {
		return result, fmt.Errorf("the database has no table %s", rec.Table)
	}
	column := func(name string) string {
		if name == "" {
			return "''"
		}
		return `"` + name + `"`
	}
	parentMatches := "0"
	if rec.IsChild() {
		parentMatches = column(rec.Parent) + " = ?"
		args = append([]any{parent}, args...)
	}
	assigneeColumn := "NULL"
	if rec.Assignee != nil {
		assigneeColumn = column(rec.Assignee.Column)
	}
	var owner, team, by sql.NullString
	q := "SELECT " + strings.Join([]string{column(rec.Owner), column(rec.Team), column(rec.RecordedBy), assigneeColumn, parentMatches}, ", ") + ` FROM "` + rec.Table + `" WHERE ` + strings.Join(conds, " OR ") + " LIMIT 1"
	err = rd.QueryRowContext(ctx, q, args...).Scan(&owner, &team, &by, &result.assignee, &result.sameParent)
	result.owner, result.team, result.recordedBy = owner.String, team.String, by.String
	return result, err
}
