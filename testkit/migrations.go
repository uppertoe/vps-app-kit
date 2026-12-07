package testkit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// MigrationOptions tune Migrations.
type MigrationOptions struct {
	// Rows is how many rows testkit generates in each table before each
	// migration runs. Default 3.
	Rows int
	// Seed, when set, adds the app's own rows to db before the migration
	// next runs. db holds the schema the migrations in applied built, in
	// order. testkit's generated rows are added after.
	Seed func(t *testing.T, db *sql.DB, applied []string, next string)
	// From names the first migration checked, such as "0004_x.sql". The
	// migrations before it still run, but are not checked, because they ran
	// on a server before the app adopted the check. Set it once, when the
	// app adopts the check, and never move it. Default: every migration.
	From string
	// Decisions is the file that records each migration allowed to destroy
	// data, such as "../../design-docs/_index.md", the app's decisions log.
	// It is read only when a migration that loses rows carries the
	// destroys-data marker.
	Decisions string
}

var (
	migrationFile = regexp.MustCompile(`^\d{4}_[a-z0-9_]+\.sql$`)
	// destroysMarker is the line a migration that destroys data carries:
	//	-- destroys-data: the old season's requests are no longer needed
	destroysMarker = regexp.MustCompile(`^\s*--\s*destroys-data:\s*(\S.*)$`)
	// provisionalInSQL is a provisional marker inside a migration, which can
	// never be removed once the migration has merged.
	provisionalInSQL = regexp.MustCompile(`(?:^|[\s#/*<!-])provisional:`)
	// decisionRe is a decision line in the decisions log naming a
	// migration, provisional and hard, or confirmed.
	decisionRe = regexp.MustCompile(`(?:^|[\s#/*<!(-])(provisional:\s*HARD:\s*)?destroys-data:\s*(\d{4}_[a-z0-9_]+\.sql)(?:\s*(?::|—|–|-)\s*|\s+)(\S.*)$`)
)

// Migrations checks every migration in fsys (NNNN_name.sql files at its
// root, the FS sqlitex.Migrate takes) against a database that already holds
// rows. For each migration, testkit builds a fresh database with the
// migrations before it, adds rows to every table (Seed's, then generated
// ones that respect each column's type, NOT NULL, foreign keys, UNIQUE and
// CHECK (col IN (...))), runs the migration, and fails when a table that
// existed lost rows or columns, a column lost values, the rows can no
// longer be read, or the migration fails on a database that holds rows.
//
// The app's other tests start from an empty database, so without this a
// migration that deletes every record passes them all.
//
// A migration that is meant to destroy data passes only when it carries a
// line of its own
//
//	-- destroys-data: <the reason>
//
// and the decisions log (Decisions) has a line naming it. An unattended
// build writes the decision as hard to undo:
//
//	provisional: HARD: destroys-data: 0007_new_season.sql: <the reason>
//
// so kitlint warns, the publish job refuses and the declaration lists it,
// until a person confirms it by removing "provisional: HARD: ". The marker
// is in the log, not the migration, because a merged migration can never be
// edited.
func Migrations(t *testing.T, fsys fs.FS, o MigrationOptions) {
	t.Helper()
	if o.Rows <= 0 {
		o.Rows = 3
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatalf("migrations: %v", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && migrationFile.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if o.From != "" {
		found := false
		for _, n := range names {
			found = found || n == o.From
		}
		if !found {
			t.Fatalf("migrations: From names %s, which is not a migration", o.From)
		}
	}
	files := map[string][]byte{}
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			t.Fatalf("migrations: %v", err)
		}
		files[n] = b
	}
	checking := o.From == ""
	for i, n := range names {
		if n == o.From {
			checking = true
		}
		if !checking {
			continue
		}
		checkMigration(t, files, names[:i], n, o)
	}
}

// subFS holds the named migrations only.
func subFS(files map[string][]byte, names []string) fs.FS {
	m := fstest.MapFS{}
	for _, n := range names {
		m[n] = &fstest.MapFile{Data: files[n], Mode: 0o644}
	}
	return m
}

