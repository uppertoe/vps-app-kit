package schedule

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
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

func (r *rig) sum(where string, args ...any) int {
	var n int
	if err := r.db.QueryRow(`SELECT coalesce(sum(occurrences), 0) FROM sched_run WHERE `+where, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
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
	if n := r.sum(`status = 'skipped' AND reason = 'coalesced'`); n != 2 || r.count(`reason = 'coalesced'`) != 1 {
		t.Fatalf("%d coalesced in %d rows, want 2 in 1", n, r.count(`reason = 'coalesced'`))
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
	if n := r.sum(`status = 'skipped' AND reason = 'missed'`); n != 3 {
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

// A clock stepped back by less than an hour, or a time-zone database change,
// never makes an occurrence run twice: the occurrence's row refuses a second.
func TestSmallClockStepBackwardsDoesNotRepeatOccurrences(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(200 * time.Millisecond)
	r.now = r.now.Add(-30 * time.Minute)
	r.plan()
	r.now = r.now.Add(30 * time.Minute)
	r.plan()
	r.work(200 * time.Millisecond)
	if len(r.ran) != 1 {
		t.Fatalf("ran %d times, want 1", len(r.ran))
	}
}

// A step back of more than an hour cannot be told from a clock that jumped
// forward and was corrected, so the planner puts the watermark back. An
// occurrence that already ran keeps its row, and is never run again.
func TestLargeClockStepBackwardsRunsNothingTwice(t *testing.T) {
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

// A permanent failure ends the job without another call to the handler, so
// the occurrence must not stay retrying and make every later one an overlap.
func TestPermanentFailureDoesNotStopTheSchedule(t *testing.T) {
	r := newRig(t, func(sp *Spec) {
		sp.Handler = func(ctx context.Context, run Run) error {
			return jobs.Permanent(errors.New("the request can never succeed"))
		}
	})
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(300 * time.Millisecond)
	if r.count(`status = 'retrying'`) != 1 {
		t.Fatal("the handler's record of a permanent failure should still read retrying")
	}
	r.now = r.now.Add(24 * time.Hour)
	r.plan()
	if n := r.count(`status = 'failed' AND error LIKE '%never succeed%'`); n != 1 {
		t.Fatalf("%d failed, want the first occurrence reconciled to failed", n)
	}
	if n := r.count(`1=1`); n != 2 {
		t.Fatalf("%d occurrences: the later one was skipped for an overlap that no longer exists", n)
	}
	if n := r.count(`reason = 'overlap'`); n != 0 {
		t.Fatalf("%d skipped for overlap", n)
	}
}

// A worker killed during the final attempt leaves the occurrence running
// while the queue marks the job failed on the next claim.
func TestKilledDuringTheFinalAttemptDoesNotStopTheSchedule(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	for _, q := range []string{
		`UPDATE sched_run SET status = 'running', attempts = 3`,
		`UPDATE kit_jobs SET state = 'failed', last_error = 'the worker stopped during the final attempt'`,
	} {
		if _, err := r.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	r.now = r.now.Add(24 * time.Hour)
	r.plan()
	if n := r.count(`status = 'failed' AND error LIKE '%final attempt%'`); n != 1 {
		t.Fatalf("%d failed, want 1", n)
	}
	if r.count(`1=1`) != 2 || r.count(`reason = 'overlap'`) != 0 {
		t.Fatal("the next occurrence did not queue")
	}
}

// A job whose row is gone, or that is done while its occurrence is not,
// does not hold the schedule either.
func TestAnOccurrenceWhoseJobIsGoneOrDoneIsReconciled(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	if _, err := r.db.Exec(`UPDATE kit_jobs SET state = 'done'`); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(24 * time.Hour)
	r.plan()
	if r.count(`status = 'succeeded'`) != 1 || r.count(`status = 'queued'`) != 1 {
		t.Fatal("a done job was not reconciled")
	}
	if _, err := r.db.Exec(`DELETE FROM kit_jobs`); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(24 * time.Hour)
	r.plan()
	if r.count(`status = 'failed' AND error = 'the job ended without a result'`) != 1 || r.count(`status = 'queued'`) != 1 {
		t.Fatal("a missing job was not reconciled")
	}
}

// A worker whose lock lapsed may finish after the next worker has begun; it
// must not overwrite the next worker's row.
func TestAStaleWorkerCannotOverwriteTheNewerRow(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	var due string
	if err := r.db.QueryRow(`SELECT due FROM sched_run`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sp := &Spec{Name: "digest", Attempts: 3, Handler: func(ctx context.Context, run Run) error {
		// While this worker runs, the next one claims the job and records it.
		if _, err := r.db.Exec(`UPDATE sched_run SET status = 'running', attempts = 2`); err != nil {
			t.Error(err)
		}
		cancel() // this worker is told to stop, so it would write queued
		return ctx.Err()
	}}
	_ = r.s.execute(ctx, sp, jobs.Job{Payload: []byte(due), Attempt: 1})
	if r.count(`status = 'running' AND attempts = 2`) != 1 {
		t.Fatal("the stale worker overwrote the newer worker's row")
	}
}

// After 20 hours down on a one-minute rule the newest occurrence runs, and
// no older one does. A cap on occurrences per pass used to leave the queued
// one hours old.
func TestCoalesceAfterALongOutageOnAShortInterval(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Rule = Every{Interval: time.Minute} })
	r.plan()
	r.now = r.now.Add(20*time.Hour + 20*time.Second)
	r.plan()
	var due string
	if err := r.db.QueryRow(`SELECT due FROM sched_run WHERE status = 'queued'`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	d, _ := wallclock.ParseStamp(due)
	if age := r.now.Sub(d); age < 0 || age >= time.Minute {
		t.Fatalf("the queued occurrence is %s old, want under a minute", age)
	}
	if n := r.sum(`reason = 'coalesced'`); n != 20*60-1 {
		t.Fatalf("%d coalesced, want %d", n, 20*60-1)
	}
	if n := r.count(`1=1`); n != 2 {
		t.Fatalf("%d rows for the outage, want 2", n)
	}
	// A second pass owes nothing.
	r.plan()
	if r.count(`1=1`) != 2 {
		t.Fatal("a second pass wrote more rows")
	}
}

func TestStaleRangeIsOneRow(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Rule = Every{Interval: time.Minute} })
	r.plan()
	r.now = r.now.Add(3 * 24 * time.Hour)
	r.plan()
	if r.count(`1=1`) > 3 {
		t.Fatalf("%d rows after three days down", r.count(`1=1`))
	}
	if n := r.sum(`reason = 'stale'`); n != 3*24*60-36*60-1 {
		t.Fatalf("%d stale, want %d", n, 3*24*60-36*60-1)
	}
	if r.count(`status = 'queued'`) != 1 {
		t.Fatal("the newest occurrence was not queued")
	}
}

func TestIntervalsUnderAMinuteAreRefused(t *testing.T) {
	r := newRig(t, nil)
	err := r.s.Add(Spec{Name: "fast", Rule: Every{Interval: 59 * time.Second}, Handler: func(context.Context, Run) error { return nil }})
	if err == nil || !strings.Contains(err.Error(), "minimum") {
		t.Fatalf("err = %v", err)
	}
	if err := r.s.Add(Spec{Name: "ok", Rule: Every{Interval: time.Minute}, Handler: func(context.Context, Run) error { return nil }}); err != nil {
		t.Fatal(err)
	}
}

// A clock that jumped forward by years and was corrected must not silence
// the schedule until the real time catches up with the watermark.
func TestForwardClockJumpThenCorrectedDoesNotSilenceTheSchedule(t *testing.T) {
	r := newRig(t, nil)
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	r.work(300 * time.Millisecond) // the 1 December occurrence runs
	start := r.now
	r.now = start.Add(10 * 365 * 24 * time.Hour)
	r.plan()
	r.work(300 * time.Millisecond)    // and so does the one under the wrong clock
	r.now = start.Add(24 * time.Hour) // corrected
	r.plan()
	r.work(300 * time.Millisecond)
	var wm string
	if err := r.db.QueryRow(`SELECT watermark FROM sched_state`).Scan(&wm); err != nil {
		t.Fatal(err)
	}
	if w, _ := wallclock.ParseStamp(wm); w.After(r.now.Add(time.Hour)) {
		t.Fatalf("the watermark is still ahead of the clock: %s", wm)
	}
	if len(r.ran) != 3 {
		t.Fatalf("ran %d times, want the first, the jump's and the corrected day's", len(r.ran))
	}
	// The occurrence that ran under the wrong clock counts as having run: its
	// row stays, and the real date does not plan it again.
	if n := r.count(`due > ? AND status = 'succeeded'`, wallclock.Stamp(r.now)); n != 1 {
		t.Fatalf("%d finished rows ahead of the clock, want the one that ran", n)
	}
	r.now = start.Add(10*365*24*time.Hour + time.Hour)
	r.plan()
	r.work(300 * time.Millisecond)
	if len(r.ran) != 3 {
		t.Fatalf("ran %d times; an occurrence that ran under the wrong clock ran again", len(r.ran))
	}
}

// An occurrence planned under the wrong clock that never started is owed
// when its real time comes: its row and queued job are dropped when the
// watermark is corrected, and it is planned again.
func TestAnOccurrencePlannedUnderAFutureClockThatNeverRanIsPlannedAgain(t *testing.T) {
	// No worker runs until the end, so every occurrence stays queued.
	r := newRig(t, func(sp *Spec) { sp.Overlap = OverlapQueue })
	r.plan()
	r.now = r.now.Add(25 * time.Hour)
	r.plan()
	start := r.now
	r.now = start.Add(10 * 365 * 24 * time.Hour)
	r.plan()
	if n := r.count(`due > ? AND status = 'queued'`, wallclock.Stamp(start)); n != 1 {
		t.Fatalf("%d occurrences queued under the wrong clock, want 1", n)
	}
	r.now = start.Add(24 * time.Hour) // corrected
	r.plan()
	if n := r.count(`due > ?`, wallclock.Stamp(r.now)); n != 0 {
		t.Fatalf("%d rows still ahead of the clock", n)
	}
	var jobs int
	if err := r.db.QueryRow(`SELECT count(*) FROM kit_jobs WHERE idem_key LIKE '%@2036-%'`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("%d queued jobs of the future occurrence remain (%v)", jobs, err)
	}
	r.now = start.Add(10*365*24*time.Hour + time.Hour)
	r.plan()
	r.work(500 * time.Millisecond)
	found := false
	for _, run := range r.ran {
		if strings.Contains(run.Key, "@2036-") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the occurrence that never ran was not planned when its date came: %+v", r.ran)
	}
}

func TestAllNeedsOverlapQueue(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Missed = All })
	if got := r.s.specs["digest"].Overlap; got != OverlapQueue {
		t.Fatalf("overlap defaulted to %q, want queue", got)
	}
	err := r.s.Add(Spec{Name: "other", Rule: Every{Interval: time.Hour}, Missed: All, Overlap: OverlapSkip,
		Handler: func(context.Context, Run) error { return nil }})
	if err == nil {
		t.Fatal("missed all with overlap skip was accepted")
	}
}

func TestDailyWithNoZoneIsAnErrorNotAPanic(t *testing.T) {
	r := newRig(t, nil)
	err := r.s.Add(Spec{Name: "nozone", Rule: Daily{Hour: 2}, Handler: func(context.Context, Run) error { return nil }})
	if err == nil || !strings.Contains(err.Error(), "zone") {
		t.Fatalf("err = %v", err)
	}
	if !(Daily{}).Next(time.Now()).IsZero() {
		t.Fatal("a Daily with no zone returned a time")
	}
}

// Occurrences that are only skipped still move the watermark, so a later
// pass counts new ones in a row of their own instead of leaving the first
// summary's count frozen.
func TestStaleOnlyPassAdvancesTheWatermark(t *testing.T) {
	r := newRig(t, func(sp *Spec) { sp.Missed = Skip })
	r.plan()
	r.now = r.now.Add(64 * time.Hour) // 4 Dec 00:00 UTC: three due, none on time
	r.plan()
	var wm string
	if err := r.db.QueryRow(`SELECT watermark FROM sched_state`).Scan(&wm); err != nil {
		t.Fatal(err)
	}
	if wm != "2026-12-03T15:30:00Z" {
		t.Fatalf("watermark = %s, want the last missed occurrence", wm)
	}
	r.now = r.now.Add(40 * time.Hour) // 5 Dec 16:00 UTC: one more is missed
	r.plan()
	if n := r.sum(`reason = 'missed'`); n != 4 {
		t.Fatalf("%d missed in all, want 4", n)
	}
	if n := r.count(`reason = 'missed'`); n != 2 {
		t.Fatalf("%d rows, want the first summary and one for the new occurrence", n)
	}
}
