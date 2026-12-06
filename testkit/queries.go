package testkit

import (
	"context"
	"database/sql/driver"
	"sync/atomic"
)

// Queries counts the statements an app's database runs, so that Run can
// find a list whose number of queries grows with the number of records it
// shows: one query for the list and one more for each record, the pattern
// known as N+1. A list like that is quick with ten records and slow with a
// thousand.
//
// Open the app's database for the test through the counter, and give the
// counter to Run in Options.Queries:
//
//	q := new(testkit.Queries)
//	db, err := sqlitex.OpenWith(path, q.Wrap)
//
// Every statement run counts once, whether it was prepared first or not.
// Beginning and ending a transaction does not count.
type Queries struct{ n atomic.Int64 }

// Count returns the number of statements run so far.
func (q *Queries) Count() int64 { return q.n.Load() }

// Wrap returns d with every statement counted. Pass it to sqlitex.OpenWith.
func (q *Queries) Wrap(d driver.Driver) driver.Driver { return countingDriver{d: d, q: q} }

type countingDriver struct {
	d driver.Driver
	q *Queries
}

func (d countingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.d.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingConn{c: c, q: d.q}, nil
}

// countingConn forwards every method the driver's connection has, so that
// database/sql behaves as it does without the counter.
type countingConn struct {
	c driver.Conn
	q *Queries
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.c.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &countingStmt{s: s, q: c.q}, nil
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	p, ok := c.c.(driver.ConnPrepareContext)
	if !ok {
		return c.Prepare(query)
	}
	s, err := p.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &countingStmt{s: s, q: c.q}, nil
}

func (c *countingConn) Close() error { return c.c.Close() }

func (c *countingConn) Begin() (driver.Tx, error) { return c.c.Begin() } //lint:ignore SA1019 forwarded as is

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.c.Begin() //lint:ignore SA1019 the driver has no BeginTx
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := c.c.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip // database/sql prepares the statement instead, which counts
	}
	c.q.n.Add(1)
	return e.ExecContext(ctx, query, args)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.c.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	c.q.n.Add(1)
	return qc.QueryContext(ctx, query, args)
}

func (c *countingConn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *countingConn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *countingConn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type countingStmt struct {
	s driver.Stmt
	q *Queries
}

func (s *countingStmt) Close() error  { return s.s.Close() }
func (s *countingStmt) NumInput() int { return s.s.NumInput() }

func (s *countingStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.q.n.Add(1)
	return s.s.Exec(args) //lint:ignore SA1019 forwarded as is
}

func (s *countingStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.q.n.Add(1)
	return s.s.Query(args) //lint:ignore SA1019 forwarded as is
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.q.n.Add(1)
	if e, ok := s.s.(driver.StmtExecContext); ok {
		return e.ExecContext(ctx, args)
	}
	v, err := values(args)
	if err != nil {
		return nil, err
	}
	return s.s.Exec(v) //lint:ignore SA1019 the driver has no ExecContext
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.q.n.Add(1)
	if qc, ok := s.s.(driver.StmtQueryContext); ok {
		return qc.QueryContext(ctx, args)
	}
	v, err := values(args)
	if err != nil {
		return nil, err
	}
	return s.s.Query(v) //lint:ignore SA1019 the driver has no QueryContext
}

func values(args []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		if a.Name != "" {
			return nil, driver.ErrSkip
		}
		out[i] = a.Value
	}
	return out, nil
}
