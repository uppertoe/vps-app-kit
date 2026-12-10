package sqlitex

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"weak"
)

// SlowTxThreshold is the length at which a transaction counts as slow in
// CounterSnapshot.SlowTx. A transaction holds the one connection, so every
// request waits behind a slow one.
var SlowTxThreshold = 100 * time.Millisecond

// WALWarnBytes is the WAL size at which LogEvery reports the WAL even when
// nothing else has happened. A WAL this large means checkpoints are not
// keeping up, usually because a reader holds a snapshot open.
var WALWarnBytes int64 = 64 << 20

// CounterSnapshot is what the database has been doing, as numbers only:
// never SQL, a table name or an argument.
type CounterSnapshot struct {
	// Waits and WaitTime are how often, and for how long in total, a query
	// waited for the one connection (database/sql's own counts).
	Waits    int64
	WaitTime time.Duration
	// BusyRetries is how many times RetryBusy ran a transaction again after
	// SQLITE_BUSY, across the whole process.
	BusyRetries int64
	// LongestTx is the longest transaction since the previous Counters call
	// for this database, from begin to commit or rollback. Reading it
	// resets it.
	LongestTx time.Duration
	// SlowTx is the number of transactions at or over SlowTxThreshold since
	// the database was opened.
	SlowTx int64
	// WALBytes is the size of the database's WAL file: 0 when there is none,
	// and -1 when sqlitex did not open the database and cannot know.
	WALBytes int64
	// Statements is the number of statements run on the database since it
	// was opened, each run of a prepared statement counting once.
	// Transaction control (BEGIN, COMMIT, ROLLBACK, SAVEPOINT, RELEASE) and
	// PRAGMA do not count. Reading it never resets it.
	Statements int64
}

var busyRetries atomic.Int64

// txState is what sqlitex keeps about one database it opened.
type txState struct {
	observer queryObserver
	path     string
	mu       sync.Mutex
	longest  time.Duration
	slow     atomic.Int64
	stmts    atomic.Int64
}

// count adds one statement unless query is transaction control or a
// PRAGMA.
func (s *txState) count(query string) {
	if !uncounted(query) {
		s.stmts.Add(1)
	}
}

func uncounted(query string) bool {
	q := strings.TrimSpace(query)
	for strings.HasPrefix(q, "/*") || strings.HasPrefix(q, "--") {
		if strings.HasPrefix(q, "--") {
			i := strings.IndexByte(q, '\n')
			if i < 0 {
				return true
			}
			q = strings.TrimSpace(q[i:])
			continue
		}
		i := strings.Index(q, "*/")
		if i < 0 {
			return true
		}
		q = strings.TrimSpace(q[i+2:])
	}
	end := strings.IndexFunc(q, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		end = len(q)
	}
	switch strings.ToUpper(q[:end]) {
	case "BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE", "PRAGMA", "":
		return true
	}
	return false
}

func (s *txState) done(d time.Duration) {
	if d >= SlowTxThreshold {
		s.slow.Add(1)
	}
	s.mu.Lock()
	if d > s.longest {
		s.longest = d
	}
	s.mu.Unlock()
}

// opened maps each *sql.DB that Open made to its state. The key is a weak
// pointer, so the map never keeps a database alive: once a closed database
// is no longer referenced, the garbage collector frees it and a cleanup
// removes its entry.
var opened sync.Map // weak.Pointer[sql.DB] -> *txState

// register records db's state until db is garbage collected.
func register(db *sql.DB, st *txState) {
	k := weak.Make(db)
	opened.Store(k, st)
	runtime.AddCleanup(db, func(k weak.Pointer[sql.DB]) { opened.Delete(k) }, k)
}

