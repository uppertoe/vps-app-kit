package testkit_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

// Every statement counts once, prepared or not, inside a transaction or
// not; beginning and committing do not count.
func TestQueriesCountsEachStatement(t *testing.T) {
	q := new(testkit.Queries)
	db, err := sqlitex.OpenWith(filepath.Join(t.TempDir(), "q.db"), q.Wrap)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE n (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	start := q.Count()
	step := func(want int64, what string, f func() error) {
		t.Helper()
		before := q.Count()
		if err := f(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := q.Count() - before; got != want {
			t.Errorf("%s counted %d, want %d", what, got, want)
		}
	}
	step(1, "an insert", func() error {
		_, err := db.ExecContext(ctx, `INSERT INTO n(body) VALUES (?)`, "a")
		return err
	})
	step(1, "a query", func() error {
		var s string
		return db.QueryRowContext(ctx, `SELECT body FROM n WHERE id = ?`, 1).Scan(&s)
	})
	step(3, "a prepared statement run three times", func() error {
		st, err := db.PrepareContext(ctx, `INSERT INTO n(body) VALUES (?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for range 3 {
			if _, err := st.ExecContext(ctx, "b"); err != nil {
				return err
			}
		}
		return nil
	})
	step(2, "a transaction of two statements", func() error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO n(body) VALUES (?)`, "c"); err != nil {
			tx.Rollback()
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM n`).Scan(&n); err != nil {
			tx.Rollback()
			return err
		}
		return tx.Commit()
	})
	if q.Count()-start != 7 {
		t.Errorf("counted %d in all, want 7", q.Count()-start)
	}
	// The connection settings Open applies survive the wrapper.
	var fk int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d (%v); OpenWith must keep Open's settings", fk, err)
	}
}
