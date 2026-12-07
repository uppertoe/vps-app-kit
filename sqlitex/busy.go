package sqlitex

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"modernc.org/sqlite"
)

// IsBusy reports whether err, or an error it wraps, is SQLite's
// SQLITE_BUSY: another process held the write lock for longer than the busy
// timeout.
func IsBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == busyCode
}

// busyCode is SQLITE_BUSY. The extended codes, such as SQLITE_BUSY_SNAPSHOT,
// share its low byte.
const busyCode = 5

// retryAttempts is how many times RetryBusy runs fn at most. With the busy
// timeout, a request waits at most about 20 seconds before it gives up.
const retryAttempts = 4

// RetryBusy runs fn, and runs it again while it fails with SQLITE_BUSY, up
// to four times in all, waiting a little longer each time. It returns fn's
// last error, or ctx's error once ctx is done. Any other error, such as a
// conflict the app reports to the person, is returned at once.
//
// fn must begin, do and commit the whole transaction, so that a retry
// starts again from nothing: a transaction that failed with SQLITE_BUSY has
// written nothing.
//
//	err := sqlitex.RetryBusy(ctx, func() error {
//		tx, err := db.BeginTx(ctx, nil)
//		if err != nil {
//			return err
//		}
//		defer tx.Rollback()
//		// the check, then the write
//		return tx.Commit()
//	})
func RetryBusy(ctx context.Context, fn func() error) error {
	var err error
	for i := 0; i < retryAttempts; i++ {
		if i > 0 {
			busyRetries.Add(1)
		}
		if err = fn(); err == nil || !IsBusy(err) {
			return err
		}
		if i == retryAttempts-1 {
			break
		}
		// 50, 100 and 200 ms, each with up to half again at random, so
		// that two waiting processes do not try again in step.
		wait := time.Duration(50<<i) * time.Millisecond
		wait += rand.N(wait / 2)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	return err
}
