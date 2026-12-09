package teamstore

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
)

// ErrForbiddenSQL means a statement tried to reach another database file,
// load code or copy the database out. A team's handle holds one file, and
// nothing run through it may open another.
var ErrForbiddenSQL = errors.New("teamstore: ATTACH, DETACH, VACUUM INTO and load_extension are refused on a team's file")

// forbidden reports whether the statement text names a word that opens a
// second file, ignoring words inside string literals, quoted names and
// comments.
func forbidden(q string) bool {
	vacuum := false // a VACUUM statement is open, where INTO copies the database out
	i := 0
	for i < len(q) {
		c := q[i]
		switch {
		case c == '-' && strings.HasPrefix(q[i:], "--"):
			for i < len(q) && q[i] != '\n' {
				i++
			}
		case c == '/' && strings.HasPrefix(q[i:], "/*"):
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += end + 4
		case c == '\'' || c == '"' || c == '`' || c == '[':
			close := c
			if c == '[' {
				close = ']'
			}
			i++
			for i < len(q) {
				if q[i] == close {
					if i+1 < len(q) && q[i+1] == close && close != ']' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			i++
		case isWord(c):
			j := i
			for j < len(q) && isWord(q[j]) {
				j++
			}
			w := strings.ToLower(q[i:j])
			switch {
			case w == "attach", w == "detach", w == "load_extension":
				return true
			case w == "vacuum":
				vacuum = true
			case w == "into" && vacuum:
				return true
			}
			i = j
		default:
			if c == ';' {
				vacuum = false
			}
			i++
		}
	}
	return false
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// guardDriver wraps SQLite's driver so that each connection refuses the
// statements forbidden above and takes the settings every team file uses.
type guardDriver struct{ d driver.Driver }

func (g guardDriver) Open(name string) (driver.Conn, error) {
	c, err := g.d.Open(name)
	if err != nil {
		return nil, err
	}
	if e, ok := c.(driver.ExecerContext); ok {
		for _, p := range []string{"PRAGMA cache_size = -256", "PRAGMA mmap_size = 0", "PRAGMA journal_size_limit = 4194304"} {
			if _, err := e.ExecContext(context.Background(), p, nil); err != nil {
				c.Close()
				return nil, err
			}
		}
	}
	return &guardConn{c: c}, nil
}

type guardConn struct{ c driver.Conn }

func (c *guardConn) Prepare(q string) (driver.Stmt, error) {
	if forbidden(q) {
		return nil, ErrForbiddenSQL
	}
	return c.c.Prepare(q)
}

func (c *guardConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if forbidden(q) {
		return nil, ErrForbiddenSQL
	}
	if p, ok := c.c.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, q)
	}
	return c.c.Prepare(q)
}

func (c *guardConn) Close() error { return c.c.Close() }

func (c *guardConn) Begin() (driver.Tx, error) { return c.c.Begin() } //lint:ignore SA1019 forwarded as is

func (c *guardConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, o)
	}
	return c.c.Begin() //lint:ignore SA1019 the driver has no BeginTx
}

func (c *guardConn) ExecContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	if forbidden(q) {
		return nil, ErrForbiddenSQL
	}
	if e, ok := c.c.(driver.ExecerContext); ok {
		return e.ExecContext(ctx, q, a)
	}
	return nil, driver.ErrSkip
}

func (c *guardConn) QueryContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	if forbidden(q) {
		return nil, ErrForbiddenSQL
	}
	if e, ok := c.c.(driver.QueryerContext); ok {
		return e.QueryContext(ctx, q, a)
	}
	return nil, driver.ErrSkip
}

func (c *guardConn) CheckNamedValue(v *driver.NamedValue) error {
	if n, ok := c.c.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func (c *guardConn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *guardConn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *guardConn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}
