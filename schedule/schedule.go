// Package schedule makes recurring work durable. It sits on the kit's job queue
// (package jobs) and singleton lease (package lease), and adds the one thing
// they lack: a record of which occurrences were due, so that a run missed
// while the box was down, or while a deploy replaced the container, is
// decided by a stated rule instead of being lost.
//
// A schedule has a Rule (when it is due), and each due instant is an
// occurrence with a stable identity, the name and the due instant in UTC.
// The planner, which runs under a lease so that one container plans at a
// time, writes each occurrence to the table sched_run and enqueues its job
// in one transaction, then moves the schedule's watermark forward in the
// same transaction. An occurrence therefore exists exactly once, and the
// watermark and the occurrences go back together when the database is
// restored from a backup.
//
// The planner also reconciles each occurrence with its job in kit_jobs, so
// that a job the queue ended without calling the handler (a permanent
// failure, or a worker killed during the final attempt) cannot leave an
// occurrence running for ever and make every later one an overlap.
//
// Handlers may run twice (a crash, a lapsed lock, an upgrade in the middle
// of a run), so each receives Run.Key, the same text on every attempt of
// the same occurrence, to send as an idempotency key to anything outside
// the database.
//
// The package uses nothing but the kit's packages and the standard library.
package schedule

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/lease"
	"github.com/uppertoe/vps-app-kit/wallclock"
)

// Missed says what happens to occurrences that fell due while nothing was
// planning them.
type Missed string

const (
	// Coalesce runs the newest missed occurrence once, if it is within
	// MaxCatchUp, and records the older ones as skipped, all in one summary
	// row. It suits a task
	// that brings things up to date, such as a digest or a clean-up.
	Coalesce Missed = "coalesce"
	// All runs every missed occurrence within MaxCatchUp, oldest first. It
	// suits a task that each occurrence answers for, such as a daily
	// report for each day. It needs OverlapQueue, which it defaults to.
	All Missed = "all"
	// Skip runs an occurrence only when it is on time, within a minute.
	Skip Missed = "skip"
)

// Overlap says what happens when an occurrence falls due while an earlier
// one of the same schedule has not finished.
type Overlap string

const (
	// OverlapSkip records the new occurrence as skipped.
	OverlapSkip Overlap = "skip"
	// OverlapQueue lets it wait; the queue's single worker runs them in turn.
	OverlapQueue Overlap = "queue"
)

// Run is one attempt of one occurrence, as a handler sees it.
type Run struct {
	Name string
	// Due is the instant the occurrence fell due, in UTC.
	Due time.Time
	// Attempt is 1 on the first try.
	Attempt int
	// Key is the same on every attempt of this occurrence, and after a
	// restore from backup. Send it as the idempotency key of any outside
	// call, so that a repeat has no second effect.
	Key string
}

// Spec declares one schedule.
type Spec struct {
	Name       string
	Rule       Rule
	Missed     Missed        // default Coalesce
	MaxCatchUp time.Duration // default 36 hours, at most 14 days
	Overlap    Overlap       // default OverlapSkip, or OverlapQueue for All
	Attempts   int           // default 3
	Handler    func(ctx context.Context, r Run) error
}

// MaxCatchUpLimit is the longest Spec.MaxCatchUp, which bounds the occurrences
// one planning pass looks at.
const MaxCatchUpLimit = 14 * 24 * time.Hour

// MinInterval is the shortest gap between occurrences a rule may have. It
// bounds the rows a schedule writes in a day.
const MinInterval = time.Minute

// futureTolerance is how far ahead of the clock a watermark may be before
// the planner takes it for the result of a clock that jumped forward.
const futureTolerance = time.Hour

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// Statuses an occurrence passes through.
const (
	Queued    = "queued"
	Running   = "running"
	Succeeded = "succeeded"
	Retrying  = "retrying"
	Failed    = "failed"
	Skipped   = "skipped"
)

const schema = `
CREATE TABLE IF NOT EXISTS sched_state (
	name TEXT PRIMARY KEY,
	watermark TEXT NOT NULL,
	last_tick TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sched_run (
	name TEXT NOT NULL,
	due TEXT NOT NULL,
	status TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	planned_at TEXT NOT NULL,
	started_at TEXT,
	finished_at TEXT,
	attempts INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	occurrences INTEGER NOT NULL DEFAULT 1,
	PRIMARY KEY (name, due)) WITHOUT ROWID;`

