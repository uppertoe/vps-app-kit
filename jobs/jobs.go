// Package jobs is a small job queue kept in the app's SQLite database. It
// is the default way to do work outside a request: sending an email after a
// form is saved, calling a slow outside service, rebuilding a summary.
//
// A job is a row in kit_jobs. Enqueue it in the same transaction as the
// write that calls for it (EnqueueTx), and the job exists exactly when the
// write does. Run starts a fixed number of workers, so background work
// never takes more than its share of a small server.
//
//   - Retries: a handler that returns an error is run again later, after a
//     growing delay, until its attempts are used up; the job is then
//     marked failed and kept for inspection.
//   - Crashes: a running job's worker renews its lock as it goes. If the
//     process dies, the lock lapses and another worker runs the job again,
//     so a handler must be safe to run twice.
//   - Shutdown: a job interrupted because the app is stopping goes back to
//     the queue without using an attempt.
//   - Idempotency: a job enqueued with Key is created at most once per key
//     while its row is kept (Options.Keep after it finishes).
//   - Deploys: a worker claims only the kinds it has a handler for, so a
//     job enqueued by a newer release waits for that release rather than
//     failing in the old one. Claims are single statements, so the old and
//     new containers can both run workers against one database.
//
// Teams: in an app whose app.yaml declares teams, a job enqueued from a
// request keeps the team of the person who made it, in a column of its
// own, never in the payload. The worker runs the job with an identity that
// names that team and nobody else (gateway.From in the handler), so the
// job's ownership calls are confined to the team: it reads the team's
// records whose read mode is public, those flagged for sharing by a read
// flag, and the shared baseline. The identity
// names no person either: it holds no address and no role, whether Enqueue
// or ownership's EnqueueEachTeam queued the job, so the private, managed and
// role rules refuse inside a handler. A job that must read or change other
// records of its team uses an ownership.Unrestricted value, with ScopeIn,
// GrantIn and CreateForTeam given Job.Team. A job that must add a record for
// a named person takes the grant from CreateForTeam the same way. The queue never
// reads a team from a payload, and a Key is unique within a team.
//
// The payload and the error text are stored in the database. Keep the
// payload to identifiers (a record's ID, not its contents), and never put
// a secret or a person's details in either. The queue never logs a payload.
package jobs

import (
	"context"
	crand "crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// Job is one claimed job, as a handler sees it.
type Job struct {
	ID      int64
	Kind    string
	Payload []byte
	Key     string // the idempotency key, or ""
	Attempt int    // 1 on the first run
	// Team is the team of the person whose request enqueued the job,
	// or "" for none. The handler's context carries it as the identity.
	Team string
	// Tenant is Team under its old name.
	//
	// Deprecated: use Team. Removed in v0.30.0.
	Tenant string
	// ephemeral is true for a job enqueued with Ephemeral.
	ephemeral bool
}

// Handler does one job. It should stop promptly when ctx is done.
type Handler func(ctx context.Context, j Job) error

// Options configure a Queue.
type Options struct {
	// Workers is how many jobs run at once. Default 1, which suits a
	// database with one writer.
	Workers int
	// Poll is how often an idle worker looks for due jobs enqueued by
	// another process or scheduled for later. Default one second. A job
	// enqueued by this process wakes a worker at once.
	Poll time.Duration
	// Lock is how long a running job is reserved for its worker without
	// renewal. The worker renews at a third of it. If the process dies,
	// the job runs again once the lock has lapsed. Default one minute.
	Lock time.Duration
	// MaxAttempts is how many times a job runs before it is marked failed,
	// unless the job sets its own. Default 5.
	MaxAttempts int
	// Backoff gives the delay before the next attempt after attempt n
	// failed. Default 10 s doubling to at most an hour, with jitter.
	Backoff func(n int) time.Duration
	// Keep is how long a finished job's row, and so its key, is kept.
	// Default seven days.
	Keep time.Duration
	// Log receives failures. Default slog.Default().
	Log *slog.Logger
}

// Queue is safe for concurrent use. Register every handler before Run.
type Queue struct {
	db       *sql.DB
	o        Options
	id       string
	mu       sync.Mutex
	handlers map[string]Handler
	running  bool
	wake     chan struct{}
	now      func() time.Time
}

// MaxPayload is the largest payload Enqueue accepts.
const MaxPayload = 64 << 10

var (
	kindRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
	// ErrInvalid is returned by Enqueue for a bad kind, key or payload.
	ErrInvalid = errors.New("jobs: invalid job")
)

const schema = `CREATE TABLE IF NOT EXISTS kit_jobs (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL,
	payload BLOB NOT NULL,
	idem_key TEXT UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'done', 'failed')),
	attempts INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL,
	run_at INTEGER NOT NULL,
	locked_by TEXT,
	locked_until INTEGER,
	last_error TEXT,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	tenant TEXT,
	ephemeral INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS kit_jobs_due ON kit_jobs (state, run_at);`

// addTeam adds the team column to a kit_jobs table made before it
// existed. An older release that shares the database during a deploy
// leaves it NULL, so its jobs run with no team.
func addTeam(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('kit_jobs') WHERE name = 'tenant'`).Scan(&n); err != nil || n == 1 {
		return err
	}
	_, err := db.ExecContext(ctx, `ALTER TABLE kit_jobs ADD COLUMN tenant TEXT`)
	return err
}

// addEphemeral adds the ephemeral column to a kit_jobs table made before it
// existed.
func addEphemeral(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('kit_jobs') WHERE name = 'ephemeral'`).Scan(&n); err != nil || n == 1 {
		return err
	}
	_, err := db.ExecContext(ctx, `ALTER TABLE kit_jobs ADD COLUMN ephemeral INTEGER NOT NULL DEFAULT 0`)
	return err
}

