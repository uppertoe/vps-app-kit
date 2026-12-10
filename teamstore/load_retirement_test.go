package teamstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Keep a genuine SQLite rollback in progress after database/sql has marked
// the transaction done and returned cancellation to Store.Tx.
type rollbackDriver struct {
	driver.Driver
	started chan struct{}
	release chan struct{}
}

func (d rollbackDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return rollbackConn{Conn: conn, gate: d}, nil
}

type rollbackConn struct {
	driver.Conn
	gate rollbackDriver
}

func (c rollbackConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return rollbackTx{Tx: tx, gate: c.gate}, nil
}

type rollbackTx struct {
	driver.Tx
	gate rollbackDriver
}

func (tx rollbackTx) Rollback() error {
	close(tx.gate.started)
	<-tx.gate.release
	return tx.Tx.Rollback()
}

func TestLoadTotalsCatchUpAfterCanceledRollback(t *testing.T) {
	s := newStore(t, nil)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	db, err := sqlitex.OpenWith(filepath.Join(t.TempDir(), "fixture.db"), func(d driver.Driver) driver.Driver {
		return rollbackDriver{Driver: guardDriver{d}, started: started, release: release}
	})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.handles["tenant-a"] = &handle{team: "tenant-a", db: db, last: time.Now()}
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(as("tenant-a"))
	defer cancel()
	err = s.Tx(ctx, func(*sql.Tx) error {
		cancel()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("SQLite rollback did not start")
		}
		return context.Canceled
	})
	if err != context.Canceled || db.Stats().InUse != 1 {
		t.Fatalf("expected a released lease and live rollback: %v", err)
	}
	s.closeIdleBefore(time.Now().Add(time.Hour))
	if s.Open() != 0 {
		t.Fatal("sampling delayed idle retirement")
	}
	if _, ok := s.LoadTotals(); ok {
		t.Fatal("reported a complete final count during rollback")
	}
	time.Sleep(sqlitex.SlowTxThreshold + 5*time.Millisecond)
	unblock()
	deadline := time.Now().Add(5 * time.Second)
	for db.Stats().InUse != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	want, tracked := sqlitex.ReadLoadTotals(db)
	got, ok := s.LoadTotals()
	if !tracked || !ok || want.SlowTx != 1 || got != want {
		t.Fatalf("settled counts available=%t, got %+v, want %+v", ok, got, want)
	}
	if repeat, ok := s.LoadTotals(); !ok || repeat != got {
		t.Fatalf("retirement counted twice: %+v => %+v", got, repeat)
	}
}

func TestLoadTotalsBoundUnfinishedRetirements(t *testing.T) {
	s := newStore(t, func(o *Options) { o.OpenMax = 1 })
	for _, name := range []string{"first.db", "second.db"} {
		db, err := sqlitex.Open(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		// An unsuccessful opening follows the same accounting path. A
		// borrowed connection keeps each final reading outstanding.
		s.closeUnpublished(db)
	}
	s.mu.Lock()
	incomplete, retained := s.loadIncomplete, len(s.finishing)
	s.mu.Unlock()
	if !incomplete || retained != 0 {
		t.Fatalf("overflow kept %d handles, incomplete=%t", retained, incomplete)
	}
	if _, ok := s.LoadTotals(); ok {
		t.Fatal("bounded overflow reported complete totals")
	}
}