// Scheduler plans the occurrences of its schedules.
type Scheduler struct {
	db    *sql.DB
	q     *jobs.Queue
	log   *slog.Logger
	specs map[string]*Spec
	order []string
	now   func() time.Time
	// Tick is how often the planner looks. Default 15 seconds.
	Tick time.Duration
	// OnTick, if set, runs after each successful planning pass; the
	// headless service uses it to touch the file its healthcheck reads.
	OnTick func(time.Time)
	// Keep is how long finished occurrences are kept. Default 90 days.
	Keep time.Duration
}

// New creates the tables. Declare every schedule with Add, then start the
// queue's workers (Queue.Run) and Plan (Scheduler.Run).
func New(ctx context.Context, db *sql.DB, q *jobs.Queue, log *slog.Logger) (*Scheduler, error) {
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{db: db, q: q, log: log, specs: map[string]*Spec{}, now: time.Now,
		Tick: 15 * time.Second, Keep: 90 * 24 * time.Hour}, nil
}

// Add declares a schedule and registers its job handler.
func (s *Scheduler) Add(sp Spec) error {
	switch {
	case !nameRe.MatchString(sp.Name):
		return fmt.Errorf("schedule: name %q must be lower-case letters, digits and dashes", sp.Name)
	case sp.Rule == nil || sp.Handler == nil:
		return fmt.Errorf("schedule: %s needs a rule and a handler", sp.Name)
	case s.specs[sp.Name] != nil:
		return fmt.Errorf("schedule: %s is declared twice", sp.Name)
	}
	if v, ok := sp.Rule.(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("schedule: %s: %w", sp.Name, err)
		}
	}
	if sp.Missed == "" {
		sp.Missed = Coalesce
	}
	if sp.Overlap == "" {
		sp.Overlap = OverlapSkip
		if sp.Missed == All {
			sp.Overlap = OverlapQueue
		}
	}
	if sp.MaxCatchUp == 0 {
		sp.MaxCatchUp = 36 * time.Hour
	}
	if sp.Attempts == 0 {
		sp.Attempts = 3
	}
	if sp.Missed != Coalesce && sp.Missed != All && sp.Missed != Skip {
		return fmt.Errorf("schedule: %s: missed must be coalesce, all or skip", sp.Name)
	}
	if sp.Overlap != OverlapSkip && sp.Overlap != OverlapQueue {
		return fmt.Errorf("schedule: %s: overlap must be skip or queue", sp.Name)
	}
	if sp.Missed == All && sp.Overlap == OverlapSkip {
		return fmt.Errorf("schedule: %s: missed all with overlap skip would run the oldest occurrence and skip the rest; use overlap queue", sp.Name)
	}
	if sp.MaxCatchUp < 0 || sp.MaxCatchUp > MaxCatchUpLimit {
		return fmt.Errorf("schedule: %s: MaxCatchUp must be between 0 and %s", sp.Name, MaxCatchUpLimit)
	}
	s.specs[sp.Name] = &sp
	s.order = append(s.order, sp.Name)
	s.q.Handle(kind(sp.Name), func(ctx context.Context, j jobs.Job) error { return s.execute(ctx, &sp, j) })
	return nil
}

func kind(name string) string { return "schedule." + name }

func key(name string, due time.Time) string { return name + "@" + wallclock.Stamp(due) }

// Plan makes one planning pass over every schedule.
func (s *Scheduler) Plan(ctx context.Context) error {
	now := s.now().UTC()
	for _, n := range s.order {
		if err := s.plan(ctx, s.specs[n], now); err != nil {
			return fmt.Errorf("schedule: %s: %w", n, err)
		}
	}
	if s.OnTick != nil {
		s.OnTick(now)
	}
	return nil
}

