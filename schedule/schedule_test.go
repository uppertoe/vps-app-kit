package schedule

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/wallclock"
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func TestDailyAcrossTheClockChanges(t *testing.T) {
	d, err := NewDaily("02:30", "Australia/Melbourne")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ after, want string }{
		// An ordinary day: 02:30 AEDT is 15:30 UTC the day before.
		{"2026-11-10T00:00:00Z", "2026-11-10T15:30:00Z"},
		// The clocks go forward at 02:00 on 4 October 2026, so 02:30 does not
		// exist. The occurrence is due at 03:30 AEDT (16:30 UTC on the 3rd).
		{"2026-10-03T00:00:00Z", "2026-10-03T16:30:00Z"},
		// The clocks go back at 03:00 on 4 April 2027, so 02:30 happens twice.
		// The occurrence is due at the first one, 02:30 AEDT (15:30 UTC on
		// the 3rd), and the next is the following day's 02:30 AEST (16:30 UTC
		// on the 4th).
		{"2027-04-02T20:00:00Z", "2027-04-03T15:30:00Z"},
		{"2027-04-03T15:30:00Z", "2027-04-04T16:30:00Z"},
	}
	for _, c := range cases {
		if got := d.Next(utc(c.after)); !got.Equal(utc(c.want)) {
			t.Errorf("Next(%s) = %s, want %s", c.after, got.Format(time.RFC3339), c.want)
		}
	}
}

// Every local calendar day has exactly one occurrence, whatever the clocks
// do, for a time inside each kind of change (skipped, repeated, ordinary).
func TestDailyHasOneOccurrenceEachLocalDay(t *testing.T) {
	loc, _ := wallclock.Zone("Australia/Melbourne")
	for _, clock := range []string{"00:00", "01:59", "02:00", "02:30", "03:00", "03:30", "23:59"} {
		d, _ := NewDaily(clock, "Australia/Melbourne")
		perDay := map[string]int{}
		var prev time.Time
		for tt := d.Next(utc("2026-01-01T00:00:00Z")); tt.Before(utc("2027-01-01T00:00:00Z")); tt = d.Next(tt) {
			if !tt.After(prev) {
				t.Fatalf("%s: %s does not follow %s", clock, tt, prev)
			}
			prev = tt
			perDay[tt.In(loc).Format(time.DateOnly)]++
		}
		for day, n := range perDay {
			if n != 1 {
				t.Errorf("%s: %s has %d occurrences", clock, day, n)
			}
		}
		if len(perDay) < 364 {
			t.Errorf("%s: only %d days have an occurrence", clock, len(perDay))
		}
	}
}

func TestEveryIsFixedToTheEpoch(t *testing.T) {
	e := Every{Interval: 15 * time.Minute}
	if got := e.Next(utc("2026-12-09T10:07:00Z")); !got.Equal(utc("2026-12-09T10:15:00Z")) {
		t.Error(got)
	}
	if got := e.Next(utc("2026-12-09T10:15:00Z")); !got.Equal(utc("2026-12-09T10:30:00Z")) {
		t.Error(got)
	}
}

type rig struct {
	t         *testing.T
	db        *sql.DB
	q         *jobs.Queue
	s         *Scheduler
	now       time.Time
	mu        sync.Mutex
	ran       []Run
	startOnce sync.Once
}

func newRig(t *testing.T, mutate func(*Spec)) *rig {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	q, err := jobs.New(ctx, db, jobs.Options{Poll: 10 * time.Millisecond, Backoff: func(int) time.Duration { return 10 * time.Millisecond }})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, db, q, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, db: db, q: q, s: s, now: utc("2026-12-01T00:00:00Z")}
	s.now = func() time.Time { return r.now }
	d, _ := NewDaily("02:30", "Australia/Melbourne")
	sp := Spec{Name: "digest", Rule: d, Handler: func(ctx context.Context, run Run) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.ran = append(r.ran, run)
		return nil
	}}
	if mutate != nil {
		mutate(&sp)
	}
	if err := s.Add(sp); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) plan() {
	r.t.Helper()
	if err := r.s.Plan(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// work lets the queue's workers, started with the rig, run what is due.
func (r *rig) work(d time.Duration) {
	r.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		r.t.Cleanup(cancel)
		go func() { _ = r.q.Run(ctx) }()
	})
	time.Sleep(d)
}

