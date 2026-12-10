package testkit

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Plans records the statements an app's database runs, so that CheckPlans
// can read SQLite's query plan for each one on a database of realistic size
// and find the ones that read a whole growing table. Open the database
// through the recorder, run the app's pages, then call CheckPlans:
//
//	p := new(testkit.Plans)
//	db, err := sqlitex.OpenWith(path, p.Wrap)
//
// Each statement is kept once, by its text, with the arguments it last ran
// with, in memory only: the arguments are used to ask SQLite for the plan
// and never appear in a finding or an error. BEGIN, COMMIT, ROLLBACK,
// SAVEPOINT, RELEASE and PRAGMA are not recorded.
type Plans struct {
	mu     sync.Mutex
	stmts  map[string][]driver.NamedValue
	order  []string
	paused atomic.Int32
}

// Wrap returns d with every statement recorded. Pass it to sqlitex.OpenWith.
// It composes with Queries.Wrap in either order.
func (p *Plans) Wrap(d driver.Driver) driver.Driver { return planDriver{d: d, p: p} }

// Reset forgets every statement recorded so far.
func (p *Plans) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stmts, p.order = nil, nil
}

// Statements returns the number of distinct statements recorded.
func (p *Plans) Statements() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.order)
}

var recordedVerbs = map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "WITH": true, "REPLACE": true}

func (p *Plans) record(query string, args []driver.NamedValue) {
	if p.paused.Load() > 0 || !recordedVerbs[firstWord(query)] {
		return
	}
	cp := append([]driver.NamedValue(nil), args...)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stmts == nil {
		p.stmts = map[string][]driver.NamedValue{}
	}
	if _, ok := p.stmts[query]; !ok {
		p.order = append(p.order, query)
	}
	p.stmts[query] = cp
}

// firstWord is the statement's first keyword, after any comments.
func firstWord(q string) string {
	_, code := splitSQL(q)
	f := strings.Fields(code)
	if len(f) == 0 {
		return ""
	}
	return strings.ToUpper(strings.TrimLeft(f[0], "("))
}

// PlanFinding is one problem, or one declared scan, in a statement's plan.
type PlanFinding struct {
	// Level is "fail", "warn" or "declared".
	Level string
	// Table is the table the finding is about.
	Table string
	// SQL is the statement, its whitespace collapsed, its comments removed
	// and its string literals replaced by '?', so it never holds a value.
	SQL string
	// Detail is the line of SQLite's EXPLAIN QUERY PLAN the finding is
	// about.
	Detail string
	// Reason is one sentence saying what is wrong and how to fix it, or,
	// for a declared scan, the reason the statement gives.
	Reason string
}

// PlanOptions adjusts CheckPlans.
type PlanOptions struct {
	// GrowingRows is the row count from which a table counts as growing.
	// Zero means 1000.
	GrowingRows int
}

const scanFix = "add an index in a migration, add a LIMIT, or declare the scan with a scan: comment and a reason"

