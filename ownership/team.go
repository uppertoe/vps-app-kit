package ownership

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// TODO(team rename): this file speaks of teams, and the code it touches still
// says tenant, workspace and tenancy (Tenanted, ValidTenant, the tenant column, the
// tenancy key in app.yaml). A separate change renames those.
//
// This file is the team handle: the one way an app that declares
// tenancy reaches the rows of a tenanted table.
//
//	w, err := p.Team(ctx)                       // the team of this request or job
//	rows, err := w.Rows(ctx, "SELECT ... FROM requests WHERE ...", args...)
//	id, err := w.Insert(ctx, "requests", ownership.Set{"body": body})
//	n, err := w.Update(ctx, "requests", ownership.Set{"closed": 1}, "id = ?", id)
//	n, err := w.Delete(ctx, "requests", "id = ?", id)
//
// The handle takes its team from the context the router (or the job
// queue) verified, and a caller can neither name another one nor omit it:
// there is no parameter for a team, and a context that carries none, or
// one built with gateway.WithIdentity, gives ErrNoTeam.
//
// A read runs with a common table expression for every declared table,
// named as the table is, that holds only the team's rows (and the
// shared baseline). In SQLite a name defined by WITH hides a table of the
// same name for the whole statement, subqueries and joins included, so SQL
// written against the plain table name reads only the team. A write
// names its table as an argument, and the handle puts the team's
// column into the statement itself.
//
// This is a safeguard in the application, not row-level security: SQLite
// enforces nothing about teams, and a statement that reaches the
// database any other way reaches every row. The handle is the only way the
// kit offers, and kitlint refuses, in an app that declares tenancy, the
// others (see cmd/kitlint). The handle also does not decide who within a
// team may read or change a record; Check, Visible and Grant.Where do,
// and their conditions go in the statement as before.

// ErrNoTeam means the context names no verified team: it is not a
// request that the router admitted with a tenant, or a job queued with one.
var ErrNoTeam = errors.New("ownership: this context names no verified team")

// ErrRefused means the team handle will not run the statement. The
// message says which rule it broke. It is a programming error: answer it as
// any other failure.
var ErrRefused = errors.New("ownership: the team handle refuses this statement")

// ErrNoGlobal means the table is not listed under tenancy.global in
// app.yaml.
var ErrNoGlobal = errors.New("ownership: the table is not listed under tenancy.global in app.yaml")

// Set is the columns of one row and their values, for Insert and Update. A
// Set may not name the tenant column of the table, or, on a child table, the
// column that holds its parent.
type Set map[string]any

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Team is one team's view of the database. Build it with
// Policy.Team for each request or job; do not keep it.
type Team struct {
	p  *Policy
	id string
	x  execer
}

// Team returns the handle for the team the context names. It
// answers ErrNotTenanted in an app without tenancy and ErrNoTeam when
// the context carries no verified team.
func (p *Policy) Team(ctx context.Context) (*Team, error) {
	if p == nil {
		return nil, errors.New("ownership: the policy is nil; build it with ownership.New")
	}
	if !p.Tenanted() {
		return nil, ErrNotTenanted
	}
	t, ok := verified.Team(ctx)
	if !ok || t == "" || !gateway.ValidTenant(t) {
		return nil, ErrNoTeam
	}
	return &Team{p: p, id: t, x: p.db}, nil
}

// live is false for the zero Team, which an app can write but which
// names no team.
func (w *Team) live() bool { return w != nil && w.p != nil && w.x != nil && w.id != "" }