func (r *rig) count(where string, args ...any) int {
	var n int
	if err := r.db.QueryRow(`SELECT count(*) FROM sched_run WHERE `+where, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestFirstStartOwesNothing(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	if n := r.count(`1=1`); n != 0 {
		t.Fatalf("%d occurrences planned on the first start", n)
	}
}

func TestCoalesceRunsTheNewestMissedOccurrenceOnce(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.MaxCatchUp = 72 * time.Hour })
	r.plan()
	r.now = r.now.Add(64 * time.Hour) // the box was down for 2.5 days
	r.plan()
	if n := r.count(`status = 'queued'`); n != 1 {
		t.Fatalf("%d queued, want 1", n)
	}
	if n := r.count(`status = 'skipped' AND reason = 'coalesced'`); n != 2 {
		t.Fatalf("%d coalesced, want 2", n)
	}
	r.work(300 * time.Millisecond)
	if len(r.ran) != 1 {
		t.Fatalf("handler ran %d times, want 1", len(r.ran))
	}
	if n := r.count(`status = 'succeeded'`); n != 1 {
		t.Fatalf("%d succeeded", n)
	}
	// A planning pass later finds nothing owed.
	r.now = r.now.Add(time.Minute)
	r.plan()
	if n := r.count(`status = 'queued'`); n != 0 {
		t.Fatal("a second occurrence was queued")
	}
}

func TestStaleOccurrencesAreSkippedNotRun(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.MaxCatchUp = 12 * time.Hour })
	r.plan()
	r.now = r.now.Add(30 * time.Hour)
	r.plan()
	// The newest occurrence (02:30 Melbourne on 2 Dec) is 18 hours old.
	if n := r.count(`status = 'skipped' AND reason = 'stale'`); n != 1 {
		t.Fatalf("%d stale, want 1", n)
	}
	if n := r.count(`status = 'queued'`); n != 0 {
		t.Fatalf("%d queued, want 0", n)
	}
}

func TestAllRunsEveryMissedOccurrenceOldestFirst(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Missed, sp.Overlap, sp.MaxCatchUp = All, OverlapQueue, 96*time.Hour })
	r.plan()
	r.now = r.now.Add(64 * time.Hour)
	r.plan()
	r.work(500 * time.Millisecond)
	if len(r.ran) != 3 {
		t.Fatalf("ran %d, want 3", len(r.ran))
	}
	for i := 1; i < len(r.ran); i++ {
		if !r.ran[i].Due.After(r.ran[i-1].Due) {
			t.Error("not oldest first")
		}
	}
}

func TestSkipRunsOnlyOnTimeOccurrences(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Missed = Skip })
	r.plan()
	r.now = r.now.Add(64 * time.Hour)
	r.plan()
	if n := r.count(`status = 'skipped' AND reason = 'missed'`); n != 3 {
		t.Fatalf("%d missed, want 3", n)
	}
	// An occurrence planned within a minute of its due instant runs.
	r.now = utc("2026-12-04T15:30:30Z") // 02:30:30 AEDT on 5 Dec
	r.plan()
	if n := r.count(`status = 'queued'`); n != 1 {
		t.Fatalf("%d queued, want 1", n)
	}
}

func TestOverlapSkipRecordsTheNewOccurrence(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan() // one occurrence queued, never run
	r.now = r.now.Add(24 * time.Hour)
	r.plan()
	if n := r.count(`status = 'queued'`); n != 1 {
		t.Fatalf("%d queued, want 1", n)
	}
	if n := r.count(`status = 'skipped' AND reason = 'overlap'`); n != 1 {
		t.Fatalf("%d skipped for overlap, want 1", n)
	}
}

