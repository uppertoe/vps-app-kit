package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// The two-process test runs this test binary again as each container. In
// that mode TestMain runs queueHelper() instead of the tests.
func TestMain(m *testing.M) {
	if os.Getenv("JOBS_HELPER_DB") != "" {
		os.Exit(queueHelper())
	}
	os.Exit(m.Run())
}

const helperLock = 600 * time.Millisecond

const runsTable = `CREATE TABLE IF NOT EXISTS runs (
	job INTEGER NOT NULL, holder TEXT NOT NULL, event TEXT NOT NULL, at INTEGER NOT NULL)`

// queueHelper runs a queue with three kinds until SIGTERM:
//
//	work  records that it ran, and returns
//	crash records that it started; the first attempt then waits for its
//	      context, and a later attempt returns at once
//	hang  records that it started, waits for its context, and records that
//	      it stopped
func queueHelper() int {
	name := os.Getenv("JOBS_HELPER_NAME")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	db, err := sqlitex.Open(os.Getenv("JOBS_HELPER_DB"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	record := func(j Job, event string) {
		// A background context, so that "stopped" is recorded after the
		// job's own context has ended.
		if _, err := db.ExecContext(context.Background(), `INSERT INTO runs(job, holder, event, at) VALUES (?, ?, ?, ?)`,
			j.ID, name, event, time.Now().UnixNano()); err != nil {
			fmt.Fprintln(os.Stderr, "record:", err)
		}
	}
	q, err := New(ctx, db, Options{Lock: helperLock, Poll: 10 * time.Millisecond, Log: quiet(),
		Backoff: func(int) time.Duration { return 0 }})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	q.Handle("work", func(ctx context.Context, j Job) error {
		record(j, "ran")
		time.Sleep(2 * time.Millisecond)
		return nil
	})
	q.Handle("crash", func(ctx context.Context, j Job) error {
		record(j, "started")
		if j.Attempt == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	q.Handle("hang", func(ctx context.Context, j Job) error {
		record(j, "started")
		<-ctx.Done()
		record(j, "stopped")
		return ctx.Err()
	})
	_ = q.Run(ctx)
	return 0
}

func spawnQueue(t *testing.T, path, name string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "JOBS_HELPER_DB="+path, "JOBS_HELPER_NAME="+name)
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

func waitRun(t *testing.T, db *sql.DB, what string, within time.Duration, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var n int
		if err := db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two containers share one database during a deploy, and both run
// workers. The queue must still run each job once; a job whose process
// dies must run again in the other; and a job whose row is deleted, as
// tenant expiry deletes it, must stop in the other process at its next
// lock renewal.
func TestTwoProcessesShareOneQueue(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	ctx := context.Background()
	path := dbPath(t)
	db := openDB(t, path)
	q := newQueue(t, db, Options{}) // creates kit_jobs; enqueues only
	if _, err := db.Exec(runsTable); err != nil {
		t.Fatal(err)
	}
	const total = 200
	for i := range total {
		if _, _, err := q.Enqueue(ctx, "work", fmt.Appendf(nil, "%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	blue := spawnQueue(t, path, "blue")
	green := spawnQueue(t, path, "green")

	// 1. Every job runs exactly once, between the two.
	waitRun(t, db, "every job to finish", 20*time.Second,
		`SELECT count(*) = ? FROM kit_jobs WHERE kind = 'work' AND state = 'done'`, total)
	var runs, twice int
	if err := db.QueryRow(`SELECT count(*) FROM runs WHERE event = 'ran'`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM (SELECT job FROM runs WHERE event = 'ran' GROUP BY job HAVING count(*) > 1)`).Scan(&twice); err != nil {
		t.Fatal(err)
	}
	if runs != total || twice != 0 {
		t.Fatalf("%d runs for %d jobs, %d jobs run more than once", runs, total, twice)
	}
	byHolder := map[string]int{}
	rows, err := db.Query(`SELECT holder, count(*) FROM runs GROUP BY holder`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		var n int
		if err := rows.Scan(&h, &n); err != nil {
			t.Fatal(err)
		}
		byHolder[h] = n
	}
	rows.Close()
	t.Logf("jobs run by each process: %v", byHolder)

	// 2. The process running a job dies; the other runs it again once the
	// lock has lapsed.
	crash, _, err := q.Enqueue(ctx, "crash", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the crash job to start", 5*time.Second, `SELECT count(*) FROM runs WHERE job = ?`, crash)
	var first string
	var startedAt int64
	if err := db.QueryRow(`SELECT holder, at FROM runs WHERE job = ?`, crash).Scan(&first, &startedAt); err != nil {
		t.Fatal(err)
	}
	victim, survivor, survivorName := blue, green, "green"
	if first == "green" {
		victim, survivor, survivorName = green, blue, "blue"
	}
	if err := victim.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = victim.Wait()
	waitRun(t, db, "the crash job to finish in the other process", 10*helperLock,
		`SELECT count(*) FROM kit_jobs WHERE id = ? AND state = 'done'`, crash)
	var again string
	var againAt int64
	if err := db.QueryRow(`SELECT holder, at FROM runs WHERE job = ? ORDER BY at DESC LIMIT 1`, crash).Scan(&again, &againAt); err != nil {
		t.Fatal(err)
	}
	if again != survivorName {
		t.Fatalf("the crash job ran again in %s, want %s", again, survivorName)
	}
	if gap := time.Duration(againAt - startedAt); gap < helperLock/2 {
		t.Fatalf("the job ran again %v after it started, sooner than its lock could lapse", gap)
	}

	// 3. A job's row is deleted while the other process runs it: the
	// worker stops at its next renewal.
	hang, _, err := q.Enqueue(ctx, "hang", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the hang job to start", 5*time.Second, `SELECT count(*) FROM runs WHERE job = ? AND event = 'started'`, hang)
	deleted := time.Now()
	if _, err := db.Exec(`DELETE FROM kit_jobs WHERE id = ?`, hang); err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the hang job to stop", 2*helperLock, `SELECT count(*) FROM runs WHERE job = ? AND event = 'stopped'`, hang)
	t.Logf("a deleted job stopped %v after its row went", time.Since(deleted).Round(time.Millisecond))

	if err := survivor.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := survivor.Wait(); err != nil {
		t.Fatalf("%s did not stop cleanly: %v", survivorName, err)
	}
}
