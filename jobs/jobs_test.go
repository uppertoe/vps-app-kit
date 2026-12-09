package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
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

func newQueue(t *testing.T, db *sql.DB, o Options) *Queue {
	t.Helper()
	if o.Log == nil {
		o.Log = quiet()
	}
	if o.Poll == 0 {
		o.Poll = 10 * time.Millisecond
	}
	if o.Backoff == nil {
		o.Backoff = func(int) time.Duration { return 0 }
	}
	q, err := New(context.Background(), db, o)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// start runs q until the test ends, and returns a function that stops it
// and waits.
func start(t *testing.T, q *Queue) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = q.Run(ctx); close(done) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("the queue did not stop")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type row struct {
	state    string
	attempts int
	lastErr  sql.NullString
}

func jobRow(t *testing.T, db *sql.DB, id int64) row {
	t.Helper()
	var r row
	if err := db.QueryRow(`SELECT state, attempts, last_error FROM kit_jobs WHERE id = ?`, id).
		Scan(&r.state, &r.attempts, &r.lastErr); err != nil {
		t.Fatal(err)
	}
	return r
}

func dbPath(t *testing.T) string { return filepath.Join(t.TempDir(), "app.db") }

func TestAJobRunsOnceAndIsDone(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	var got atomic.Value
	q.Handle("welcome", func(_ context.Context, j Job) error { got.Store(j); return nil })
	start(t, q)
	id, created, err := q.Enqueue(context.Background(), "welcome", []byte(`{"id":7}`))
	if err != nil || !created {
		t.Fatal(created, err)
	}
	eventually(t, "the job to finish", func() bool { return jobRow(t, db, id).state == "done" })
	j := got.Load().(Job)
	if j.ID != id || j.Kind != "welcome" || string(j.Payload) != `{"id":7}` || j.Attempt != 1 {
		t.Fatalf("handler saw %+v", j)
	}
}

func TestAKeyCreatesOneJob(t *testing.T) {
	ctx := context.Background()
	q := newQueue(t, openDB(t, dbPath(t)), Options{})
	a, created, err := q.Enqueue(ctx, "invoice", nil, Key("invoice:42"))
	if err != nil || !created {
		t.Fatal(err)
	}
	b, created, err := q.Enqueue(ctx, "invoice", nil, Key("invoice:42"))
	if err != nil || created || b != a {
		t.Fatalf("second enqueue: id %d (first %d), created %v, %v", b, a, created, err)
	}
	c, created, _ := q.Enqueue(ctx, "invoice", nil)
	d, created2, _ := q.Enqueue(ctx, "invoice", nil)
	if !created || !created2 || c == d {
		t.Fatal("jobs without a key were merged")
	}
}

func TestEnqueueTxFollowsTheTransaction(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.EnqueueTx(ctx, tx, "welcome", nil); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	counts, err := q.Counts(ctx)
	if err != nil || counts["queued"] != 0 {
		t.Fatalf("a rolled-back enqueue left %v (%v)", counts, err)
	}
}

func TestAFailingJobIsRetriedThenSucceeds(t *testing.T) {
	db := openDB(t, dbPath(t))
	var delays []int
	var mu sync.Mutex
	q := newQueue(t, db, Options{Backoff: func(n int) time.Duration {
		mu.Lock()
		delays = append(delays, n)
		mu.Unlock()
		return 20 * time.Millisecond
	}})
	var runs atomic.Int32
	q.Handle("flaky", func(context.Context, Job) error {
		if runs.Add(1) < 3 {
			return errors.New("upstream timed out")
		}
		return nil
	})
	start(t, q)
	id, _, _ := q.Enqueue(context.Background(), "flaky", nil)
	eventually(t, "the job to succeed", func() bool { return jobRow(t, db, id).state == "done" })
	r := jobRow(t, db, id)
	if r.attempts != 3 || r.lastErr.Valid {
		t.Fatalf("after success: %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delays) != 2 || delays[0] != 1 || delays[1] != 2 {
		t.Fatalf("backoff asked for attempts %v, want [1 2]", delays)
	}
}

func TestAJobFailsWhenItsAttemptsAreUsedUp(t *testing.T) {
	db := openDB(t, dbPath(t))
	var logs bytes.Buffer
	var lmu sync.Mutex
	q := newQueue(t, db, Options{MaxAttempts: 2, Log: slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		lmu.Lock()
		defer lmu.Unlock()
		return logs.Write(p)
	}), nil))})
	q.Handle("doomed", func(context.Context, Job) error { return errors.New("always") })
	q.Handle("panics", func(context.Context, Job) error { panic("boom") })
	start(t, q)
	ctx := context.Background()
	a, _, _ := q.Enqueue(ctx, "doomed", []byte("payload-must-not-be-logged"))
	b, _, _ := q.Enqueue(ctx, "panics", nil, MaxAttempts(1))
	eventually(t, "both jobs to fail", func() bool {
		return jobRow(t, db, a).state == "failed" && jobRow(t, db, b).state == "failed"
	})
	if r := jobRow(t, db, a); r.attempts != 2 || r.lastErr.String != "always" {
		t.Fatalf("doomed: %+v", r)
	}
	if r := jobRow(t, db, b); !strings.Contains(r.lastErr.String, "panicked") {
		t.Fatalf("panics: %+v", r)
	}
	lmu.Lock()
	defer lmu.Unlock()
	if strings.Contains(logs.String(), "payload-must-not-be-logged") {
		t.Fatal("a payload reached the log")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestAJobLeftRunningByACrashRunsAgain(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	// Two jobs a crashed process was running: its locks have lapsed.
	past := time.Now().Add(-time.Minute).UnixMilli()
	insert := func(attempts, max int) int64 {
		res, err := db.ExecContext(ctx, `INSERT INTO kit_jobs
			(kind, payload, state, attempts, max_attempts, run_at, locked_by, locked_until, created_at, updated_at)
			VALUES ('report', x'', 'running', ?, ?, ?, 'dead/0', ?, ?, ?)`, attempts, max, past, past, past, past)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	again := insert(1, 3)
	final := insert(3, 3)
	var runs atomic.Int32
	q.Handle("report", func(context.Context, Job) error { runs.Add(1); return nil })
	start(t, q)
	eventually(t, "recovery", func() bool {
		return jobRow(t, db, again).state == "done" && jobRow(t, db, final).state == "failed"
	})
	if runs.Load() != 1 {
		t.Fatalf("handler ran %d times, want 1 (the final attempt's job must not run again)", runs.Load())
	}
	if r := jobRow(t, db, again); r.attempts != 2 {
		t.Fatalf("recovered job: %+v", r)
	}
}

func TestALiveJobsLockIsRenewedAndNotTakenOver(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	// Two queues on two connections, as two containers would have.
	//
	// The lock is long enough that a runner starved of CPU for a while still
	// renews in time: the worker renews at a third of the lock, so a lock
	// lapses only if the renewal is held up for two thirds of it. That can
	// happen to any lease, which is why the README tells every handler to be
	// safe to run twice; in production the lock is a minute, so the renewal
	// would need to be held up for forty seconds. A lock of 90 ms made this
	// test fail under load with two suites running side by side.
	a := newQueue(t, db, Options{Lock: 600 * time.Millisecond})
	b := newQueue(t, openDB(t, path), Options{Lock: 600 * time.Millisecond})
	var runs atomic.Int32
	slow := func(ctx context.Context, _ Job) error {
		runs.Add(1)
		select {
		case <-time.After(2500 * time.Millisecond): // over four lock periods
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	a.Handle("slow", slow)
	b.Handle("slow", slow)
	id, _, _ := a.Enqueue(context.Background(), "slow", nil)
	start(t, a)
	start(t, b)
	eventually(t, "the job to finish", func() bool { return jobRow(t, db, id).state == "done" })
	if runs.Load() != 1 {
		t.Fatalf("the job ran %d times", runs.Load())
	}
}

func TestShutdownReturnsAJobWithoutUsingAnAttempt(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{MaxAttempts: 1})
	entered := make(chan struct{})
	q.Handle("long", func(ctx context.Context, _ Job) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	stop := start(t, q)
	id, _, _ := q.Enqueue(context.Background(), "long", nil)
	<-entered
	stop()
	r := jobRow(t, db, id)
	if r.state != "queued" || r.attempts != 0 {
		t.Fatalf("after shutdown: %+v, want queued with no attempt used", r)
	}
}

func TestWorkersAreBounded(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{Workers: 2})
	var now, most atomic.Int32
	q.Handle("work", func(context.Context, Job) error {
		n := now.Add(1)
		defer now.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		return nil
	})
	for range 10 {
		if _, _, err := q.Enqueue(context.Background(), "work", nil); err != nil {
			t.Fatal(err)
		}
	}
	start(t, q)
	eventually(t, "all jobs", func() bool {
		c, _ := q.Counts(context.Background())
		return c["done"] == 10
	})
	if most.Load() != 2 {
		t.Fatalf("%d jobs ran at once, want 2", most.Load())
	}
}

func TestAKindThisReleaseDoesNotKnowWaits(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	q.Handle("known", func(context.Context, Job) error { return nil })
	start(t, q)
	ctx := context.Background()
	newer, _, _ := q.Enqueue(ctx, "from-a-newer-release", nil)
	known, _, _ := q.Enqueue(ctx, "known", nil)
	eventually(t, "the known job", func() bool { return jobRow(t, db, known).state == "done" })
	if r := jobRow(t, db, newer); r.state != "queued" || r.attempts != 0 {
		t.Fatalf("unknown kind: %+v", r)
	}
}

func TestEnqueueRefusesBadJobs(t *testing.T) {
	ctx := context.Background()
	q := newQueue(t, openDB(t, dbPath(t)), Options{})
	for name, f := range map[string]func() error{
		"kind":     func() error { _, _, err := q.Enqueue(ctx, "Bad Kind", nil); return err },
		"payload":  func() error { _, _, err := q.Enqueue(ctx, "ok", make([]byte, MaxPayload+1)); return err },
		"key":      func() error { _, _, err := q.Enqueue(ctx, "ok", nil, Key("a\nb")); return err },
		"attempts": func() error { _, _, err := q.Enqueue(ctx, "ok", nil, MaxAttempts(0)); return err },
	} {
		if err := f(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestFinishedJobsArePruned(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{Keep: time.Hour})
	id, _, _ := q.Enqueue(ctx, "old", nil, Key("k"))
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	if _, err := db.Exec(`UPDATE kit_jobs SET state = 'done', updated_at = ? WHERE id = ?`, old, id); err != nil {
		t.Fatal(err)
	}
	q.prune(ctx)
	if _, created, _ := q.Enqueue(ctx, "old", nil, Key("k")); !created {
		t.Fatal("the key was still held after its job was pruned")
	}
}

func TestDefaultBackoffGrowsAndIsCapped(t *testing.T) {
	for n, want := range map[int]time.Duration{1: 10 * time.Second, 2: 20 * time.Second, 4: 80 * time.Second, 20: time.Hour} {
		for range 50 {
			got := DefaultBackoff(n)
			if got < want-want/5 || got > want+want/5 {
				t.Fatalf("DefaultBackoff(%d) = %v, want %v give or take a fifth", n, got, want)
			}
		}
	}
}
