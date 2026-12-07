package sqlitex_test

// Contract tests for CounterSnapshot.Statements, written from the contract
// before the code: every statement the app runs counts once, whether run
// directly or through a prepared statement, inside a transaction or not;
// the transaction's own BEGIN, COMMIT and ROLLBACK, savepoints and pragmas
// do not; reading never resets it; and a database sqlitex did not open
// reports 0. It is a number, so it can carry no SQL.

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func statements(db *sql.DB) int64 { return sqlitex.Counters(db).Statements }

func TestStatementsIsANumber(t *testing.T) {
	f, ok := reflect.TypeOf(sqlitex.CounterSnapshot{}).FieldByName("Statements")
	if !ok || f.Type != reflect.TypeOf(int64(0)) {
		t.Fatalf("CounterSnapshot.Statements is %v, want int64", f.Type)
	}
}

func TestStatementsCounted(t *testing.T) {
	db, _ := openDB(t) // creates table t
	ctx := context.Background()

	step := func(name string, want int64, fn func()) {
		t.Helper()
		before := statements(db)
		fn()
		if got := statements(db) - before; got != want {
			t.Errorf("%s: Statements rose by %d, want %d", name, got, want)
		}
	}

	step("a direct Exec", 1, func() { db.Exec(`INSERT INTO t (body) VALUES (?)`, "a") })
	step("a direct Query, read to the end", 1, func() {
		rows, err := db.Query(`SELECT body FROM t`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
		}
		rows.Close()
	})
	step("a QueryRow", 1, func() {
		var n int
		db.QueryRow(`SELECT count(*) FROM t`).Scan(&n)
	})
	step("a prepared statement run three times", 3, func() {
		st, err := db.Prepare(`INSERT INTO t (body) VALUES (?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		for i := 0; i < 3; i++ {
			if _, err := st.Exec("p"); err != nil {
				t.Fatal(err)
			}
		}
	})
	step("a prepared query run twice", 2, func() {
		st, err := db.Prepare(`SELECT body FROM t WHERE id = ?`)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		for i := 1; i <= 2; i++ {
			var s string
			st.QueryRow(i).Scan(&s)
		}
	})
	step("two statements in a committed transaction", 2, func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx.Exec(`INSERT INTO t (body) VALUES ('x')`)
		var n int
		tx.QueryRow(`SELECT count(*) FROM t`).Scan(&n)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
	step("one statement in a rolled-back transaction", 1, func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx.Exec(`INSERT INTO t (body) VALUES ('y')`)
		tx.Rollback()
	})
	step("savepoints and their release", 1, func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx.Exec(`SAVEPOINT s1`)
		tx.Exec(`INSERT INTO t (body) VALUES ('z')`)
		tx.Exec(`ROLLBACK TO SAVEPOINT s1`)
		tx.Exec(`RELEASE SAVEPOINT s1`)
		tx.Exec(`savepoint s2`)
		tx.Exec(`release s2`)
		tx.Commit()
	})
	step("pragmas", 0, func() {
		db.Exec(`PRAGMA foreign_keys = ON`)
		var mode string
		db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
		db.Exec(`  pragma optimize`)
	})
	step("an empty transaction", 0, func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx.Commit()
	})

	a := statements(db)
	b := statements(db)
	if a != b || a == 0 {
		t.Errorf("Statements read %d then %d; reading must neither reset it nor be counted", a, b)
	}
	sqlitex.Counters(db)
	if c := statements(db); c != a {
		t.Errorf("Statements went from %d to %d after another Counters call", a, c)
	}
}

func TestStatementsWithTimedTransactions(t *testing.T) {
	// The transaction timer and the statement count work together.
	db, _ := openDB(t)
	before := sqlitex.Counters(db)
	holdTx(t, db, sqlitex.SlowTxThreshold+20e6, true) // one INSERT, held past the threshold
	after := sqlitex.Counters(db)
	if after.Statements-before.Statements != 1 {
		t.Errorf("Statements rose by %d for one INSERT in a slow transaction", after.Statements-before.Statements)
	}
	if after.SlowTx-before.SlowTx != 1 {
		t.Errorf("SlowTx rose by %d", after.SlowTx-before.SlowTx)
	}
}

func TestStatementsForADatabaseSqlitexDidNotOpen(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "plain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`CREATE TABLE x (y)`)
	db.Exec(`INSERT INTO x VALUES (1)`)
	if n := statements(db); n != 0 {
		t.Errorf("Statements %d for a database sqlitex did not open, want 0", n)
	}
}

// Two databases keep separate counts.
func TestStatementsPerDatabase(t *testing.T) {
	a, _ := openDB(t)
	b, _ := openDB(t)
	sa, sb := statements(a), statements(b)
	for i := 0; i < 4; i++ {
		a.Exec(`INSERT INTO t (body) VALUES ('a')`)
	}
	if got := statements(b) - sb; got != 0 {
		t.Errorf("statements on a counted %d on b", got)
	}
	if got := statements(a) - sa; got != 4 {
		t.Errorf("a counted %d, want 4", got)
	}
}
