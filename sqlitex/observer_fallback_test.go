//go:build kittest

package sqlitex

import (
	"context"
	"database/sql/driver"
	"path/filepath"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/querycapture"
)

// Force database/sql's normal prepare fallback for both direct operations.
type prepareFallbackDriver struct{ driver.Driver }

func (d prepareFallbackDriver) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return prepareFallbackConn{c}, nil
}

type prepareFallbackConn struct{ driver.Conn }

func (prepareFallbackConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, driver.ErrSkip
}
func (prepareFallbackConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, driver.ErrSkip
}

func TestObserverCountsActualFallbackAndRollback(t *testing.T) {
	state := new(txState)
	db, err := openWrapped(dsn(filepath.Join(t.TempDir(), "fallback.db")), func(d driver.Driver) driver.Driver { return timingDriver{d: prepareFallbackDriver{d}, st: state} })
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	register(db, state)
	if _, err = db.Exec("CREATE TABLE counts (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	session := querycapture.New(nil)
	binding := new(querycapture.Binding)
	binding.Active.Store(session)
	detach, err := BindTestQueries(db, binding, "")
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	session.Start()
	const insert = "INSERT INTO counts VALUES (?)"
	if _, err = db.Exec(insert, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(insert, 1); err == nil {
		t.Fatal("duplicate unexpectedly saved")
	}
	stmt, err := db.Prepare(insert)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	if _, err = stmt.Exec(2); err != nil {
		t.Fatal(err)
	}
	const count = "SELECT count(*) FROM counts"
	read, err := db.Prepare(count)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var n int
	if err = read.QueryRow().Scan(&n); err != nil || n != 2 {
		t.Fatalf("count %d: %v", n, err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(insert, 3); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(count).Scan(&n); err != nil || n != 2 {
		t.Fatalf("after rollback %d: %v", n, err)
	}
	if err = session.Freeze(); err != nil {
		t.Fatal(err)
	}
	session.Analyze = func(_ context.Context, _ querycapture.Reader, _ int, scope querycapture.Scope) error {
		if scope.Count != 6 || len(scope.Statements) != 2 {
			t.Fatalf("executions %d, distinct %d", scope.Count, len(scope.Statements))
		}
		return nil
	}
	if err = session.Check(t.Context(), db, "", 0); err != nil {
		t.Fatal(err)
	}
}
