package lease

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// The two-process test runs this test binary again as each holder. In that
// mode TestMain runs helper() instead of the tests.
func TestMain(m *testing.M) {
	if os.Getenv("LEASE_HELPER_DB") != "" {
		os.Exit(helper())
	}
	os.Exit(m.Run())
}

const helperTTL = 600 * time.Millisecond

// helper holds the lease "scheduler" and, while it does, writes a beat row
// every 10 ms in a transaction that checks the lease, until SIGTERM.
func helper() int {
	path, name := os.Getenv("LEASE_HELPER_DB"), os.Getenv("LEASE_HELPER_NAME")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	db, err := sqlitex.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	l, err := New(ctx, db, "scheduler", Options{TTL: helperTTL, Holder: name, Log: quiet()})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = l.Run(ctx, func(wctx context.Context) error {
		t := time.NewTicker(10 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return nil
			case <-t.C:
			}
			if err := beat(wctx, db, l); err != nil && wctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "beat:", err)
			}
		}
	})
	return 0
}

func beat(ctx context.Context, db *sql.DB, l *Lease) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := l.Check(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO beats(holder, at) VALUES (?, ?)`, l.Holder(), time.Now().UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

type beatRow struct {
	holder string
	at     int64
}

func beats(t *testing.T, db *sql.DB) []beatRow {
	t.Helper()
	rows, err := db.Query(`SELECT holder, at FROM beats ORDER BY at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []beatRow
	for rows.Next() {
		var b beatRow
		if err := rows.Scan(&b.holder, &b.at); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func spawn(t *testing.T, path, name string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "LEASE_HELPER_DB="+path, "LEASE_HELPER_NAME="+name)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

// waitFor polls until holder has written a beat, and returns when it first did.
func waitFor(t *testing.T, db *sql.DB, holder string, within time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		var first sql.NullInt64
		if err := db.QueryRow(`SELECT min(at) FROM beats WHERE holder = ?`, holder).Scan(&first); err != nil {
			t.Fatal(err)
		}
		if first.Valid {
			return first.Int64
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never held the lease", holder)
	return 0
}

// TestTwoProcessesOneDatabase runs real processes against one database
// file, as the old and new containers of a blue/green deploy do:
//
//  1. blue holds the lease; green starts and must not run the work;
//  2. blue is killed without warning; green takes over once the lease has
//     expired;
//  3. a third process starts; green is stopped cleanly and the third takes
//     over at once, without waiting for expiry.
//
// Throughout, the beats must show one holder at a time: each holder's
// beats form a single unbroken run.
func TestTwoProcessesOneDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := sqlitex.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE beats (holder TEXT NOT NULL, at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	blue := spawn(t, path, "blue")
	waitFor(t, db, "blue", 5*time.Second)
	green := spawn(t, path, "green")
	time.Sleep(3 * helperTTL) // both running: green must stay idle
	if n := count(t, db, "green"); n != 0 {
		t.Fatalf("green ran the work %d times while blue held the lease", n)
	}

	// 1. Kill blue without warning: its lease is left to expire.
	var lastBlue int64
	if err := blue.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = blue.Wait()
	if err := db.QueryRow(`SELECT max(at) FROM beats WHERE holder = 'blue'`).Scan(&lastBlue); err != nil {
		t.Fatal(err)
	}
	firstGreen := waitFor(t, db, "green", 10*helperTTL)
	gap := time.Duration(firstGreen - lastBlue)
	if gap < helperTTL/2 {
		t.Fatalf("green took over %v after blue's last beat, sooner than the lease could expire", gap)
	}
	t.Logf("takeover after a crash: %v (lifetime %v)", gap, helperTTL)

	// 2. A clean stop hands over without waiting for expiry.
	spawn(t, path, "third")
	time.Sleep(2 * helperTTL)
	if n := count(t, db, "third"); n != 0 {
		t.Fatalf("third ran the work %d times while green held the lease", n)
	}
	if err := green.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := green.Wait(); err != nil {
		t.Fatalf("green did not stop cleanly: %v", err)
	}
	var lastGreen int64
	if err := db.QueryRow(`SELECT max(at) FROM beats WHERE holder = 'green'`).Scan(&lastGreen); err != nil {
		t.Fatal(err)
	}
	firstThird := waitFor(t, db, "third", 5*helperTTL)
	handover := time.Duration(firstThird - lastGreen)
	t.Logf("takeover after a clean stop: %v", handover)
	if handover >= helperTTL {
		t.Errorf("a clean stop took %v to hand over, as long as an expiry", handover)
	}

	// The beats show one unbroken run per holder: never two at once.
	seen := map[string]bool{}
	prev := ""
	for _, b := range beats(t, db) {
		if b.holder != prev {
			if seen[b.holder] {
				t.Fatalf("%s's beats resumed after another holder's: two holders ran at once", b.holder)
			}
			seen[b.holder] = true
			prev = b.holder
		}
	}
	if len(seen) != 3 {
		t.Fatalf("holders seen: %v", seen)
	}
}

func count(t *testing.T, db *sql.DB, holder string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM beats WHERE holder = ?`, holder).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
