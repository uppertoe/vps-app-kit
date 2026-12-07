package testkit

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

// foreignKey is one column's reference to a parent table.
type foreignKey struct {
	from, table, to string
}

func foreignKeys(ctx context.Context, db *sql.DB, table string) ([]foreignKey, error) {
	rows, err := db.QueryContext(ctx, `SELECT "from", "table", coalesce("to", '') FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []foreignKey
	for rows.Next() {
		var f foreignKey
		if err := rows.Scan(&f.from, &f.table, &f.to); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// checkInRe finds CHECK constraints of the form col IN ('a', 'b').
var checkInRe = regexp.MustCompile(`(?i)["\x60\[]?([A-Za-z_][A-Za-z0-9_]*)["\x60\]]?\s+IN\s*\(([^()]*)\)`)

var quotedRe = regexp.MustCompile(`'((?:[^']|'')*)'|(-?\d+(?:\.\d+)?)`)

// allowedValues reads col IN (...) lists from the table's CREATE statement.
func allowedValues(createSQL string) map[string][]any {
	out := map[string][]any{}
	for _, m := range checkInRe.FindAllStringSubmatch(createSQL, -1) {
		col := strings.ToLower(m[1])
		var vals []any
		for _, q := range quotedRe.FindAllStringSubmatch(m[2], -1) {
			if q[2] != "" {
				vals = append(vals, q[2])
			} else {
				vals = append(vals, strings.ReplaceAll(q[1], "''", "'"))
			}
		}
		if len(vals) > 0 {
			out[col] = vals
		}
	}
	return out
}

// generateRows adds n rows to every ordinary table, parents before
// children, so that each foreign key points at a real row.
func generateRows(ctx context.Context, db *sql.DB, n int) error {
	tables, err := userTables(ctx, db)
	if err != nil {
		return err
	}
	fks := map[string][]foreignKey{}
	for _, tb := range tables {
		if fks[tb], err = foreignKeys(ctx, db, tb); err != nil {
			return err
		}
	}
	// Parents first; a cycle or a self-reference is seeded in name order.
	done := map[string]bool{}
	var order []string
	for len(order) < len(tables) {
		progress := false
		for _, tb := range tables {
			if done[tb] {
				continue
			}
			ready := true
			for _, f := range fks[tb] {
				if f.table != tb && !done[f.table] && contains(tables, f.table) {
					ready = false
				}
			}
			if ready {
				done[tb], progress = true, true
				order = append(order, tb)
			}
		}
		if !progress {
			for _, tb := range tables {
				if !done[tb] {
					done[tb] = true
					order = append(order, tb)
					break
				}
			}
		}
	}
	for _, tb := range order {
		var createSQL string
		_ = db.QueryRowContext(ctx, `SELECT coalesce(sql, '') FROM sqlite_master WHERE type = 'table' AND name = ?`, tb).Scan(&createSQL)
		cols, err := tableColumns(ctx, db, tb)
		if err != nil {
			return err
		}
		allowed := allowedValues(createSQL)
		for i := 0; i < n; i++ {
			// Each attempt varies the values' style, so a CHECK on one
			// column's shape has more than one chance.
			var lastErr error
			for style := 0; style < 4; style++ {
				if lastErr = insertRow(ctx, db, tb, cols, fks[tb], allowed, i, style); lastErr == nil {
					break
				}
			}
			// A table the generator cannot fill is reported by the
			// caller when it holds no rows at all.
			_ = lastErr
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// rowidAlias reports whether the column is the table's INTEGER PRIMARY KEY.
func rowidAlias(c column, cols []column) bool {
	if c.pk != 1 || !strings.EqualFold(strings.TrimSpace(c.typ), "INTEGER") {
		return false
	}
	for _, o := range cols {
		if o.pk > 1 {
			return false
		}
	}
	return true
}

func insertRow(ctx context.Context, db *sql.DB, table string, cols []column, fks []foreignKey, allowed map[string][]any, i, style int) error {
	var names []string
	var args []any
	for _, c := range cols {
		if c.hidden != 0 || rowidAlias(c, cols) {
			continue
		}
		v, ok, err := valueFor(ctx, db, table, c, fks, allowed, i, style)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		names = append(names, quoteIdent(c.name))
		args = append(args, v)
	}
	q := "INSERT INTO " + quoteIdent(table)
	if len(names) == 0 {
		q += " DEFAULT VALUES"
	} else {
		q += " (" + strings.Join(names, ", ") + ") VALUES (" + strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ") + ")"
	}
	_, err := db.ExecContext(ctx, q, args...)
	return err
}

// valueFor makes a value for row i of the column. ok is false when the
// column is better left to its default.
func valueFor(ctx context.Context, db *sql.DB, table string, c column, fks []foreignKey, allowed map[string][]any, i, style int) (any, bool, error) {
	for _, f := range fks {
		if !strings.EqualFold(f.from, c.name) {
			continue
		}
		to := f.to
		if to == "" {
			to = "rowid"
		}
		var v any
		err := db.QueryRowContext(ctx, "SELECT "+quoteIdent(to)+" FROM "+quoteIdent(f.table)+" ORDER BY rowid LIMIT 1 OFFSET ?", i).Scan(&v)
		if err == sql.ErrNoRows {
			err = db.QueryRowContext(ctx, "SELECT "+quoteIdent(to)+" FROM "+quoteIdent(f.table)+" ORDER BY rowid LIMIT 1").Scan(&v)
		}
		if err == sql.ErrNoRows {
			if f.table == table || !c.notNull {
				return nil, true, nil
			}
			return nil, false, fmt.Errorf("%s.%s refers to %s, which holds no rows", table, c.name, f.table)
		}
		if err != nil {
			return nil, false, err
		}
		return v, true, nil
	}
	if vals := allowed[strings.ToLower(c.name)]; len(vals) > 0 {
		return vals[(i+style)%len(vals)], true, nil
	}
	name := strings.ToLower(c.name)
	typ := strings.ToUpper(c.typ)
	n := i + 1
	switch {
	case strings.Contains(typ, "INT"):
		if style == 1 {
			return n % 2, true, nil // a flag column such as CHECK (x IN (0, 1))
		}
		return n, true, nil
	case strings.Contains(typ, "REAL"), strings.Contains(typ, "FLOA"), strings.Contains(typ, "DOUB"):
		return float64(n) + 0.5, true, nil
	case strings.Contains(typ, "BLOB"):
		return []byte(fmt.Sprintf("seed-%d", n)), true, nil
	}
	switch style {
	case 1:
		return fmt.Sprintf("seed%d@example.org", n), true, nil
	case 2:
		return fmt.Sprintf("2026-01-%02dT09:00:00Z", n%28+1), true, nil
	case 3:
		return fmt.Sprint(n), true, nil
	}
	switch {
	case strings.Contains(name, "email"):
		return fmt.Sprintf("seed%d@example.org", n), true, nil
	case strings.HasSuffix(name, "_at"), strings.Contains(name, "time"):
		return fmt.Sprintf("2026-01-%02dT09:00:00Z", n%28+1), true, nil
	case strings.Contains(name, "date") || strings.HasSuffix(name, "_on"):
		return fmt.Sprintf("2026-01-%02d", n%28+1), true, nil
	case strings.Contains(name, "url"):
		return fmt.Sprintf("https://example.org/%d", n), true, nil
	}
	return fmt.Sprintf("Seed %s %s %d", table, c.name, n), true, nil
}
