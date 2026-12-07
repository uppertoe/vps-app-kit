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

// The two-process tests run this test binary again as each container. In
// that mode TestMain runs queueHelper() instead of the tests.
func TestMain(m *testing.M) {
	if os.Getenv("JOBS_HELPER_DB") != "" {
		os.Exit(queueHelper())
	}
	os.Exit(m.Run())
}

const runsTable = `CREATE TABLE IF NOT EXISTS runs (
	job INTEGER NOT NULL, holder TEXT NOT NULL, event TEXT NOT NULL,
	attempt INTEGER NOT NULL, at INTEGER NOT NULL, lock_until INTEGER NOT NULL)`

// queueHelper runs a queue with three kinds until SIGTERM, with the lock
// that JOBS_HELPER_LOCK gives:
//
//	work  records that it ran, and returns
//	crash records that it started; the first attempt then waits for its
//	      context and records that it stopped, and a later attempt
//	      returns at once
//	hang  records that it started, waits for its context, and records that
//	      it stopped
//
// Every record carries the job's locked_until as the handler found it at
// the start, so a test can tell a run after a lapsed lock from a second
// claim while the lock was held.
func queueHelper() int {
	name := os.Getenv("JOBS_HELPER_NAME")
	lock, err := time.ParseDuration(os.Getenv("JOBS_HELPER_LOCK"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	db, err := sqlitex.Open(os.Getenv("JOBS_HELPER_DB"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	// start reads the lock the claim set, then records the start. A
	// background context, so that "stopped" is recorded after the job's
	// own context has ended.
	start := func(j Job) (lockUntil int64) {
		bg := context.Background()
		if err := db.QueryRowContext(bg, `SELECT coalesce(locked_until, 0) FROM kit_jobs WHERE id = ?`, j.ID).Scan(&lockUntil); err != nil {
			fmt.Fprintln(os.Stderr, "lock:", err)
		}
		record(db, name, j, "started", lockUntil)
		return lockUntil
	}
	q, err := New(ctx, db, Options{Lock: lock, Poll: 10 * time.Millisecond, Log: quiet(),
		Backoff: func(int) time.Duration { return 0 }})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	q.Handle("work", func(ctx context.Context, j Job) error {
		start(j)
		time.Sleep(2 * time.Millisecond)
		return nil
	})
	q.Handle("crash", func(ctx context.Context, j Job) error {
		l := start(j)
		if j.Attempt == 1 {
			<-ctx.Done()
			record(db, name, j, "stopped", l)
			return ctx.Err()
		}
		return nil
	})
	q.Handle("hang", func(ctx context.Context, j Job) error {
		l := start(j)
		<-ctx.Done()
		record(db, name, j, "stopped", l)
		return ctx.Err()
	})
	_ = q.Run(ctx)
	return 0
}

func record(db *sql.DB, holder string, j Job, event string, lockUntil int64) {
	if _, err := db.ExecContext(context.Background(), `INSERT INTO runs(job, holder, event, attempt, at, lock_until) VALUES (?, ?, ?, ?, ?, ?)`,
		j.ID, holder, event, j.Attempt, time.Now().UnixMilli(), lockUntil); err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
	}
}

func spawnQueue(t *testing.T, path, name string, lock time.Duration) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "JOBS_HELPER_DB="+path, "JOBS_HELPER_NAME="+name, "JOBS_HELPER_LOCK="+lock.String())
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Signal(syscall.SIGCONT)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

func sharedQueue(t *testing.T) (string, *sql.DB, *Queue) {
	t.Helper()
	path := dbPath(t)
	db := openDB(t, path)
	q := newQueue(t, db, Options{}) // creates kit_jobs; enqueues only
	if _, err := db.Exec(runsTable); err != nil {
		t.Fatal(err)
	}
	return path, db, q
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

type runStart struct {
	job       int64
	holder    string
	attempt   int
	at        int64
	lockUntil int64
}

func starts(t *testing.T, db *sql.DB, kind string) map[int64][]runStart {
	t.Helper()
	rows, err := db.Query(`SELECT r.job, r.holder, r.attempt, r.at, r.lock_until FROM runs r JOIN kit_jobs j ON j.id = r.job
		WHERE r.event = 'started' AND j.kind = ? ORDER BY r.job, r.at`, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64][]runStart{}
	for rows.Next() {
		var s runStart
		if err := rows.Scan(&s.job, &s.holder, &s.attempt, &s.at, &s.lockUntil); err != nil {
			t.Fatal(err)
		}
		out[s.job] = append(out[s.job], s)
	}
	return out
}

// checkRunsAgainOnlyAfterLapse fails unless every later run of a job
// began, as a fresh claim, after the lock of the run before it had
// lapsed. It returns how many runs followed a lapse.
func checkRunsAgainOnlyAfterLapse(t *testing.T, byJob map[int64][]runStart) (again int) {
	t.Helper()
	for id, ss := range byJob {
		for i := 1; i < len(ss); i++ {
			prev, next := ss[i-1], ss[i]
			if next.attempt <= prev.attempt {
				t.Errorf("job %d ran at attempt %d in %s and again at attempt %d in %s: a second claim of one attempt",
					id, prev.attempt, prev.holder, next.attempt, next.holder)
			}
			if next.at < prev.lockUntil {
				t.Errorf("job %d started in %s at %d while %s held its lock until %d: a second claim while the lock was held",
					id, next.holder, next.at, prev.holder, prev.lockUntil)
			}
			again++
		}
	}
	return again
}

// Two containers share one database during a deploy, and both run
// workers. With a lock long enough to outlast any stall, each job runs
// once. The check does not assume it: a job that runs again must have
// been claimed afresh after its earlier lock lapsed, which the records
// show, and only that is allowed.
func TestTwoProcessesShareOneQueue(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	const lock = 30 * time.Second
	ctx := context.Background()
	path, db, q := sharedQueue(t)
	const total = 200
	for i := range total {
		if _, _, err := q.Enqueue(ctx, "work", fmt.Appendf(nil, "%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	blue := spawnQueue(t, path, "blue", lock)
	green := spawnQueue(t, path, "green", lock)
	// Wait for every job to finish, checking the runs as they come, so a
	// second claim fails the test at once rather than by a timeout.
	deadline := time.Now().Add(60 * time.Second)
	for {
		var done bool
		if err := db.QueryRow(`SELECT count(*) = ? FROM kit_jobs WHERE kind = 'work' AND state = 'done'`, total).Scan(&done); err != nil {
			t.Fatal(err)
		}
		checkRunsAgainOnlyAfterLapse(t, starts(t, db, "work"))
		if t.Failed() {
			t.FailNow()
		}
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for every job to finish")
		}
		time.Sleep(20 * time.Millisecond)
	}

	byJob := starts(t, db, "work")
	if len(byJob) != total {
		t.Fatalf("%d of %d jobs ran", len(byJob), total)
	}
	if again := checkRunsAgainOnlyAfterLapse(t, byJob); again > 0 {
		t.Logf("%d runs followed a lapsed lock", again)
	}
	byHolder := map[string]int{}
	for _, ss := range byJob {
		for _, s := range ss {
			byHolder[s.holder]++
		}
	}
	t.Logf("jobs run by each process: %v", byHolder)

	for name, cmd := range map[string]*exec.Cmd{"blue": blue, "green": green} {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("%s did not stop cleanly: %v", name, err)
		}
	}
}

// When a job's lock lapses, the other process runs the job again. The
// holder may have died, or it may be alive but stalled, as a process is on
// a starved host; a stalled holder that resumes finds its lock gone and
// stops the job. A job whose row is deleted, as tenant expiry deletes it,
// stops in the other process at its next renewal.
func TestTwoProcessesTakeOverALapsedLock(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	const lock = 600 * time.Millisecond
	ctx := context.Background()
	path, db, q := sharedQueue(t)
	procs := map[string]*exec.Cmd{
		"blue":  spawnQueue(t, path, "blue", lock),
		"green": spawnQueue(t, path, "green", lock),
	}
	other := map[string]string{"blue": "green", "green": "blue"}
	holderOf := func(id int64) string {
		var h string
		if err := db.QueryRow(`SELECT holder FROM runs WHERE job = ? AND event = 'started' ORDER BY at LIMIT 1`, id).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}

	// 1. The holder is alive but stalled past its lock: the other process
	// runs the job, and the stalled holder stops it once it resumes.
	stalled, _, err := q.Enqueue(ctx, "crash", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the stalled job to start", 20*time.Second, `SELECT count(*) FROM runs WHERE job = ?`, stalled)
	first := holderOf(stalled)
	if err := procs[first].Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the other process to finish the stalled job", 30*time.Second,
		`SELECT count(*) FROM kit_jobs WHERE id = ? AND state = 'done'`, stalled)
	if err := procs[first].Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the resumed holder to stop the job", 30*time.Second,
		`SELECT count(*) FROM runs WHERE job = ? AND holder = ? AND event = 'stopped'`, stalled, first)
	ss := starts(t, db, "crash")[stalled]
	if len(ss) != 2 || ss[1].holder != other[first] {
		t.Fatalf("the stalled job's runs: %+v; want one in %s, then one in %s", ss, first, other[first])
	}
	checkRunsAgainOnlyAfterLapse(t, map[int64][]runStart{stalled: ss})
	var state string
	if err := db.QueryRow(`SELECT state FROM kit_jobs WHERE id = ?`, stalled).Scan(&state); err != nil || state != "done" {
		t.Fatalf("the stalled job is %q after its old holder resumed (%v); the old holder must not overwrite the outcome", state, err)
	}

	// 2. The holder dies: the other process runs the job once the lock
	// has lapsed.
	crashed, _, err := q.Enqueue(ctx, "crash", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the crash job to start", 20*time.Second, `SELECT count(*) FROM runs WHERE job = ?`, crashed)
	victim := holderOf(crashed)
	if err := procs[victim].Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = procs[victim].Wait()
	survivor := other[victim]
	waitRun(t, db, "the crash job to finish in the other process", 30*time.Second,
		`SELECT count(*) FROM kit_jobs WHERE id = ? AND state = 'done'`, crashed)
	ss = starts(t, db, "crash")[crashed]
	if len(ss) != 2 || ss[1].holder != survivor {
		t.Fatalf("the crash job's runs: %+v; want one in %s, then one in %s", ss, victim, survivor)
	}
	checkRunsAgainOnlyAfterLapse(t, map[int64][]runStart{crashed: ss})

	// 3. A job's row is deleted while the survivor runs it: the worker
	// stops at its next renewal.
	hang, _, err := q.Enqueue(ctx, "hang", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the hang job to start", 20*time.Second, `SELECT count(*) FROM runs WHERE job = ? AND event = 'started'`, hang)
	deleted := time.Now()
	if _, err := db.Exec(`DELETE FROM kit_jobs WHERE id = ?`, hang); err != nil {
		t.Fatal(err)
	}
	waitRun(t, db, "the hang job to stop", 30*time.Second, `SELECT count(*) FROM runs WHERE job = ? AND event = 'stopped'`, hang)
	t.Logf("a deleted job stopped %v after its row went", time.Since(deleted).Round(time.Millisecond))

	if err := procs[survivor].Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := procs[survivor].Wait(); err != nil {
		t.Fatalf("%s did not stop cleanly: %v", survivor, err)
	}
}
