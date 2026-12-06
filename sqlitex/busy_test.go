package sqlitex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// openShortTimeout opens a second handle on path with a busy timeout of
// 50 ms, so that a test sees SQLITE_BUSY without waiting five seconds.
func openShortTimeout(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(50)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestIsBusy(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.db")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tx, err := a.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	b := openShortTimeout(t, path)
	_, err = b.BeginTx(ctx, nil)
	if !IsBusy(err) {
		t.Fatalf("a second process's BEGIN while the first holds the write lock: %v, want SQLITE_BUSY", err)
	}
	if !IsBusy(fmt.Errorf("booking: %w", err)) {
		t.Error("a wrapped SQLITE_BUSY is not recognised")
	}
	if IsBusy(errors.New("database is locked")) || IsBusy(nil) {
		t.Error("an error that is not SQLite's was taken for SQLITE_BUSY")
	}
}

func TestRetryBusy(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.db")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Exec(`CREATE TABLE n (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	b := openShortTimeout(t, path)

	// The first process holds the lock for 120 ms; the second gives up
	// after 50 ms, then retries and commits.
	tx, err := a.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(120*time.Millisecond, func() { tx.Rollback() })
	runs := 0
	err = RetryBusy(ctx, func() error {
		runs++
		tx, err := b.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`INSERT INTO n VALUES (1)`); err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil || runs < 2 {
		t.Fatalf("RetryBusy = %v after %d runs, want success after a retry", err, runs)
	}

	// Another error is returned at once.
	refused := errors.New("that time is taken")
	runs = 0
	if err := RetryBusy(ctx, func() error { runs++; return refused }); err != refused || runs != 1 {
		t.Errorf("RetryBusy = %v after %d runs, want the error after one", err, runs)
	}

	// A lock that is never released: four runs, then SQLITE_BUSY.
	hold, err := a.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	runs = 0
	err = RetryBusy(ctx, func() error {
		runs++
		tx, err := b.BeginTx(ctx, nil)
		if err == nil {
			tx.Rollback()
		}
		return err
	})
	if !IsBusy(err) || runs != retryAttempts {
		t.Errorf("RetryBusy = %v after %d runs, want SQLITE_BUSY after %d", err, runs, retryAttempts)
	}

	// A cancelled request stops waiting.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := RetryBusy(cctx, func() error { _, err := b.BeginTx(ctx, nil); return err }); !errors.Is(err, context.Canceled) {
		t.Errorf("RetryBusy after cancel = %v", err)
	}
}

// Two processes on one file, each checking inside an immediate transaction
// before it writes, never both write: the guarantee the booking recipe in
// the app template relies on.
func TestImmediateCheckThenWriteAcrossProcesses(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.db")
	var dbs []*sql.DB
	for i := 0; i < 2; i++ {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		dbs = append(dbs, db)
	}
	if _, err := dbs[0].Exec(`CREATE TABLE slot (taken_by INTEGER)`); err != nil {
		t.Fatal(err)
	}
	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, lost := 0, 0
	gate := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-gate
			err := RetryBusy(ctx, func() error {
				tx, err := dbs[i%2].BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer tx.Rollback()
				var taken int
				if err := tx.QueryRow(`SELECT count(*) FROM slot`).Scan(&taken); err != nil {
					return err
				}
				if taken > 0 {
					return errTaken
				}
				if _, err := tx.Exec(`INSERT INTO slot VALUES (?)`, i); err != nil {
					return err
				}
				return tx.Commit()
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, errTaken):
				lost++
			default:
				t.Errorf("request %d: %v", i, err)
			}
		}(i)
	}
	close(gate)
	wg.Wait()
	if won != 1 || lost != n-1 {
		t.Fatalf("%d wrote and %d were refused, want 1 and %d", won, lost, n-1)
	}
}

var errTaken = errors.New("taken")