// teamSep separates a team from a Key in idem_key. No team
// identifier can contain it, and Enqueue refuses a Key that does, so a job
// with no team can never take a key a team's job holds.
const teamSep = "\x1f"

// New returns a queue on db, creating kit_jobs if needed.
func New(ctx context.Context, db *sql.DB, o Options) (*Queue, error) {
	if o.Workers <= 0 {
		o.Workers = 1
	}
	if o.Poll <= 0 {
		o.Poll = time.Second
	}
	if o.Lock <= 0 {
		o.Lock = time.Minute
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	}
	if o.Keep <= 0 {
		o.Keep = 7 * 24 * time.Hour
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, err
	}
	if err := addTeam(ctx, db); err != nil {
		return nil, err
	}
	if err := addEphemeral(ctx, db); err != nil {
		return nil, err
	}
	b := make([]byte, 6)
	_, _ = crand.Read(b)
	return &Queue{db: db, o: o, id: hex.EncodeToString(b), handlers: map[string]Handler{},
		wake: make(chan struct{}, 1), now: time.Now}, nil
}

// DefaultBackoff waits 10 s after the first failure, doubling each time to
// at most an hour, give or take a fifth so that retries spread out.
func DefaultBackoff(n int) time.Duration {
	d := 10 * time.Second
	for i := 1; i < n && d < time.Hour; i++ {
		d *= 2
	}
	d = min(d, time.Hour)
	return d - d/5 + time.Duration(rand.Int64N(int64(2*d/5)+1))
}

// Handle registers the handler for kind. It panics after Run has started,
// for a bad kind, or for a kind registered twice.
func (q *Queue) Handle(kind string, h Handler) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.running:
		panic("jobs: Handle after Run")
	case !kindRe.MatchString(kind):
		panic("jobs: kind " + kind + " must be lower-case letters, digits, dots, dashes and underscores")
	case q.handlers[kind] != nil:
		panic("jobs: two handlers for " + kind)
	}
	q.handlers[kind] = h
}

type enqueue struct {
	key         string
	delay       time.Duration
	maxAttempts int
	ephemeral   bool
}

// Ephemeral marks a job whose payload holds what must not be kept, such as
// an email's address and text (package mail). When the job finishes, done or
// failed, its payload is emptied; and every error it records or logs, at
// every attempt, is only its class (temporary, permanent, panic or
// interrupted), never the error's text, which can echo the payload. The
// payload is emptied with SQLite's secure delete on for that statement, so
// the old bytes are overwritten rather than left in free pages.
func Ephemeral() Option { return func(e *enqueue) { e.ephemeral = true } }

// permanentError marks an error that retrying cannot cure.
type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent wraps err so that the queue marks the job failed at once,
// without using its remaining attempts. Permanent(nil) is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// Option adjusts one Enqueue.
type Option func(*enqueue)

