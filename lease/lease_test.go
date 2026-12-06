package lease

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// clock is a settable time for the single-process tests.
type clock struct{ t atomic.Int64 }

func (c *clock) now() time.Time          { return time.UnixMilli(c.t.Load()) }
func (c *clock) advance(d time.Duration) { c.t.Add(d.Milliseconds()) }

func pair(t *testing.T) (a, b *Lease, c *clock) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.db")
	c = &clock{}
	c.t.Store(1_000_000)
	var err error
	if a, err = New(ctx, openDB(t, path), "nightly", Options{TTL: 30 * time.Second, Holder: "blue", Log: quiet()}); err != nil {
		t.Fatal(err)
	}
	if b, err = New(ctx, openDB(t, path), "nightly", Options{TTL: 30 * time.Second, Holder: "green", Log: quiet()}); err != nil {
		t.Fatal(err)
	}
	a.now, b.now = c.now, c.now
	return a, b, c
}

func try(t *testing.T, l *Lease) bool {
	t.Helper()
	ok, err := l.TryAcquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestOnlyOneHolderAtATime(t *testing.T) {
	ctx := context.Background()
	a, b, c := pair(t)
	if !try(t, a) {
		t.Fatal("blue could not take a free lease")
	}
	if try(t, b) {
		t.Fatal("green took a lease blue holds")
	}
	c.advance(20 * time.Second)
	if !try(t, a) {
		t.Fatal("blue could not renew")
	}
	c.advance(20 * time.Second) // 40 s after taking it, 20 s after renewing
	if try(t, b) {
		t.Fatal("green took a renewed lease")
	}
	if a.Check(ctx, a.db) != nil || !errors.Is(b.Check(ctx, b.db), ErrNotHeld) {
		t.Fatal("Check disagrees with the holder")
	}
	c.advance(10 * time.Second) // blue's renewal has now expired
	if !errors.Is(a.Check(ctx, a.db), ErrNotHeld) {
		t.Fatal("Check passed on an expired lease")
	}
	if !try(t, b) {
		t.Fatal("green could not take an expired lease")
	}
	if try(t, a) {
		t.Fatal("blue renewed a lease green had taken over")
	}
}

func TestReleaseHandsOverAtOnce(t *testing.T) {
	ctx := context.Background()
	a, b, _ := pair(t)
	try(t, a)
	if err := b.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if try(t, b) {
		t.Fatal("a release by a non-holder freed the lease")
	}
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if !try(t, b) {
		t.Fatal("green could not take a released lease")
	}
}

func TestCheckInsideTheWritingTransaction(t *testing.T) {
	ctx := context.Background()
	a, b, _ := pair(t)
	try(t, a)
	for _, l := range []*Lease{a, b} {
		tx, err := l.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = l.Check(ctx, tx)
		tx.Rollback()
		if (l == a) != (err == nil) {
			t.Fatalf("%s: Check in a transaction = %v", l.holder, err)
		}
	}
}

func TestNamesAndLifetimesAreChecked(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, filepath.Join(t.TempDir(), "app.db"))
	for _, name := range []string{"", "Upper", "has space", "x;drop", string(make([]byte, 65))} {
		if _, err := New(ctx, db, name, Options{}); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	if _, err := New(ctx, db, "ok", Options{TTL: time.Millisecond}); err == nil {
		t.Error("a 1 ms lifetime was accepted")
	}
}

func TestRunStopsTheWorkWhenTheLeaseIsLost(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "app.db")
	a, err := New(ctx, openDB(t, path), "jobs", Options{TTL: 90 * time.Millisecond, Holder: "blue", Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	thief := openDB(t, path)
	stopped := make(chan struct{})
	go a.Run(ctx, func(wctx context.Context) error {
		// Another process seizes the row, as if this one had stalled.
		_, err := thief.Exec(`UPDATE kit_leases SET holder = 'green', expires_at = ? WHERE name = 'jobs'`,
			time.Now().Add(time.Hour).UnixMilli())
		if err != nil {
			t.Error(err)
		}
		<-wctx.Done()
		close(stopped)
		return nil
	})
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the work was not stopped after the lease was lost")
	}
}