// A database restored from before an occurrence ran has the occurrence's
// row missing and the watermark behind. Planning again creates the row once;
// planning a third time creates nothing. The job's key is the one the first
// run used.
func TestRestoreFromOlderBackupRunsOnceWithTheSameKey(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(300 * time.Millisecond)
	if len(r.ran) != 1 {
		t.Fatalf("ran %d", len(r.ran))
	}
	first := r.ran[0]
	// "Restore": the watermark and the occurrence go back, the job row is
	// pruned as it would be from an older file.
	for _, q := range []string{`DELETE FROM sched_run`, `DELETE FROM kit_jobs`, `UPDATE sched_state SET watermark = '2026-12-01T00:00:00Z'`} {
		if _, err := r.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	r.plan()
	r.plan()
	r.work(300 * time.Millisecond)
	if len(r.ran) != 2 {
		t.Fatalf("ran %d times in all, want 2", len(r.ran))
	}
	if r.ran[1].Key != first.Key {
		t.Fatalf("the key changed across the restore: %s then %s", first.Key, r.ran[1].Key)
	}
}

func TestRetryThenFail(t *testing.T) {
	var n int
	r := newRig(t, func(sp *Spec) {
		sp.Attempts = 2
		sp.Handler = func(ctx context.Context, run Run) error { n++; return errors.New("the outside service refused") }
	})
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(600 * time.Millisecond)
	if n != 2 {
		t.Fatalf("handler ran %d times, want 2", n)
	}
	if c := r.count(`status = 'failed' AND attempts = 2 AND error LIKE '%refused%'`); c != 1 {
		t.Fatal("the failure is not recorded")
	}
}

// A stop in the middle of a run returns the job to the queue without using
// an attempt, and the next process runs it.
func TestStopInTheMiddleOfARunIsResumedByTheNextProcess(t *testing.T) {
	started := make(chan struct{}, 1)
	r := newRig(t, func(sp *Spec) {
		sp.Handler = func(ctx context.Context, run Run) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
	})
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.q.Run(ctx); close(done) }()
	<-started
	cancel()
	<-done
	if c := r.count(`status = 'queued' AND error = 'interrupted by a stop'`); c != 1 {
		t.Fatal("the interruption is not recorded as queued")
	}
	// The next process, with a handler that finishes.
	r2 := &rig{t: t, db: r.db, now: r.now}
	q2, _ := jobs.New(context.Background(), r.db, jobs.Options{Poll: 10 * time.Millisecond})
	s2, _ := New(context.Background(), r.db, q2, nil)
	s2.now = func() time.Time { return r2.now }
	d, _ := NewDaily("02:30", "Australia/Melbourne")
	var ran Run
	_ = s2.Add(Spec{Name: "digest", Rule: d, Handler: func(ctx context.Context, run Run) error { ran = run; return nil }})
	c2, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel2()
	_ = q2.Run(c2)
	if ran.Name == "" || ran.Attempt != 1 {
		t.Fatalf("the next process did not run it as a first attempt: %+v", ran)
	}
	if c := r.count(`status = 'succeeded'`); c != 1 {
		t.Fatal("the run did not finish")
	}
}

// A clock stepped backwards, or a time-zone database change, never makes an
// occurrence run twice: the watermark only moves forward.
func TestClockStepBackwardsDoesNotRepeatOccurrences(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(200 * time.Millisecond)
	r.now = r.now.Add(-30 * time.Hour)
	r.plan()
	r.now = r.now.Add(30 * time.Hour)
	r.plan()
	r.work(200 * time.Millisecond)
	if len(r.ran) != 1 {
		t.Fatalf("ran %d times, want 1", len(r.ran))
	}
}