var (
	reScan    = regexp.MustCompile(`^SCAN (\S+)`)
	reSearch  = regexp.MustCompile(`^SEARCH (\S+)`)
	reTemp    = regexp.MustCompile(`USE TEMP B-TREE FOR`)
	reLimit   = regexp.MustCompile(`(?i)\bLIMIT\b`)
	reSpace   = regexp.MustCompile(`\s+`)
	reAlias   = regexp.MustCompile(`(?i)(?:\b(?:FROM|JOIN|UPDATE|INTO)\b|,)\s*([A-Za-z_][A-Za-z0-9_]*)(?:\s+(?:AS\s+)?([A-Za-z_][A-Za-z0-9_]*))?`)
	reCTE     = regexp.MustCompile(`(?i)(?:\bWITH\b(?:\s+RECURSIVE)?|,)\s*([A-Za-z_][A-Za-z0-9_]*)\s*(?:\([^)]*\))?\s+AS\s*(?:NOT\s+)?(?:MATERIALIZED\s+)?\(`)
	reDerived = regexp.MustCompile(`(?i)\)\s*(?:AS\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
)

// notAlias are words that can follow a table name without being its alias.
var notAlias = map[string]bool{
	"WHERE": true, "SET": true, "ON": true, "ORDER": true, "GROUP": true, "LIMIT": true,
	"JOIN": true, "LEFT": true, "RIGHT": true, "INNER": true, "OUTER": true, "CROSS": true,
	"NATURAL": true, "USING": true, "HAVING": true, "UNION": true, "EXCEPT": true,
	"INTERSECT": true, "VALUES": true, "SELECT": true, "DEFAULT": true, "RETURNING": true,
	"WINDOW": true, "AS": true, "INDEXED": true, "NOT": true, "OFFSET": true,
}

// CheckPlans reads SQLite's query plan for every recorded statement on db as
// it is now, and reports each statement that reads a whole growing table: a
// table with at least GrowingRows rows. A full scan of a growing table is a
// fail; one that can stop early at a LIMIT without sorting is a warn, as is
// a sort after a search. A statement carrying the comment /* scan: reason */
// or -- scan: reason is reported as declared instead, with its reason, and
// the declaration covers that statement's text only. Tables named kit_* or
// sqlite_* belong to the kit and SQLite and are skipped.
//
// CheckPlans never changes db. Findings are sorted fail, warn, declared,
// then by table and SQL.
func CheckPlans(ctx context.Context, db *sql.DB, p *Plans, o PlanOptions) ([]PlanFinding, error) {
	return checkPlans(ctx, db, p, o)
}

type planReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkPlans(ctx context.Context, db planReader, p *Plans, o PlanOptions) ([]PlanFinding, error) {
	growing := o.GrowingRows
	if growing <= 0 {
		growing = 1000
	}
	p.paused.Add(1)
	defer p.paused.Add(-1)

	p.mu.Lock()
	order := append([]string(nil), p.order...)
	args := map[string][]driver.NamedValue{}
	for k, v := range p.stmts {
		args[k] = v
	}
	p.mu.Unlock()

	type countedTable struct {
		name string
		main bool
	}
	rows := map[countedTable]int64{}
	tableRows := func(t string, inMain bool) (int64, bool, error) {
		key := countedTable{t, inMain}
		if n, ok := rows[key]; ok {
			return n, n >= 0, nil
		}
		lookup := `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`
		quoted := `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
		if inMain {
			lookup = `SELECT count(*) FROM main.sqlite_master WHERE type = 'table' AND name = ? COLLATE NOCASE`
			quoted = "main." + quoted
		}
		var c int
		if err := db.QueryRowContext(ctx, lookup, t).Scan(&c); err != nil {
			return 0, false, err
		}
		if c == 0 {
			rows[key] = -1
			return 0, false, nil
		}
		var n int64
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+quoted).Scan(&n); err != nil {
			return 0, false, err
		}
		rows[key] = n
		return n, true, nil
	}

	var out []PlanFinding
	for _, q := range order {
		comments, code := splitSQL(q)
		shown := showSQL(code)
		declared, declaredReason := false, ""
		for _, c := range comments {
			if r, ok := strings.CutPrefix(strings.TrimSpace(c), "scan:"); ok {
				declared, declaredReason = true, strings.TrimSpace(r)
			}
		}
		aliases := map[string]string{}
		for _, m := range reAlias.FindAllStringSubmatch(code, -1) {
			if m[2] != "" && !notAlias[strings.ToUpper(m[2])] {
				aliases[m[2]] = m[1]
			}
		}
		derived := map[string]bool{}
		for _, m := range reCTE.FindAllStringSubmatch(code, -1) {
			derived[m[1]] = true
		}
		for _, m := range reDerived.FindAllStringSubmatch(code, -1) {
			if !notAlias[strings.ToUpper(m[1])] {
				derived[m[1]] = true
			}
		}

		plan, err := explain(ctx, db, q, args[q])
		if err != nil {
			return nil, fmt.Errorf("testkit: the query plan of %q: %w", shown, err)
		}
		mainTargets, err := mainPlanTargets(ctx, db, q, args[q], plan)
		if err != nil {
			return nil, fmt.Errorf("testkit: checking the schema of a plan target: %w", err)
		}
		type hit struct {
			table, detail string
			n             int64
		}
		var scans, searches, unresolved []hit
		temp, tempDetail := false, ""
		for i, line := range plan {
			if reTemp.MatchString(line) {
				temp, tempDetail = true, line
				continue
			}
			var name string
			isScan := false
			if m := reScan.FindStringSubmatch(line); m != nil {
				name, isScan = m[1], true
			} else if m := reSearch.FindStringSubmatch(line); m != nil {
				// An automatic index is built by reading the whole table
				// each time the statement runs, so it counts as a scan.
				name, isScan = m[1], strings.Contains(line, "USING AUTOMATIC")
			} else {
				continue
			}
			if strings.HasPrefix(name, "(") || name == "CONSTANT" || derived[name] {
				continue
			}
			mainTable, inMain := mainTargets[i]
			if inMain {
				name = mainTable
			} else if strings.Contains(name, ".") {
				unresolved = append(unresolved, hit{name, line, 0})
				continue
			}
			n, ok, err := tableRows(name, inMain)
			if err == nil && !ok && !inMain {
				if real, isAlias := aliases[name]; isAlias {
					name = real
					n, ok, err = tableRows(name, false)
				}
			}
			if err != nil {
				return nil, fmt.Errorf("testkit: counting the rows of a table in %q: %w", shown, err)
			}
			reservedName := name
			if inMain && ok {
				reservedName = strings.ToLower(name)
			}
			if strings.HasPrefix(reservedName, "kit_") || strings.HasPrefix(reservedName, "sqlite_") {
				continue
			}
			if !ok {
				// A name in the plan that is neither a table, an alias the
				// check can follow, a CTE nor a subquery: say so rather than
				// pass the statement unchecked.
				unresolved = append(unresolved, hit{name, line, 0})
				continue
			}
			if n < int64(growing) {
				continue
			}
			if isScan {
				scans = append(scans, hit{name, line, n})
			} else {
				searches = append(searches, hit{name, line, n})
			}
		}
		limited := reLimit.MatchString(topLevel(shown))
		for _, h := range unresolved {
			out = append(out, PlanFinding{Level: "fail", Table: h.table, SQL: shown, Detail: h.detail,
				Reason: fmt.Sprintf("The check cannot tell which table %s names in this statement, so it cannot say whether the statement reads a whole growing table; name the table directly or with an alias after FROM or JOIN.", h.table)})
		}

		rowCounts := map[string]int64{}
		var found []PlanFinding
		seen := map[string]bool{}
		add := func(f PlanFinding) {
			k := f.Level + "\x00" + f.Table
			if !seen[k] {
				seen[k] = true
				found = append(found, f)
			}
		}
		for _, h := range scans {
			rowCounts[h.table] = h.n
			if limited && !temp {
				add(PlanFinding{Level: "warn", Table: h.table, SQL: shown, Detail: h.detail,
					Reason: fmt.Sprintf("%s has %d rows, and this statement scans it until its LIMIT is reached, which is quick for the first rows and slow for a page far down the table.", h.table, h.n)})
				continue
			}
			add(PlanFinding{Level: "fail", Table: h.table, SQL: shown, Detail: h.detail,
				Reason: fmt.Sprintf("%s has %d rows, and this statement reads every one of them; %s.", h.table, h.n, scanFix)})
		}
		if temp {
			for _, h := range searches {
				rowCounts[h.table] = h.n
				add(PlanFinding{Level: "warn", Table: h.table, SQL: shown, Detail: tempDetail,
					Reason: fmt.Sprintf("%s has %d rows, and this statement sorts the rows it finds in a temporary B-tree, which an index covering the ORDER BY would avoid.", h.table, h.n)})
			}
		}
		if declared && len(found) > 0 {
			if declaredReason == "" {
				f := found[0]
				out = append(out, PlanFinding{Level: "fail", Table: f.Table, SQL: shown, Detail: f.Detail,
					Reason: "The statement declares a scan of " + f.Table + ", but a scan: comment needs a reason."})
				continue
			}
			done := map[string]bool{}
			for _, f := range found {
				if done[f.Table] {
					continue
				}
				done[f.Table] = true
				out = append(out, PlanFinding{Level: "declared", Table: f.Table, SQL: shown, Detail: f.Detail,
					Reason: fmt.Sprintf("declared: %s (%s, %d rows)", declaredReason, f.Table, rowCounts[f.Table])})
			}
			continue
		}
		out = append(out, found...)
	}
	rank := map[string]int{"fail": 0, "warn": 1, "declared": 2}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Level] != rank[b.Level] {
			return rank[a.Level] < rank[b.Level]
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.SQL < b.SQL
	})
	return out, nil
}