// Key makes the job idempotent: while a job with this key is kept, Enqueue
// returns that job instead of creating another.
func Key(k string) Option { return func(e *enqueue) { e.key = k } }

// After delays the job's first run.
func After(d time.Duration) Option { return func(e *enqueue) { e.delay = d } }

// MaxAttempts overrides Options.MaxAttempts for this job.
func MaxAttempts(n int) Option { return func(e *enqueue) { e.maxAttempts = n } }

type execQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Enqueue adds a job. It returns the job's ID and whether it was created;
// with a Key already in use, it returns the existing job and false.
func (q *Queue) Enqueue(ctx context.Context, kind string, payload []byte, opts ...Option) (int64, bool, error) {
	id, created, err := q.enqueue(ctx, q.db, kind, payload, opts)
	if err == nil && created {
		q.signal()
	}
	return id, created, err
}

// EnqueueTx adds a job inside tx, so it exists only if tx commits.
func (q *Queue) EnqueueTx(ctx context.Context, tx *sql.Tx, kind string, payload []byte, opts ...Option) (int64, bool, error) {
	id, created, err := q.enqueue(ctx, tx, kind, payload, opts)
	if err == nil && created {
		q.signal() // early; a worker that finds nothing yet waits for the next poll
	}
	return id, created, err
}

func (q *Queue) enqueue(ctx context.Context, db execQuerier, kind string, payload []byte, opts []Option) (int64, bool, error) {
	e := enqueue{maxAttempts: q.o.MaxAttempts}
	for _, o := range opts {
		o(&e)
	}
	switch {
	case !kindRe.MatchString(kind):
		return 0, false, fmt.Errorf("%w: kind %q", ErrInvalid, kind)
	case len(payload) > MaxPayload:
		return 0, false, fmt.Errorf("%w: payload of %d bytes is over %d", ErrInvalid, len(payload), MaxPayload)
	case len(e.key) > 200 || strings.ContainsAny(e.key, "\x00\r\n"+teamSep):
		return 0, false, fmt.Errorf("%w: key", ErrInvalid)
	case e.maxAttempts < 1 || e.maxAttempts > 100:
		return 0, false, fmt.Errorf("%w: max attempts %d", ErrInvalid, e.maxAttempts)
	}
	if payload == nil {
		payload = []byte{}
	}
	// The team comes only from the team the router or the queue verified,
	// never from the payload, an option, or an identity a caller built with
	// gateway.WithIdentity. An identity that names a team the context has
	// not verified is refused, so a forged one cannot launder a job into
	// another team.
	team, _ := verified.Team(ctx)
	if id0, ok := gateway.From(ctx); ok && id0.Team != "" && id0.Team != team {
		return 0, false, fmt.Errorf("%w: the identity names a team that was not verified", ErrInvalid)
	}
	var teamArg any
	if team != "" {
		if !gateway.ValidTeam(team) {
			return 0, false, fmt.Errorf("%w: team", ErrInvalid)
		}
		teamArg = team
	}
	var key any
	if e.key != "" {
		key = e.key
		if team != "" {
			key = team + teamSep + e.key
		}
	}
	now := q.now().UnixMilli()
	var id int64
	err := db.QueryRowContext(ctx, `INSERT INTO kit_jobs
		(kind, payload, idem_key, state, max_attempts, run_at, created_at, updated_at, tenant, ephemeral)
		VALUES (?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?)
		ON CONFLICT (idem_key) DO NOTHING
		RETURNING id`,
		kind, payload, key, e.maxAttempts, now+e.delay.Milliseconds(), now, now, teamArg, e.ephemeral).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	// The key is in use: return that job.
	if err := db.QueryRowContext(ctx, `SELECT id FROM kit_jobs WHERE idem_key = ?`, key).Scan(&id); err != nil {
		return 0, false, err
	}
	return id, false, nil
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run starts the workers and returns when ctx is done and every running
// job has returned. A job whose handler returns after ctx is done goes back
// to the queue without using an attempt.
func (q *Queue) Run(ctx context.Context) error {
	q.mu.Lock()
	if q.running {
		q.mu.Unlock()
		return errors.New("jobs: Run called twice")
	}
	q.running = true
	kinds := make([]string, 0, len(q.handlers))
	for k := range q.handlers {
		kinds = append(kinds, k)
	}
	q.mu.Unlock()
	if len(kinds) == 0 {
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	for n := range q.o.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.work(ctx, fmt.Sprintf("%s/%d", q.id, n), kinds)
		}()
	}
	q.prune(ctx)
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-t.C:
			q.prune(ctx)
		}
	}
}