// InTx runs f in one transaction, with a handle on it. The transaction is
// rolled back when f returns an error or panics, and committed otherwise.
func (w *Team) InTx(ctx context.Context, f func(*Team) error) (err error) {
	if !w.live() {
		return ErrNoTeam
	}
	db, ok := w.x.(*sql.DB)
	if !ok {
		return errors.New("ownership: InTx is called on a handle that is already in a transaction")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback()
			panic(r)
		}
	}()
	if err = f(&Team{p: w.p, id: w.id, x: tx}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// scoped is the WITH clause that hides every declared table behind its
// team's rows, and the arguments it takes.
func (w *Team) scoped() (string, []any) {
	names := make([]string, 0, len(w.p.tables))
	for n := range w.p.tables {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	var args []any
	b.WriteString("WITH ")
	for i, n := range names {
		t := w.p.tables[n]
		if i > 0 {
			b.WriteString(", ")
		}
		pred := q(t.tenant) + " = ?"
		if t.baseline {
			pred = "(" + pred + " OR " + q(t.tenant) + " IS NULL)"
		}
		b.WriteString(q(n) + " AS NOT MATERIALIZED (SELECT * FROM main." + q(n) + " WHERE " + pred + ")")
		args = append(args, w.id)
	}
	b.WriteString(" ")
	return b.String(), args
}

// Rows runs a SELECT and returns its rows, which are the team's alone.
// Write the query against the plain table names. Only a bare ? may stand for
// an argument.
func (w *Team) Rows(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if !w.live() {
		return nil, ErrNoTeam
	}
	pre, pargs, err := w.read(query)
	if err != nil {
		return nil, err
	}
	return w.x.QueryContext(ctx, pre+query, append(pargs, args...)...)
}

// Row is Rows for a query that returns at most one row.
func (w *Team) Row(ctx context.Context, query string, args ...any) *sql.Row {
	if !w.live() {
		return noRow(ctx, ErrNoTeam)
	}
	pre, pargs, err := w.read(query)
	if err != nil {
		// A refused statement is surfaced through Scan, as the standard
		// library does for a failed query.
		return w.x.QueryRowContext(ctx, "SELECT ?", refusal{err})
	}
	return w.x.QueryRowContext(ctx, pre+query, append(pargs, args...)...)
}

// noRow returns a Row whose Scan reports err, without a database.
func noRow(ctx context.Context, err error) *sql.Row {
	return sql.OpenDB(failing{err}).QueryRowContext(ctx, "SELECT 1")
}

// failing is a connector that never connects, so a Row built on it reports
// err from Scan.
type failing struct{ err error }

func (f failing) Connect(context.Context) (driver.Conn, error) { return nil, f.err }
func (f failing) Driver() driver.Driver                        { return nil }

// refusal is an argument the driver cannot bind, so that Row reports a
// refused statement from Scan.
type refusal struct{ err error }

func (r refusal) Value() (driver.Value, error) { return nil, r.err }

func (w *Team) read(query string) (string, []any, error) {
	toks, err := scan(query, true)
	if err != nil {
		return "", nil, err
	}
	if len(toks) == 0 || toks[0].kind != tokWord || toks[0].low != "select" {
		return "", nil, refused("a query must begin with SELECT; write a change with Insert, Update or Delete")
	}
	if err := refuseSchemaReach(toks); err != nil {
		return "", nil, err
	}
	pre, args := w.scoped()
	return pre, args, nil
}

// Insert adds one row to a tenanted table and returns its key. The row's
// tenant column is the team's; a Set that names it is refused. On a
// child table the Set must name the parent column, and the parent must be a
// record of this team, or Insert answers ErrNotFound and adds nothing.
func (w *Team) Insert(ctx context.Context, tableName string, set Set) (int64, error) {
	if !w.live() {
		return 0, ErrNoTeam
	}
	t, err := w.p.table(tableName)
	if err != nil {
		return 0, err
	}
	cols, vals, err := w.columns(t, set, true)
	if err != nil {
		return 0, err
	}
	if t.parent != "" {
		if _, ok := set[t.parentCol]; !ok {
			return 0, refused(fmt.Sprintf("%s is a child of %s, so the row must name %s", t.name, t.parent, t.parentCol))
		}
	}
	var b strings.Builder
	b.WriteString("INSERT INTO " + q(t.name) + " (")
	for _, c := range cols {
		b.WriteString(q(c) + ", ")
	}
	b.WriteString(q(t.tenant) + ") SELECT ")
	b.WriteString(strings.Repeat("?, ", len(cols)))
	b.WriteString("?")
	args := append(vals, w.id)
	if t.parent != "" {
		pt := w.p.tables[t.parent]
		b.WriteString(" WHERE EXISTS (SELECT 1 FROM " + q(pt.name) + " WHERE " + q(pt.id) + " = ? AND " + q(pt.tenant) + " = ?)")
		args = append(args, set[t.parentCol], w.id)
	}
	res, err := w.x.ExecContext(ctx, b.String(), args...)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return res.LastInsertId()
}

// Update changes the rows of the table that are in the team and meet
// where, and returns how many it changed. where is a condition, with bare ?
// arguments, such as a Grant.Where; an empty where means every row of the
// team. The shared baseline is never changed. A Set that names the
// tenant column, or on a child table its parent column, is refused.
func (w *Team) Update(ctx context.Context, tableName string, set Set, where string, args ...any) (int64, error) {
	if !w.live() {
		return 0, ErrNoTeam
	}
	t, err := w.p.table(tableName)
	if err != nil {
		return 0, err
	}
	if len(set) == 0 {
		return 0, refused("Update needs at least one column to set")
	}
	cols, vals, err := w.columns(t, set, false)
	if err != nil {
		return 0, err
	}
	cond, err := w.condition(t, where)
	if err != nil {
		return 0, err
	}
	pre, pargs := w.scoped()
	var b strings.Builder
	b.WriteString(pre + "UPDATE " + q(t.name) + " SET ")
	for i, c := range cols {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(q(c) + " = ?")
	}
	b.WriteString(cond)
	all := append(append(pargs, vals...), w.id)
	return affected(w.x.ExecContext(ctx, b.String(), append(all, args...)...))
}

// Delete removes the rows of the table that are in the team and meet
// where, and returns how many it removed. See Update for where.
func (w *Team) Delete(ctx context.Context, tableName, where string, args ...any) (int64, error) {
	if !w.live() {
		return 0, ErrNoTeam
	}
	t, err := w.p.table(tableName)
	if err != nil {
		return 0, err
	}
	cond, err := w.condition(t, where)
	if err != nil {
		return 0, err
	}
	pre, pargs := w.scoped()
	return affected(w.x.ExecContext(ctx, pre+"DELETE FROM "+q(t.name)+cond, append(append(pargs, w.id), args...)...))
}

func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// columns validates a Set and returns its columns in a fixed order with
// their values.
func (w *Team) columns(t table, set Set, insert bool) ([]string, []any, error) {
	cols := make([]string, 0, len(set))
	for c := range set {
		if !manifest.SQLiteName.MatchString(c) {
			return nil, nil, refused(fmt.Sprintf("%q is not a plain lower-case column name", c))
		}
		if c == t.tenant {
			return nil, nil, refused(fmt.Sprintf("%s holds the team, which the handle sets; a Set may not name it", c))
		}
		if !insert && t.parent != "" && c == t.parentCol {
			return nil, nil, refused(fmt.Sprintf("%s holds the parent record, which cannot move to another parent", c))
		}
		cols = append(cols, c)
	}
	sort.Strings(cols)
	vals := make([]any, len(cols))
	for i, c := range cols {
		vals[i] = set[c]
	}
	return cols, vals, nil
}

// condition checks a where fragment and returns " WHERE tenant = ? AND (...)".
func (w *Team) condition(t table, where string) (string, error) {
	cond := " WHERE " + q(t.name) + "." + q(t.tenant) + " = ?"
	if strings.TrimSpace(where) == "" {
		return cond, nil
	}
	toks, err := scan(where, true)
	if err != nil {
		return "", err
	}
	depth := 0
	for _, tk := range toks {
		switch {
		case tk.kind == tokPunct && tk.text == "(":
			depth++
		case tk.kind == tokPunct && tk.text == ")":
			depth--
			if depth < 0 {
				return "", refused("the where condition closes a parenthesis it did not open")
			}
		}
	}
	if depth != 0 {
		return "", refused("the where condition leaves a parenthesis open")
	}
	if err := refuseSchemaReach(toks); err != nil {
		return "", err
	}
	return cond + " AND (" + where + ")", nil
}

// Global returns the handle for a table that app.yaml lists under
// tenancy.global. It exists for the few tables that belong to no team,
// and a statement through it may not name any table declared under records.
func (p *Policy) Global(tableName string) (*GlobalTable, error) {
	if p == nil {
		return nil, errors.New("ownership: the policy is nil; build it with ownership.New")
	}
	if !p.globals[tableName] {
		return nil, fmt.Errorf("%w: %s", ErrNoGlobal, tableName)
	}
	return &GlobalTable{p: p, name: tableName}, nil
}

// GlobalTable is the handle for one global table.
type GlobalTable struct {
	p    *Policy
	name string
}

func (g *GlobalTable) check(query string) error {
	toks, err := scan(query, false)
	if err != nil {
		return err
	}
	names := false
	for _, tk := range toks {
		if tk.kind != tokWord && tk.kind != tokQuoted {
			continue
		}
		if _, ok := g.p.tables[tk.low]; ok {
			return refused(fmt.Sprintf("%s is declared under records and holds a team's rows, so a global statement may not name it; use Policy.Team", tk.low))
		}
		if tk.low == g.name {
			names = true
		}
	}
	if !names {
		return refused(fmt.Sprintf("a statement through Global(%q) must name %s", g.name, g.name))
	}
	return refuseSchemaReach(toks)
}

// Rows runs a query that names the global table.
func (g *GlobalTable) Rows(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := g.check(query); err != nil {
		return nil, err
	}
	return g.p.db.QueryContext(ctx, query, args...)
}

// Row is Rows for a query that returns at most one row.
func (g *GlobalTable) Row(ctx context.Context, query string, args ...any) *sql.Row {
	if err := g.check(query); err != nil {
		return g.p.db.QueryRowContext(ctx, "SELECT ?", refusal{err})
	}
	return g.p.db.QueryRowContext(ctx, query, args...)
}

// Exec runs a change that names the global table.
func (g *GlobalTable) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := g.check(query); err != nil {
		return nil, err
	}
	return g.p.db.ExecContext(ctx, query, args...)
}

func refused(why string) error { return fmt.Errorf("%w: %s", ErrRefused, why) }

// --- the statement scanner ---------------------------------------------

type tokKind int

const (
	tokWord tokKind = iota
	tokQuoted
	tokString
	tokParam
	tokPunct
)

type tok struct {
	kind tokKind
	text string
	low  string // lower case, without quotes
}

// scan splits SQL into tokens. It refuses what the handle cannot judge:
// comments, a semicolon, and a NUL byte, and with plainParams only a bare ?
// as a parameter. String literals are one token, so a table's name inside a
// string is not mistaken for a reference.
func scan(s string, plainParams bool) ([]tok, error) {
	var out []tok
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0:
			return nil, refused("the statement holds a NUL byte")
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '-', c == '/' && i+1 < len(s) && s[i+1] == '*':
			return nil, refused("the statement holds a comment, which could hide part of it")
		case c == ';':
			return nil, refused("the statement holds a semicolon; run one statement at a time")
		case c == '\'':
			j := i + 1
			for ; j < len(s); j++ {
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(s) {
				return nil, refused("the statement leaves a string open")
			}
			out = append(out, tok{tokString, s[i : j+1], ""})
			i = j + 1
		case c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			j := i + 1
			var name strings.Builder
			for ; j < len(s); j++ {
				if s[j] == end {
					if end != ']' && j+1 < len(s) && s[j+1] == end {
						name.WriteByte(end)
						j++
						continue
					}
					break
				}
				name.WriteByte(s[j])
			}
			if j >= len(s) {
				return nil, refused("the statement leaves a quoted name open")
			}
			out = append(out, tok{tokQuoted, s[i : j+1], strings.ToLower(name.String())})
			i = j + 1
		case c == '?':
			j := i + 1
			if j < len(s) && s[j] >= '0' && s[j] <= '9' && plainParams {
				return nil, refused("only a bare ? may stand for an argument; the handle numbers them itself")
			}
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			out = append(out, tok{tokParam, s[i:j], ""})
			i = j
		case (c == ':' || c == '@' || c == '$') && i+1 < len(s) && isWordByte(s[i+1]):
			if plainParams {
				return nil, refused("only a bare ? may stand for an argument; the handle binds its own")
			}
			j := i + 1
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			out = append(out, tok{tokParam, s[i:j], ""})
			i = j
		case isWordByte(c):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			w := s[i:j]
			out = append(out, tok{tokWord, w, strings.ToLower(w)})
			i = j
		default:
			out = append(out, tok{tokPunct, string(c), string(c)})
			i++
		}
	}
	return out, nil
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// refuseSchemaReach refuses the ways a statement could leave the shadowed
// names: another schema, SQLite's own catalogue, pragmas, attaching a file,
// loading code.
func refuseSchemaReach(toks []tok) error {
	for i, tk := range toks {
		if tk.kind != tokWord && tk.kind != tokQuoted {
			continue
		}
		if strings.HasPrefix(tk.low, "sqlite_") || strings.HasPrefix(tk.low, "pragma_") {
			return refused("a statement may not read SQLite's own catalogue or call a pragma function")
		}
		if tk.kind == tokWord {
			switch tk.low {
			case "attach", "detach", "pragma", "vacuum", "load_extension", "reindex", "analyze":
				return refused(tk.low + " changes the connection or the database, and an app's SQL does not")
			}
		}
		if (tk.low == "main" || tk.low == "temp" || tk.low == "temporary") && i+1 < len(toks) && toks[i+1].kind == tokPunct && toks[i+1].text == "." {
			return refused("a schema-qualified name reaches past the team's rows; name the table alone")
		}
	}
	return nil
}

// coverage checks, for an app that declares tenancy, that no table or view
// in the database can hold or show a team's rows without being
// declared: every table is under records, under tenancy.global, or one of
// the kit's own (kit_, sched_ and SQLite's), and no view reads a tenanted
// table, since a view's body is not shadowed by the handle.
func (p *Policy) coverage(ctx context.Context) []error {
	rows, err := p.db.QueryContext(ctx, `SELECT type, name, COALESCE(sql, '') FROM main.sqlite_schema WHERE type IN ('table', 'view')`)
	if err != nil {
		return []error{err}
	}
	defer rows.Close()
	var errs []error
	for rows.Next() {
		var typ, name, body string
		if err := rows.Scan(&typ, &name, &body); err != nil {
			return append(errs, err)
		}
		switch typ {
		case "table":
			_, declared := p.tables[name]
			if declared || p.globals[name] || strings.HasPrefix(name, "kit_") || strings.HasPrefix(name, "sched_") || strings.HasPrefix(name, "sqlite_") {
				continue
			}
			if strings.Contains(strings.ToUpper(body), "VIRTUAL TABLE") {
				errs = append(errs, fmt.Errorf("ownership: %s is a virtual table, which the team handle cannot scope; declare it under tenancy.global only if it holds no team's rows", name))
				continue
			}
			errs = append(errs, fmt.Errorf("ownership: the database has a table %s that app.yaml declares neither under records nor under tenancy.global; declare it under records with its tenant column, or list it under tenancy.global with its reason", name))
		case "view":
			// A view's text is not judged as a statement: any word in it
			// that names a declared table counts, comments included.
			for _, w := range strings.FieldsFunc(strings.ToLower(body), func(r rune) bool { return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 0x80) }) {
				if _, ok := p.tables[w]; ok {
					errs = append(errs, fmt.Errorf("ownership: the view %s reads %s, a table kept apart for each team, and a view's body is not scoped by the team handle; read the table through the handle instead", name, w))
					break
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		errs = append(errs, err)
	}
	return errs
}