func checkMigration(t *testing.T, files map[string][]byte, before []string, next string, o MigrationOptions) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migrations.db")
	db, err := sqlitex.Open(path)
	if err != nil {
		t.Fatalf("migrations: %v", err)
	}
	defer db.Close()
	if err := sqlitex.Migrate(ctx, db, subFS(files, before)); err != nil {
		t.Errorf("migrations: %s: the migrations before it fail: %v", next, err)
		return
	}
	if o.Seed != nil {
		o.Seed(t, db, append([]string(nil), before...), next)
	}
	if err := generateRows(ctx, db, o.Rows); err != nil {
		t.Errorf("migrations: %s: %v", next, err)
		return
	}
	pre, err := snapshotTables(ctx, db)
	if err != nil {
		t.Errorf("migrations: %s: reading the seeded rows: %v", next, err)
		return
	}
	for _, tb := range pre {
		if tb.rows == 0 {
			t.Errorf("migrations: %s: testkit could not add a row to %s before it, so the check cannot see what the migration does to it; add rows for %s in MigrationOptions.Seed", next, tb.name, tb.name)
			return
		}
	}
	if err := sqlitex.Migrate(ctx, db, subFS(files, append(append([]string(nil), before...), next))); err != nil {
		t.Errorf("migrations: %s: fails on a database that holds rows: %v", next, err)
		return
	}
	post, err := snapshotTables(ctx, db)
	if err != nil {
		t.Errorf("migrations: %s: reading the rows after it ran: %v", next, err)
		return
	}
	losses := compareTables(pre, post)
	src := string(files[next])
	if provisionalInSQL.MatchString(src) {
		for _, line := range strings.Split(src, "\n") {
			if provisionalInSQL.MatchString(line) && strings.HasPrefix(strings.TrimSpace(line), "--") {
				t.Errorf("migrations: %s: a provisional decision is written inside the migration, where nobody can remove it once the migration has merged; write it in the decisions log instead, naming %s", next, next)
				break
			}
		}
	}
	if len(losses) == 0 {
		return
	}
	reason := markerReason(src)
	if reason == "" {
		t.Errorf("migrations: %s: destroys existing data: %s. If the migration is meant to do this, add the line \"-- destroys-data: <the reason>\" to it, and the line \"provisional: HARD: destroys-data: %s: <the reason>\" to the decisions log, so that a person confirms it before the app is published. If the app has never been deployed, change the migration that made the table instead.", next, strings.Join(losses, "; "), next)
		return
	}
	decision, err := findDecision(o.Decisions, next)
	if err != nil {
		t.Errorf("migrations: %s: destroys existing data (%s) and carries the destroys-data marker, but %v", next, strings.Join(losses, "; "), err)
		return
	}
	t.Logf("migrations: %s destroys existing data, as its marker says (%s): %s. The decisions log reads: %s", next, reason, strings.Join(losses, "; "), decision)
}

// markerReason returns the reason on the migration's destroys-data line,
// or "" when it has none. Only a line that starts outside any string
// literal or block comment counts, so a marker cannot be smuggled in as
// data.
func markerReason(src string) string {
	for _, line := range commentLines(src) {
		if m := destroysMarker.FindStringSubmatch(line); m != nil {
			if r := strings.TrimSpace(m[1]); r != "" {
				return r
			}
		}
	}
	return ""
}

// commentLines returns the lines of src that begin outside a string
// literal, a quoted identifier and a block comment.
func commentLines(src string) []string {
	var out []string
	var quote byte // ' or " while inside one
	block := false
	lines := strings.Split(src, "\n")
	for _, line := range lines {
		if quote == 0 && !block {
			out = append(out, line)
		}
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case block:
				if c == '*' && i+1 < len(line) && line[i+1] == '/' {
					block = false
					i++
				}
			case quote != 0:
				if c == quote {
					if i+1 < len(line) && line[i+1] == quote {
						i++
					} else {
						quote = 0
					}
				}
			case c == '-' && i+1 < len(line) && line[i+1] == '-':
				i = len(line) // the rest of the line is a comment
			case c == '/' && i+1 < len(line) && line[i+1] == '*':
				block = true
				i++
			case c == '\'' || c == '"':
				quote = c
			}
		}
	}
	return out
}

// findDecision returns the decisions log's line naming the migration.
func findDecision(path, name string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("MigrationOptions.Decisions names no decisions log; set it to the app's log and add the line \"provisional: HARD: destroys-data: %s: <the reason>\" there", name)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the decisions log cannot be read: %v", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		m := decisionRe.FindStringSubmatch(line)
		if m == nil || m[2] != name {
			continue
		}
		if strings.TrimSpace(m[3]) == "" {
			continue
		}
		return strings.TrimSpace(line), nil
	}
	return "", fmt.Errorf("%s has no line naming it; add \"provisional: HARD: destroys-data: %s: <the reason>\" to it, so that a person confirms it before the app is published", path, name)
}

// --- what the tables hold ---------------------------------------------------

type tableState struct {
	name    string
	rows    int64
	columns []string
	nonNull map[string]int64
	// prints holds, for each column, a fingerprint of its values, so a
	// renamed column or table is recognised by what it holds.
	prints  map[string]string
	readErr error
}

// userTables lists the ordinary tables: not SQLite's own, not the kit's
// migration record, not virtual tables or their shadow tables.
func userTables(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, coalesce(sql, '') FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	type tb struct{ name, sql string }
	var all []tb
	for rows.Next() {
		var x tb
		if err := rows.Scan(&x.name, &x.sql); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var virtual []string
	for _, x := range all {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(x.sql)), "CREATE VIRTUAL TABLE") {
			virtual = append(virtual, x.name)
		}
	}
	var out []string
	for _, x := range all {
		if strings.HasPrefix(x.name, "sqlite_") || x.name == "kit_migrations" {
			continue
		}
		skip := false
		for _, v := range virtual {
			if x.name == v || strings.HasPrefix(x.name, v+"_") {
				skip = true
			}
		}
		if !skip {
			out = append(out, x.name)
		}
	}
	return out, nil
}