func (q *Queue) work(ctx context.Context, worker string, kinds []string) {
	t := time.NewTicker(q.o.Poll)
	defer t.Stop()
	for ctx.Err() == nil {
		j, ok, err := q.claim(ctx, worker, kinds)
		if err != nil && ctx.Err() == nil {
			q.o.Log.Warn("could not claim a job", "err", err)
		}
		if ok {
			q.run(ctx, worker, j)
			continue
		}
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-t.C:
		}
	}
}

// claim takes the next due job of a known kind: a queued one whose time
// has come, or a running one whose worker's lock has lapsed.
func (q *Queue) claim(ctx context.Context, worker string, kinds []string) (Job, bool, error) {
	now := q.now().UnixMilli()
	marks := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := []any{worker, now + q.o.Lock.Milliseconds(), now}
	for _, k := range kinds {
		args = append(args, k)
	}
	args = append(args, now, now)
	var j Job
	var key, team sql.NullString
	var maxAttempts int
	err := q.db.QueryRowContext(ctx, `UPDATE kit_jobs
		SET state = 'running', attempts = attempts + 1, locked_by = ?, locked_until = ?, updated_at = ?
		WHERE id = (SELECT id FROM kit_jobs
			WHERE kind IN (`+marks+`)
			AND ((state = 'queued' AND run_at <= ?) OR (state = 'running' AND locked_until <= ?))
			ORDER BY run_at, id LIMIT 1)
		RETURNING id, kind, payload, idem_key, attempts, max_attempts, tenant, ephemeral`, args...).
		Scan(&j.ID, &j.Kind, &j.Payload, &key, &j.Attempt, &maxAttempts, &team, &j.ephemeral)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	j.Key = key.String
	if team.String != "" {
		j.Team = team.String
		j.Tenant = j.Team
		j.Key = strings.TrimPrefix(j.Key, j.Team+teamSep)
	}
	if j.Attempt > maxAttempts {
		// Reclaimed after its worker died during the final attempt.
		q.finish(worker, j, "failed", 0, "the worker stopped during the final attempt")
		q.o.Log.Error("job failed", "job", j.ID, "kind", j.Kind, "attempts", maxAttempts, "err", "the worker stopped during the final attempt")
		return Job{}, false, nil
	}
	return j, true, nil
}

// run runs one claimed job, renewing its lock, and records the outcome.
func (q *Queue) run(ctx context.Context, worker string, j Job) {
	q.mu.Lock()
	h := q.handlers[j.Kind]
	q.mu.Unlock()
	// A job with a team acts as nobody, in its team. A job without one
	// runs with ctx as it is, as before teams existed.
	base := ctx
	if j.Team != "" {
		base = verified.MarkJob(verified.Mark(gateway.WithIdentity(ctx, gateway.Identity{Team: j.Team}), j.Team))
	} else {
		// A job with no team names no team, whatever ctx carried.
		base = verified.MarkJob(verified.Mark(ctx, ""))
	}
	jctx, cancel := context.WithCancel(base)
	defer cancel()
	if j.Team != "" {
		done := trackRunning(q.db, j.Team, cancel)
		defer done()
		// An expiry between the claim and the line above found nothing to
		// cancel; the job's row is then gone, so the job does not run.
		var held int
		if err := q.db.QueryRowContext(ctx, `SELECT count(*) FROM kit_jobs WHERE id = ? AND locked_by = ?`, j.ID, worker).Scan(&held); err != nil || held == 0 {
			return
		}
	}
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		t := time.NewTicker(q.o.Lock / 3)
		defer t.Stop()
		for {
			select {
			case <-jctx.Done():
				return
			case <-t.C:
			}
			res, err := q.db.ExecContext(jctx, `UPDATE kit_jobs SET locked_until = ? WHERE id = ? AND locked_by = ?`,
				q.now().Add(q.o.Lock).UnixMilli(), j.ID, worker)
			if err != nil {
				continue
			}
			if n, _ := res.RowsAffected(); n == 0 {
				q.o.Log.Warn("job lock lost; stopping it", "job", j.ID, "kind", j.Kind)
				cancel()
				return
			}
		}
	}()
	err := call(jctx, h, j)
	cancel()
	<-renewDone

	switch {
	case err == nil:
		q.finish(worker, j, "done", 0, "")
	case ctx.Err() != nil:
		// Interrupted by shutdown: back to the queue, attempt unspent.
		q.finish(worker, j, "queued", -1, "interrupted by shutdown")
	default:
		var maxAttempts int
		if e := q.db.QueryRowContext(context.WithoutCancel(ctx), `SELECT max_attempts FROM kit_jobs WHERE id = ?`, j.ID).Scan(&maxAttempts); e != nil {
			maxAttempts = j.Attempt + 1
		}
		msg := errText(j, err)
		var perm permanentError
		if j.Attempt >= maxAttempts || errors.As(err, &perm) {
			q.finish(worker, j, "failed", 0, msg)
			q.o.Log.Error("job failed", "job", j.ID, "kind", j.Kind, "attempts", j.Attempt, "err", msg)
			return
		}
		delay := q.o.Backoff(j.Attempt)
		q.finishRetry(worker, j, delay, msg)
		q.o.Log.Warn("job will be retried", "job", j.ID, "kind", j.Kind, "attempt", j.Attempt, "in_ms", delay.Milliseconds(), "err", msg)
	}
}