// topLevel is sql without anything inside parentheses, so that a LIMIT in a
// subquery is not taken for the statement's own.
func topLevel(sql string) string {
	var b strings.Builder
	depth := 0
	for _, r := range sql {
		switch {
		case r == '(':
			depth++
		case r == ')':
			if depth > 0 {
				depth--
			}
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// explain returns the detail lines of the statement's query plan.
func explain(ctx context.Context, db planReader, q string, args []driver.NamedValue) ([]string, error) {
	vals := make([]any, len(args))
	for i, a := range args {
		if a.Name != "" {
			vals[i] = sql.Named(a.Name, a.Value)
		} else {
			vals[i] = a.Value
		}
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, vals...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			return nil, err
		}
		out = append(out, detail)
	}
	return out, rows.Err()
}

// splitSQL separates a statement's comments from its code. Text inside a
// string literal or a quoted name is code, never a comment.
func splitSQL(q string) (comments []string, code string) {
	var b strings.Builder
	for i := 0; i < len(q); {
		switch {
		case q[i] == '\'' || q[i] == '"' || q[i] == '`':
			quote := q[i]
			j := i + 1
			for j < len(q) {
				if q[j] == quote {
					if j+1 < len(q) && q[j+1] == quote {
						j += 2
						continue
					}
					break
				}
				j++
			}
			end := min(j+1, len(q))
			b.WriteString(q[i:end])
			i = end
		case strings.HasPrefix(q[i:], "/*"):
			j := strings.Index(q[i+2:], "*/")
			if j < 0 {
				comments = append(comments, q[i+2:])
				i = len(q)
			} else {
				comments = append(comments, q[i+2:i+2+j])
				i += j + 4
			}
			b.WriteByte(' ')
		case strings.HasPrefix(q[i:], "--"):
			j := strings.IndexByte(q[i:], '\n')
			if j < 0 {
				comments = append(comments, q[i+2:])
				i = len(q)
			} else {
				comments = append(comments, q[i+2:i+j])
				i += j
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(q[i])
			i++
		}
	}
	return comments, b.String()
}

// showSQL is code fit to print: string literals, and double-quoted text,
// which SQLite may read as a string, become '?', and whitespace collapses.
func showSQL(code string) string {
	var b strings.Builder
	for i := 0; i < len(code); {
		if q := code[i]; q == '\'' || q == '"' {
			j := i + 1
			for j < len(code) {
				if code[j] == q {
					if j+1 < len(code) && code[j+1] == q {
						j += 2
						continue
					}
					break
				}
				j++
			}
			b.WriteString("'?'")
			i = min(j+1, len(code))
			continue
		}
		b.WriteByte(code[i])
		i++
	}
	return strings.TrimSpace(reSpace.ReplaceAllString(b.String(), " "))
}

type planDriver struct {
	d driver.Driver
	p *Plans
}

func (d planDriver) Open(name string) (driver.Conn, error) {
	c, err := d.d.Open(name)
	if err != nil {
		return nil, err
	}
	return &planConn{c: c, p: d.p}, nil
}

// planConn forwards every method the driver's connection has, so that
// database/sql behaves as it does without the recorder.
type planConn struct {
	c driver.Conn
	p *Plans
}

func (c *planConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.c.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &planStmt{s: s, p: c.p, query: query}, nil
}

func (c *planConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	pc, ok := c.c.(driver.ConnPrepareContext)
	if !ok {
		return c.Prepare(query)
	}
	s, err := pc.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &planStmt{s: s, p: c.p, query: query}, nil
}

func (c *planConn) Close() error { return c.c.Close() }

func (c *planConn) Begin() (driver.Tx, error) { return c.c.Begin() } //lint:ignore SA1019 forwarded as is

func (c *planConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.c.Begin() //lint:ignore SA1019 the driver has no BeginTx
}

func (c *planConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := c.c.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	r, err := e.ExecContext(ctx, query, args)
	if err != driver.ErrSkip {
		c.p.record(query, args)
	}
	return r, err
}

func (c *planConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.c.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	r, err := qc.QueryContext(ctx, query, args)
	if err != driver.ErrSkip {
		c.p.record(query, args)
	}
	return r, err
}

func (c *planConn) CheckNamedValue(v *driver.NamedValue) error {
	if n, ok := c.c.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func (c *planConn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *planConn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *planConn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type planStmt struct {
	s     driver.Stmt
	p     *Plans
	query string
}

func (s *planStmt) Close() error  { return s.s.Close() }
func (s *planStmt) NumInput() int { return s.s.NumInput() }

func named(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, a := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return out
}

func (s *planStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.p.record(s.query, named(args))
	return s.s.Exec(args) //lint:ignore SA1019 forwarded as is
}

func (s *planStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.p.record(s.query, named(args))
	return s.s.Query(args) //lint:ignore SA1019 forwarded as is
}

func (s *planStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.p.record(s.query, args)
	if e, ok := s.s.(driver.StmtExecContext); ok {
		return e.ExecContext(ctx, args)
	}
	v, err := values(args)
	if err != nil {
		return nil, err
	}
	return s.s.Exec(v) //lint:ignore SA1019 the driver has no ExecContext
}

func (s *planStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.p.record(s.query, args)
	if qc, ok := s.s.(driver.StmtQueryContext); ok {
		return qc.QueryContext(ctx, args)
	}
	v, err := values(args)
	if err != nil {
		return nil, err
	}
	return s.s.Query(v) //lint:ignore SA1019 the driver has no QueryContext
}