// Counters returns db's counters. It resets LongestTx.
func Counters(db *sql.DB) CounterSnapshot {
	s := db.Stats()
	c := CounterSnapshot{
		Waits:       s.WaitCount,
		WaitTime:    s.WaitDuration,
		BusyRetries: ProcessBusyRetries(),
		WALBytes:    -1,
	}
	v, ok := opened.Load(weak.Make(db))
	if !ok {
		return c
	}
	st := v.(*txState)
	st.mu.Lock()
	c.LongestTx, st.longest = st.longest, 0
	st.mu.Unlock()
	c.SlowTx = st.slow.Load()
	c.Statements = st.stmts.Load()
	c.WALBytes = 0
	if fi, err := os.Stat(st.path + "-wal"); err == nil {
		c.WALBytes = fi.Size()
	}
	return c
}

// LoadTotals contains cumulative measurements local to a database handle.
// Unlike CounterSnapshot, it has no interval maximum, file gauge or process
// counter. Reading these fields never consumes another sampler's measurement.
type LoadTotals struct {
	Statements int64
	Waits      int64
	WaitTime   time.Duration
	SlowTx     int64
}

// Add includes counts from another distinct handle exactly once.
func (t *LoadTotals) Add(other LoadTotals) {
	t.Statements += other.Statements
	t.Waits += other.Waits
	t.WaitTime += other.WaitTime
	t.SlowTx += other.SlowTx
}

// ReadLoadTotals reports the handle's cumulative work since sqlitex opened
// it. A handle opened by another driver cannot supply a complete reading.
func ReadLoadTotals(db *sql.DB) (LoadTotals, bool) {
	v, ok := opened.Load(weak.Make(db))
	if !ok {
		return LoadTotals{}, false
	}
	st := v.(*txState)
	stats := db.Stats()
	return LoadTotals{Statements: st.stmts.Load(), Waits: stats.WaitCount,
		WaitTime: stats.WaitDuration, SlowTx: st.slow.Load()}, true
}

// ProcessBusyRetries counts RetryBusy retries across all stores in this process.
func ProcessBusyRetries() int64 { return busyRetries.Load() }

// LogEvery logs, at each interval until ctx is done, what the database has
// been doing: at Warn when queries waited for the connection, a transaction
// was retried after SQLITE_BUSY, or a transaction was slow since the last
// interval; at Info when only the WAL is over WALWarnBytes; and nothing
// otherwise. The line carries numbers only, never SQL or an argument.
//
// A steady run of these lines means requests queue for the database: look
// for a slow query, a long transaction, or a rows cursor held open.
func LogEvery(ctx context.Context, db *sql.DB, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	w := counterLog{prev: Counters(db)}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx, db, log)
		}
	}
}

type counterLog struct{ prev CounterSnapshot }

func (w *counterLog) tick(ctx context.Context, db *sql.DB, log *slog.Logger) {
	cur := Counters(db)
	waits := cur.Waits - w.prev.Waits
	waitTime := cur.WaitTime - w.prev.WaitTime
	busy := cur.BusyRetries - w.prev.BusyRetries
	slow := cur.SlowTx - w.prev.SlowTx
	w.prev = cur
	level := slog.LevelWarn
	switch {
	case waits > 0 || busy > 0 || slow > 0:
	case cur.WALBytes >= WALWarnBytes:
		level = slog.LevelInfo
	default:
		return
	}
	log.Log(ctx, level, "sqlite counters",
		"waits", waits, "wait_ms", waitTime.Milliseconds(), "busy_retries", busy,
		"slow_tx", slow, "longest_tx_ms", cur.LongestTx.Milliseconds(), "wal_bytes", cur.WALBytes)
}

// timingDriver times every transaction on its connections.
type timingDriver struct {
	d  driver.Driver
	st *txState
}

func (d timingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.d.Open(name)
	if err != nil {
		return nil, err
	}
	return &timingConn{c: c, st: d.st}, nil
}

// timingConn forwards every method the driver's connection has, so that
// database/sql behaves as it does without the timer.
type timingConn struct {
	c  driver.Conn
	st *txState
}