// errText is what the queue records and logs of a job's error: the text,
// or for an Ephemeral job only its class.
func errText(j Job, err error) string {
	if !j.ephemeral {
		return err.Error()
	}
	var perm permanentError
	var pan panicError
	switch {
	case errors.As(err, &perm):
		return "permanent"
	case errors.As(err, &pan):
		return "panic"
	}
	return "temporary"
}

// panicError is a handler's panic.
type panicError struct{ v any }

func (p panicError) Error() string { return fmt.Sprintf("jobs: handler panicked: %v", p.v) }

// call runs the handler, turning a panic into an error.
func call(ctx context.Context, h Handler, j Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicError{r}
		}
	}()
	return h(ctx, j)
}

func trim(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}

// finish records a job's outcome, if this worker still holds it. It runs
// even while the app is stopping.
func (q *Queue) finish(worker string, j Job, state string, attemptDelta int, msg string) {
	var last any
	if msg != "" {
		last = trim(msg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := q.now().UnixMilli()
	// An Ephemeral job's payload is emptied once it is done or failed, with
	// secure_delete on for that statement, so that SQLite overwrites the old
	// bytes rather than leaving them in free pages.
	if j.ephemeral && (state == "done" || state == "failed") {
		if conn, err := q.db.Conn(ctx); err == nil {
			defer conn.Close()
			if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete = ON`); err == nil {
				defer conn.ExecContext(context.Background(), `PRAGMA secure_delete = OFF`) //nolint:errcheck
			}
			_, err = conn.ExecContext(ctx, `UPDATE kit_jobs
		SET state = ?, attempts = attempts + ?, last_error = ?, locked_by = NULL, locked_until = NULL, updated_at = ?, payload = X''
		WHERE id = ? AND locked_by = ?`, state, attemptDelta, last, now, j.ID, worker)
			if err != nil {
				q.o.Log.Error("could not record a job's outcome; it will run again when its lock lapses", "job", j.ID, "kind", j.Kind, "err", err)
			}
			return
		}
	}
	_, err := q.db.ExecContext(ctx, `UPDATE kit_jobs
		SET state = ?, attempts = attempts + ?, last_error = ?, locked_by = NULL, locked_until = NULL,
			run_at = CASE WHEN ? = 'queued' THEN ? ELSE run_at END, updated_at = ?,
			payload = CASE WHEN ephemeral = 1 AND ? IN ('done', 'failed') THEN X'' ELSE payload END
		WHERE id = ? AND locked_by = ?`,
		state, attemptDelta, last, state, now, now, state, j.ID, worker)
	if err != nil {
		q.o.Log.Error("could not record a job's outcome; it will run again when its lock lapses", "job", j.ID, "kind", j.Kind, "err", err)
	}
}

func (q *Queue) finishRetry(worker string, j Job, delay time.Duration, msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := q.now().UnixMilli()
	_, err := q.db.ExecContext(ctx, `UPDATE kit_jobs
		SET state = 'queued', last_error = ?, locked_by = NULL, locked_until = NULL, run_at = ?, updated_at = ?
		WHERE id = ? AND locked_by = ?`,
		trim(msg), now+delay.Milliseconds(), now, j.ID, worker)
	if err != nil {
		q.o.Log.Error("could not record a job's outcome; it will run again when its lock lapses", "job", j.ID, "kind", j.Kind, "err", err)
	}
}

// prune deletes finished jobs older than Keep.
func (q *Queue) prune(ctx context.Context) {
	cutoff := q.now().Add(-q.o.Keep).UnixMilli()
	if _, err := q.db.ExecContext(ctx, `DELETE FROM kit_jobs WHERE state IN ('done', 'failed') AND updated_at < ?`, cutoff); err != nil && ctx.Err() == nil {
		q.o.Log.Warn("could not prune finished jobs", "err", err)
	}
}

// Counts returns how many jobs are in each state, for a status page or a
// test.
func (q *Queue) Counts(ctx context.Context) (map[string]int, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT state, count(*) FROM kit_jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

// runningByDB holds the cancel function of every running job that has a
// team, by database and team, so that expiring a team stops its jobs
// in every queue on that database at once.
var (
	runMu       sync.Mutex
	runningByDB = map[*sql.DB]map[string]map[*context.CancelFunc]struct{}{}
)

func trackRunning(db *sql.DB, team string, cancel context.CancelFunc) (done func()) {
	key := &cancel
	runMu.Lock()
	if runningByDB[db] == nil {
		runningByDB[db] = map[string]map[*context.CancelFunc]struct{}{}
	}
	if runningByDB[db][team] == nil {
		runningByDB[db][team] = map[*context.CancelFunc]struct{}{}
	}
	runningByDB[db][team][key] = struct{}{}
	runMu.Unlock()
	return func() {
		runMu.Lock()
		delete(runningByDB[db][team], key)
		if len(runningByDB[db][team]) == 0 {
			delete(runningByDB[db], team)
		}
		if len(runningByDB[db]) == 0 {
			delete(runningByDB, db)
		}
		runMu.Unlock()
	}
}

// CancelTeam cancels the context of every job of the team running in
// this process on db, in any queue. ownership.Expire calls it before and
// after it deletes the team's records and jobs, so that a running job
// cannot write the team's records back. A handler must use the context it
// is given for every write.
func CancelTeam(db *sql.DB, team string) {
	runMu.Lock()
	var fns []context.CancelFunc
	for k := range runningByDB[db][team] {
		fns = append(fns, *k)
	}
	var ws []func(string)
	for _, w := range watchers[db] {
		ws = append(ws, *w)
	}
	runMu.Unlock()
	for _, f := range fns {
		f()
	}
	for _, w := range ws {
		w(team)
	}
}

// watchers are told of every CancelTeam on their database.
var watchers = map[*sql.DB][]*func(string){}

// WatchCancel calls f with the team each time CancelTeam runs for db,
// such as when the team expires, for work a job has handed on outside the
// queue (package events). It returns a function that stops the watch.
func WatchCancel(db *sql.DB, f func(team string)) (stop func()) {
	p := &f
	runMu.Lock()
	watchers[db] = append(watchers[db], p)
	runMu.Unlock()
	return func() {
		runMu.Lock()
		defer runMu.Unlock()
		ws := watchers[db]
		for i, w := range ws {
			if w == p {
				watchers[db] = append(ws[:i:i], ws[i+1:]...)
				break
			}
		}
		if len(watchers[db]) == 0 {
			delete(watchers, db)
		}
	}
}

// ExpireTeam deletes every job of the team, whatever its state, cancels
// those running, and returns how many it deleted. ownership.Expire already
// does the same for the queue on the policy's database, so an app need not
// call it; it is for a queue kept elsewhere. It refuses a value that is not
// a team identifier.
func (q *Queue) ExpireTeam(ctx context.Context, team string) (int64, error) {
	if !gateway.ValidTeam(team) {
		return 0, fmt.Errorf("%w: team", ErrInvalid)
	}
	CancelTeam(q.db, team)
	defer CancelTeam(q.db, team)
	res, err := q.db.ExecContext(ctx, `DELETE FROM kit_jobs WHERE tenant = ?`, team)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// WatchCancel is the package's WatchCancel for the queue's database.
func (q *Queue) WatchCancel(f func(team string)) (stop func()) { return WatchCancel(q.db, f) }
