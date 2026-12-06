// Package lease lets one process at a time run work that must not run
// twice, such as a scheduled job, when more than one process shares the
// app's SQLite database. During a blue/green deploy the old and the new
// container both run for a while against the same file; only the holder of
// the lease runs the work.
//
// The lease is a row in kit_leases: the lease's name, its holder and when
// it expires. The holder renews it at a third of its lifetime. A holder
// that stops, cleanly or not, loses it: a clean stop deletes the row, and
// a crash leaves it to expire. Another process takes it over only once it
// has expired, so a crashed holder's work stops for at most one lifetime.
//
// The lease is advisory unless the work checks it. Work that writes to the
// database should call Check inside the same transaction as its write; a
// holder that has lost the lease, because it stalled past expiry, then
// fails to write rather than writing alongside the new holder.
package lease

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"time"
)

// ErrNotHeld is returned by Check when this holder does not hold the lease.
var ErrNotHeld = errors.New("lease: not held")

// Options configure a Lease.
type Options struct {
	// TTL is how long the lease lasts without renewal. Default 30 seconds.
	// A crashed holder's work resumes elsewhere after at most this long.
	TTL time.Duration
	// Holder names this process in the row. Default the host name (in a
	// container, its ID) and a random suffix, unique to each Lease.
	Holder string
	// Log receives acquisitions, losses and errors. Default slog.Default().
	Log *slog.Logger
}

// Lease is one named lease as seen by one holder.
type Lease struct {
	db     *sql.DB
	name   string
	holder string
	ttl    time.Duration
	log    *slog.Logger
	now    func() time.Time
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// New returns the lease called name, creating kit_leases if needed.
func New(ctx context.Context, db *sql.DB, name string, o Options) (*Lease, error) {
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("lease: name %q must be lower-case letters, digits, dots, dashes and underscores", name)
	}
	if o.TTL == 0 {
		o.TTL = 30 * time.Second
	}
	if o.TTL < 30*time.Millisecond {
		return nil, fmt.Errorf("lease: TTL %v is too short", o.TTL)
	}
	if o.Holder == "" {
		o.Holder = defaultHolder()
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_leases (
		name TEXT PRIMARY KEY,
		holder TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		acquired_at INTEGER NOT NULL)`); err != nil {
		return nil, err
	}
	return &Lease{db: db, name: name, holder: o.Holder, ttl: o.TTL, log: o.Log.With("lease", name), now: time.Now}, nil
}

func defaultHolder() string {
	host, _ := os.Hostname()
	if len(host) > 32 {
		host = host[:32]
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return host + "-" + hex.EncodeToString(b)
}

// Holder returns this holder's name.
func (l *Lease) Holder() string { return l.holder }

// TryAcquire takes the lease if it is free or has expired, or renews it if
// this holder already has it. It reports whether this holder now holds it.
// It is one statement, so two processes calling it at once cannot both
// succeed.
func (l *Lease) TryAcquire(ctx context.Context) (bool, error) {
	now := l.now().UnixMilli()
	res, err := l.db.ExecContext(ctx, `INSERT INTO kit_leases(name, holder, expires_at, acquired_at)
		VALUES (?1, ?2, ?3, ?4)
		ON CONFLICT(name) DO UPDATE SET
			holder = excluded.holder,
			expires_at = excluded.expires_at,
			acquired_at = CASE WHEN kit_leases.holder = excluded.holder
				THEN kit_leases.acquired_at ELSE excluded.acquired_at END
		WHERE kit_leases.holder = excluded.holder OR kit_leases.expires_at <= ?4`,
		l.name, l.holder, now+l.ttl.Milliseconds(), now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// Release gives the lease up if this holder has it, so the next holder
// need not wait for it to expire.
func (l *Lease) Release(ctx context.Context) error {
	_, err := l.db.ExecContext(ctx, `DELETE FROM kit_leases WHERE name = ? AND holder = ?`, l.name, l.holder)
	return err
}

// Querier is a *sql.DB, *sql.Tx or *sql.Conn.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Check returns ErrNotHeld unless this holder holds the lease and it has
// not expired. Call it with the transaction that does the work's write, so
// the check and the write are one.
func (l *Lease) Check(ctx context.Context, q Querier) error {
	var held int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM kit_leases
		WHERE name = ? AND holder = ? AND expires_at > ?`,
		l.name, l.holder, l.now().UnixMilli()).Scan(&held)
	if err != nil {
		return err
	}
	if held != 1 {
		return ErrNotHeld
	}
	return nil
}

// Run runs fn while this holder holds the lease, until ctx is done. It
// tries for the lease every third of its lifetime. Once it has the lease
// it runs fn, renewing as it goes. If a renewal fails, or a third of the
// lifetime is all that is left without one, fn's context is cancelled
// before the lease can expire, and Run waits for fn before trying again.
// When ctx is done, Run cancels fn, waits for it and releases the lease.
//
// fn should run until its context is done. If it returns early, Run keeps
// the lease until ctx is done, so that another holder does not start the
// same work.
func (l *Lease) Run(ctx context.Context, fn func(context.Context) error) error {
	every := l.ttl / 3
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		ok, err := l.TryAcquire(ctx)
		if err != nil && ctx.Err() == nil {
			l.log.Warn("could not try for the lease", "err", err)
		}
		if ok {
			l.log.Info("lease acquired", "holder", l.holder)
			l.hold(ctx, fn, t)
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := l.Release(rctx)
			cancel()
			if err != nil {
				l.log.Warn("could not release the lease; it will expire", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// hold runs fn and renews the lease until ctx is done or the lease is lost.
func (l *Lease) hold(ctx context.Context, fn func(context.Context) error, t *time.Ticker) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := fn(wctx); err != nil && !errors.Is(err, context.Canceled) {
			l.log.Error("leased work stopped", "err", err)
		}
	}()
	renewed := l.now()
	for {
		select {
		case <-ctx.Done():
			cancel()
			<-done
			return
		case <-t.C:
		}
		ok, err := l.TryAcquire(ctx)
		switch {
		case ok:
			renewed = l.now()
			continue
		case err == nil:
			l.log.Warn("lease lost to another holder")
		case l.now().Sub(renewed) < l.ttl-l.ttl/3:
			l.log.Warn("could not renew the lease; will retry", "err", err)
			continue
		default:
			l.log.Warn("could not renew the lease in time; stopping the work", "err", err)
		}
		cancel()
		<-done
		return
	}
}