func (c *timingConn) Prepare(query string) (driver.Stmt, error) {
	s, err := c.c.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &countedStmt{s: s, st: c.st, query: query}, nil
}

func (c *timingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	p, ok := c.c.(driver.ConnPrepareContext)
	if !ok {
		return c.Prepare(query)
	}
	s, err := p.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &countedStmt{s: s, st: c.st, query: query}, nil
}

func (c *timingConn) Close() error { return c.c.Close() }

func (c *timingConn) Begin() (driver.Tx, error) {
	start := time.Now()
	tx, err := c.c.Begin() //lint:ignore SA1019 forwarded as is
	if err != nil {
		return nil, err
	}
	return &timedTx{tx: tx, st: c.st, start: start}, nil
}

func (c *timingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	start := time.Now()
	var (
		tx  driver.Tx
		err error
	)
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		tx, err = b.BeginTx(ctx, opts)
	} else {
		tx, err = c.c.Begin() //lint:ignore SA1019 the driver has no BeginTx
	}
	if err != nil {
		return nil, err
	}
	return &timedTx{tx: tx, st: c.st, start: start}, nil
}

func (c *timingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if e, ok := c.c.(driver.ExecerContext); ok {
		r, err := e.ExecContext(ctx, query, args)
		if err != driver.ErrSkip {
			c.st.count(query)
			c.st.observer.record(query, args)
		}
		return r, err
	}
	return nil, driver.ErrSkip
}

func (c *timingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if q, ok := c.c.(driver.QueryerContext); ok {
		r, err := q.QueryContext(ctx, query, args)
		if err != driver.ErrSkip {
			c.st.count(query)
			c.st.observer.record(query, args)
		}
		return r, err
	}
	return nil, driver.ErrSkip
}

func (c *timingConn) CheckNamedValue(v *driver.NamedValue) error {
	if n, ok := c.c.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func (c *timingConn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *timingConn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *timingConn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type timedTx struct {
	tx    driver.Tx
	st    *txState
	start time.Time
	once  sync.Once
}

func (t *timedTx) end() { t.once.Do(func() { t.st.done(time.Since(t.start)) }) }

func (t *timedTx) Commit() error {
	err := t.tx.Commit()
	t.end()
	return err
}

func (t *timedTx) Rollback() error {
	err := t.tx.Rollback()
	t.end()
	return err
}

// countedStmt counts each run of a prepared statement.
type countedStmt struct {
	s     driver.Stmt
	st    *txState
	query string
}

func (s *countedStmt) Close() error  { return s.s.Close() }
func (s *countedStmt) NumInput() int { return s.s.NumInput() }

func (s *countedStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.st.count(s.query)
	s.st.observer.recordValues(s.query, args)
	return s.s.Exec(args) //lint:ignore SA1019 forwarded as is
}

func (s *countedStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.st.count(s.query)
	s.st.observer.recordValues(s.query, args)
	return s.s.Query(args) //lint:ignore SA1019 forwarded as is
}

func (s *countedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.st.count(s.query)
	s.st.observer.record(s.query, args)
	if e, ok := s.s.(driver.StmtExecContext); ok {
		return e.ExecContext(ctx, args)
	}
	v, err := plainValues(args)
	if err != nil {
		return nil, err
	}
	return s.s.Exec(v) //lint:ignore SA1019 the driver has no ExecContext
}

func (s *countedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.st.count(s.query)
	s.st.observer.record(s.query, args)
	if q, ok := s.s.(driver.StmtQueryContext); ok {
		return q.QueryContext(ctx, args)
	}
	v, err := plainValues(args)
	if err != nil {
		return nil, err
	}
	return s.s.Query(v) //lint:ignore SA1019 the driver has no QueryContext
}

func (s *countedStmt) CheckNamedValue(v *driver.NamedValue) error {
	if n, ok := s.s.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

func plainValues(args []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		if a.Name != "" {
			return nil, driver.ErrSkip
		}
		out[i] = a.Value
	}
	return out, nil
}