// Run plans on a timer until ctx is done, as the lease's holder. Pass it to
// lease.Lease.Run, or call it directly when there is nothing to share.
func (s *Scheduler) Run(ctx context.Context) error {
	t := time.NewTicker(s.Tick)
	defer t.Stop()
	for {
		if err := s.Plan(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("planning failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Leased is Run under the named lease, so that one container plans while a
// deploy runs the old and the new side by side.
func (s *Scheduler) Leased(l *lease.Lease) func(context.Context) error {
	return func(ctx context.Context) error {
		return l.Run(ctx, func(ctx context.Context) error { return s.Run(ctx) })
	}
}

func (s *Scheduler) plan(ctx context.Context, sp *Spec, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var wmText string
	err = tx.QueryRowContext(ctx, `SELECT watermark FROM sched_state WHERE name = ?`, sp.Name).Scan(&wmText)
	if errors.Is(err, sql.ErrNoRows) {
		// First start: nothing is owed for the time before the schedule
		// existed.
		if _, err := tx.ExecContext(ctx, `INSERT INTO sched_state(name, watermark, last_tick) VALUES (?, ?, ?)`,
			sp.Name, wallclock.Stamp(now), wallclock.Stamp(now)); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	wm, err := wallclock.ParseStamp(wmText)
	if err != nil {
		return err
	}
	if err := s.reconcile(ctx, tx, sp.Name, now); err != nil {
		return err
	}
	if wm.After(now.Add(futureTolerance)) {
		// A clock that jumped forward, and was then corrected, leaves the
		// watermark ahead of now, and nothing would be planned until the
		// clock caught up with it. Put it back at the last occurrence
		// recorded at or before now (not a summary row, whose key ends in ~ and a reason), or at now when there is none, so that
		// what fell due while the clock was wrong is owed again under the
		// missed rule. An occurrence already planned keeps its row, which
		// refuses a second one.
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT max(due) FROM sched_run WHERE name = ? AND due <= ? AND due NOT LIKE '%~%'`,
			sp.Name, wallclock.Stamp(now)).Scan(&last); err != nil {
			return err
		}
		back := now
		if last.Valid {
			if t, err := wallclock.ParseStamp(last.String); err == nil && t.Before(now) {
				back = t
			}
		}
		s.log.Error("the watermark was ahead of the clock; it has been moved back", "schedule", sp.Name,
			"watermark", wallclock.Stamp(wm), "now", wallclock.Stamp(now), "moved_to", wallclock.Stamp(back))
		wm = back
		// Occurrences planned while the clock was ahead and not yet started
		// are not owed yet: drop their rows, and their queued jobs, so that
		// each is planned again, and runs, when its real time comes. A row
		// whose occurrence has started or finished stays, and so refuses a
		// second plan: an occurrence is never run twice for a wrong clock.
		if err := dropFuture(ctx, tx, sp.Name, now); err != nil {
			return err
		}
	}

	// Occurrences older than the catch-up window are not run: they are
	// recorded together, as stale (or as missed, under Skip).
	window, beforeWhy := sp.MaxCatchUp, "stale"
	if sp.Missed == Skip {
		window, beforeWhy = time.Minute, "missed"
	}
	lowest := now.Add(-window)
	start := wm
	var lastSkipped time.Time
	if lowest.After(wm) {
		start = lowest.Add(-time.Nanosecond) // the first due at or after lowest
		if n, first, last := s.countBefore(sp.Rule, wm, lowest); n > 0 {
			if err := summarise(ctx, tx, sp.Name, first, now, beforeWhy, n); err != nil {
				return err
			}
			lastSkipped = last
		}
	}
	var dues []time.Time
	for t := sp.Rule.Next(start); !t.IsZero() && !t.After(now) && len(dues) < maxWindow; t = sp.Rule.Next(t) {
		dues = append(dues, t)
	}
	newMark := wm
	if !lastSkipped.IsZero() {
		// Occurrences that were only skipped still move the watermark, or the
		// next pass would count them again under the same key and the
		// summary row's count would stay where it was.
		newMark = lastSkipped
	}
	if len(dues) > 0 {
		newMark = dues[len(dues)-1]
	}
	run := dues
	if sp.Missed == Coalesce && len(dues) > 1 {
		if err := summarise(ctx, tx, sp.Name, dues[0], now, "coalesced", len(dues)-1); err != nil {
			return err
		}
		run = dues[len(dues)-1:]
	}
	planned, overlapped := 0, 0
	for _, due := range run {
		decision := Queued
		if sp.Overlap == OverlapSkip {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sched_run
				WHERE name = ? AND status IN ('queued','running','retrying')`, sp.Name).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				decision = Skipped
			}
		}
		reason := ""
		if decision == Skipped {
			reason = "overlap"
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO sched_run(name, due, status, reason, planned_at)
			VALUES (?, ?, ?, ?, ?)`, sp.Name, wallclock.Stamp(due), decision, reason, wallclock.Stamp(now))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // already planned before a restore or a clock step
		}
		if decision != Queued {
			overlapped++
			continue
		}
		if _, _, err := s.q.EnqueueTx(ctx, tx, kind(sp.Name), []byte(wallclock.Stamp(due)),
			jobs.Key(key(sp.Name, due)), jobs.MaxAttempts(sp.Attempts)); err != nil {
			return err
		}
		planned++
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sched_state SET watermark = ?, last_tick = ? WHERE name = ?`,
		wallclock.Stamp(newMark), wallclock.Stamp(now), sp.Name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(dues) > 0 {
		s.log.Info("occurrences planned", "schedule", sp.Name, "due", len(dues), "queued", planned, "overlapped", overlapped, "policy", string(sp.Missed))
	}
	// Finished rows are kept for the evidence, then dropped. The watermark
	// stays ahead of them, so a dropped row is never planned again. The
	// newest few rows are always kept: a clock that jumped far forward would
	// otherwise delete all the history that a correction needs.
	cut := wallclock.Stamp(now.Add(-s.Keep))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sched_run WHERE name = ? AND due < ? AND status IN ('succeeded','failed','skipped')
		AND due NOT IN (SELECT due FROM sched_run WHERE name = ? ORDER BY due DESC LIMIT 10)`, sp.Name, cut, sp.Name)
	return nil
}

// maxWindow bounds the occurrences one pass reads inside the catch-up window:
// the longest window at the shortest interval, with room to spare.
const maxWindow = int(MaxCatchUpLimit/MinInterval) + 16

// maxCounted bounds the count of occurrences older than the window; a larger
// count is recorded as this many, and the row says so.
const maxCounted = 100000

// countBefore counts the occurrences in (from, before), up to maxCounted, and
// returns the first and the last of those it counted.
func (s *Scheduler) countBefore(r Rule, from, before time.Time) (int, time.Time, time.Time) {
	var first, last time.Time
	n := 0
	for t := r.Next(from); !t.IsZero() && t.Before(before) && n < maxCounted; t = r.Next(t) {
		if n == 0 {
			first = t
		}
		last = t
		n++
	}
	return n, first, last
}

// dropFuture deletes the occurrences of a schedule that are due after now and
// have not started (queued or skipped), and their queued jobs. It keeps every
// row that is running, retrying, succeeded or failed.
func dropFuture(ctx context.Context, tx *sql.Tx, name string, now time.Time) error {
	cut := wallclock.Stamp(now)
	if _, err := tx.ExecContext(ctx, `DELETE FROM kit_jobs WHERE state = 'queued' AND idem_key IN
		(SELECT name || '@' || due FROM sched_run WHERE name = ? AND due > ? AND status = 'queued' AND due NOT LIKE '%~%')`, name, cut); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM sched_run WHERE name = ? AND due > ? AND status IN ('queued', 'skipped')
		AND NOT EXISTS (SELECT 1 FROM kit_jobs j WHERE j.idem_key = sched_run.name || '@' || sched_run.due)`, name, cut)
	return err
}

// summarise records n skipped occurrences, the first at first, as one row.
// A single occurrence gets an ordinary row. Several get a key made of the
// first and the reason (2026-12-02T15:30:00Z~stale), which never meets a
// real occurrence's key.
func summarise(ctx context.Context, tx *sql.Tx, name string, first, now time.Time, why string, n int) error {
	due := wallclock.Stamp(first)
	if n > 1 {
		due += "~" + why
	}
	if n >= maxCounted {
		why += " (at least)"
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO sched_run(name, due, status, reason, planned_at, occurrences)
		VALUES (?, ?, ?, ?, ?, ?)`, name, due, Skipped, why, wallclock.Stamp(now), n)
	return err
}

// reconcile brings occurrences that the queue has finished, or lost, into
// line with their jobs. The queue can end a job without calling the handler
// again: a permanent failure, or a worker that was killed during the final
// attempt. Without this an occurrence would stay running or retrying for
// ever, and OverlapSkip would skip every later one.
func (s *Scheduler) reconcile(ctx context.Context, tx *sql.Tx, name string, now time.Time) error {
	const active = `status IN ('queued','running','retrying')`
	const job = `(SELECT %s FROM kit_jobs j WHERE j.idem_key = sched_run.name || '@' || sched_run.due)`
	if _, err := tx.ExecContext(ctx, `UPDATE sched_run SET status = 'succeeded', finished_at = ?
		WHERE name = ? AND `+active+` AND `+fmt.Sprintf(job, "state")+` = 'done'`, wallclock.Stamp(now), name); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE sched_run SET status = 'failed', finished_at = ?,
		error = CASE WHEN error != '' THEN error ELSE coalesce(`+fmt.Sprintf(job, "substr(last_error, 1, 300)")+`, 'the job ended without a result') END
		WHERE name = ? AND `+active+` AND coalesce(`+fmt.Sprintf(job, "state")+`, 'gone') NOT IN ('queued','running')`,
		wallclock.Stamp(now), name)
	return err
}

// execute is the job handler for one occurrence.
func (s *Scheduler) execute(ctx context.Context, sp *Spec, j jobs.Job) (err error) {
	due, perr := wallclock.ParseStamp(string(j.Payload))
	if perr != nil {
		return jobs.Permanent(perr)
	}
	stamp := wallclock.Stamp(due)
	started := wallclock.Stamp(s.now())
	if _, e := s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE sched_run SET status = ?, started_at = ?, attempts = ? WHERE name = ? AND due = ?`,
		Running, started, j.Attempt, sp.Name, stamp); e != nil {
		return e
	}
	// A worker whose lock lapsed may finish after the next worker has begun.
	// It writes only while the row still records its own attempt.
	finish := func(status, msg string) {
		_, e := s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE sched_run SET status = ?, finished_at = ?, error = ? WHERE name = ? AND due = ? AND attempts = ?`,
			status, wallclock.Stamp(s.now()), clip(msg), sp.Name, stamp, j.Attempt)
		if e != nil {
			s.log.Error("could not record the run", "schedule", sp.Name, "err", e)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			finish(failOrRetry(j.Attempt, sp.Attempts), fmt.Sprint("panic: ", r))
			panic(r)
		}
	}()
	err = sp.Handler(ctx, Run{Name: sp.Name, Due: due.UTC(), Attempt: j.Attempt, Key: key(sp.Name, due)})
	switch {
	case err == nil:
		finish(Succeeded, "")
		s.log.Info("run succeeded", "schedule", sp.Name, "due", stamp, "attempt", j.Attempt)
	case ctx.Err() != nil:
		// The service is stopping. The queue returns the job without using
		// an attempt, and the next container runs it.
		finish(Queued, "interrupted by a stop")
	default:
		finish(failOrRetry(j.Attempt, sp.Attempts), err.Error())
		s.log.Error("run failed", "schedule", sp.Name, "due", stamp, "attempt", j.Attempt, "err", err)
	}
	return err
}

func failOrRetry(attempt, max int) string {
	if attempt >= max {
		return Failed
	}
	return Retrying
}

func clip(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

// Occurrence is one row of the evidence.
type Occurrence struct {
	Name       string `json:"name"`
	Due        string `json:"due"`
	Status     string `json:"status"`
	Reason     string `json:"reason,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Attempts   int    `json:"attempts"`
	Error      string `json:"error,omitempty"`
	// Occurrences is how many occurrences the row stands for: more than one
	// for a summary of skipped ones, whose key is the first of them and the reason.
	Occurrences int `json:"occurrences"`
}

// Status is a schedule's evidence.
type Status struct {
	Name      string       `json:"name"`
	Rule      string       `json:"rule"`
	Watermark string       `json:"watermark"`
	LastTick  string       `json:"last_tick"`
	NextDue   string       `json:"next_due"`
	Recent    []Occurrence `json:"recent"`
}

// Status reports each schedule's watermark, its next due instant and its
// last few occurrences. It reads the database only, so it can run in
// another process beside the service (`/app -status`).
func (s *Scheduler) Status(ctx context.Context, recent int) ([]Status, error) {
	var out []Status
	for _, n := range s.order {
		sp := s.specs[n]
		st := Status{Name: n, Rule: sp.Rule.String()}
		err := s.db.QueryRowContext(ctx, `SELECT watermark, last_tick FROM sched_state WHERE name = ?`, n).Scan(&st.Watermark, &st.LastTick)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if st.Watermark != "" {
			if wm, err := wallclock.ParseStamp(st.Watermark); err == nil {
				st.NextDue = wallclock.Stamp(sp.Rule.Next(wm))
			}
		}
		rows, err := s.db.QueryContext(ctx, `SELECT due, status, reason, coalesce(started_at,''), coalesce(finished_at,''), attempts, error, occurrences
			FROM sched_run WHERE name = ? ORDER BY due DESC LIMIT ?`, n, recent)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			o := Occurrence{Name: n}
			if err := rows.Scan(&o.Due, &o.Status, &o.Reason, &o.StartedAt, &o.FinishedAt, &o.Attempts, &o.Error, &o.Occurrences); err != nil {
				rows.Close()
				return nil, err
			}
			st.Recent = append(st.Recent, o)
		}
		rows.Close()
		out = append(out, st)
	}
	return out, nil
}