type column struct {
	name, typ string
	notNull   bool
	hasDflt   bool
	pk        int
	hidden    int
}

func tableColumns(ctx context.Context, db *sql.DB, table string) ([]column, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value IS NOT NULL, pk, hidden FROM pragma_table_xinfo(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.typ, &c.notNull, &c.hasDflt, &c.pk, &c.hidden); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func snapshotTables(ctx context.Context, db *sql.DB) (map[string]*tableState, error) {
	names, err := userTables(ctx, db)
	if err != nil {
		return nil, err
	}
	out := map[string]*tableState{}
	for _, n := range names {
		st := &tableState{name: n, nonNull: map[string]int64{}, prints: map[string]string{}}
		out[n] = st
		cols, err := tableColumns(ctx, db, n)
		if err != nil {
			st.readErr = err
			continue
		}
		var sel []string
		for _, c := range cols {
			if c.hidden == 1 { // a virtual table's hidden column
				continue
			}
			st.columns = append(st.columns, c.name)
			sel = append(sel, "count("+quoteIdent(c.name)+")")
		}
		q := "SELECT count(*)"
		if len(sel) > 0 {
			q += ", " + strings.Join(sel, ", ")
		}
		dest := make([]any, 1+len(st.columns))
		vals := make([]int64, len(dest))
		for i := range dest {
			dest[i] = &vals[i]
		}
		if err := db.QueryRowContext(ctx, q+" FROM "+quoteIdent(n)).Scan(dest...); err != nil {
			st.readErr = err
			continue
		}
		st.rows = vals[0]
		for i, c := range st.columns {
			st.nonNull[c] = vals[i+1]
		}
		st.readErr = readAll(ctx, db, n)
		for _, c := range st.columns {
			if st.readErr == nil {
				st.prints[c], st.readErr = fingerprint(ctx, db, n, c)
			}
		}
	}
	return out, nil
}

// fingerprint hashes the column's values, in order.
func fingerprint(ctx context.Context, db *sql.DB, table, col string) (string, error) {
	rows, err := db.QueryContext(ctx, "SELECT quote("+quoteIdent(col)+") FROM "+quoteIdent(table)+" ORDER BY 1")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return "", err
		}
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), rows.Err()
}

// holdsAll reports whether every non-empty column of b has a column in a
// with the same values.
func holdsAll(a, b *tableState) bool {
	for _, c := range b.columns {
		if b.nonNull[c] == 0 {
			continue
		}
		found := false
		for _, ac := range a.columns {
			if a.prints[ac] == b.prints[c] {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// readAll reads every row of the table, every column.
func readAll(ctx context.Context, db *sql.DB, table string) error {
	rows, err := db.QueryContext(ctx, "SELECT * FROM "+quoteIdent(table))
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
	}
	return rows.Err()
}

// compareTables lists what the migration lost.
func compareTables(pre, post map[string]*tableState) []string {
	var losses []string
	var names []string
	for n := range pre {
		names = append(names, n)
	}
	sort.Strings(names)
	renamedTo := map[string]bool{}
	for _, n := range names {
		b := pre[n]
		a, ok := post[n]
		if !ok {
			// A rename: a table that is new holds every row and value.
			found := ""
			var cands []string
			for m := range post {
				cands = append(cands, m)
			}
			sort.Strings(cands)
			for _, m := range cands {
				if _, existed := pre[m]; existed || renamedTo[m] {
					continue
				}
				if post[m].readErr == nil && post[m].rows >= b.rows && holdsAll(post[m], b) {
					found = m
					break
				}
			}
			if found == "" {
				losses = append(losses, fmt.Sprintf("the table %s, which held %d rows, is gone", n, b.rows))
				continue
			}
			renamedTo[found] = true
			a = post[found]
		}
		if a.readErr != nil {
			losses = append(losses, fmt.Sprintf("the rows of %s can no longer be read (%v)", n, a.readErr))
			continue
		}
		if a.rows < b.rows {
			// Lost rows take their values with them; the columns are not
			// listed again.
			losses = append(losses, fmt.Sprintf("%s held %d rows and now holds %d", n, b.rows, a.rows))
			continue
		}
		after := map[string]bool{}
		for _, c := range a.columns {
			after[c] = true
		}
		before := map[string]bool{}
		for _, c := range b.columns {
			before[c] = true
		}
		usedNew := map[string]bool{}
		for _, c := range b.columns {
			if after[c] {
				if a.nonNull[c] < b.nonNull[c] {
					losses = append(losses, fmt.Sprintf("the column %s.%s held %d values and now holds %d", n, c, b.nonNull[c], a.nonNull[c]))
				}
				continue
			}
			// A rename: a new column holds the same values.
			renamed := false
			for _, nc := range a.columns {
				if !before[nc] && !usedNew[nc] && a.prints[nc] == b.prints[c] {
					usedNew[nc], renamed = true, true
					break
				}
			}
			if !renamed && b.nonNull[c] > 0 {
				losses = append(losses, fmt.Sprintf("the column %s.%s, which held %d values, is gone", n, c, b.nonNull[c]))
			}
		}
	}
	return losses
}
