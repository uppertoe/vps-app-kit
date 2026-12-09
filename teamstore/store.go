// Package teamstore keeps each team's records in a SQLite file of its own and
// hands a request or a job the handle of its own team's file and no other.
//
// There is no function here that takes a team identifier. Tx and Read read
// the team from the context, where only the router and the job queue can put
// one (package internal/verified), so code in an app cannot name another
// team's file, and a context that carries no verified team gets ErrNoTeam.
// The handle a function receives is a transaction or a Reader, never the
// *sql.DB, so it cannot be kept past the call, and the connection refuses
// ATTACH, so that a statement cannot reach a second file through the first.
//
// This guards an honest but mistaken author. An author who opens another
// file by its path is contained by the server, not by this package.
//
// Layout, with Options.Dir the app's data directory or a folder in it:
//
//	<Dir>/<team>/team.db      one team's records, with its WAL beside it
//
// Each file holds a kit_team table naming its team, so a file copied into
// the wrong folder is refused, and a kit_migrations table, so each file
// migrates on its own.
package teamstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Errors a caller may test with errors.Is.
var (
	// ErrNoTeam means the context carries no verified team.
	ErrNoTeam = errors.New("teamstore: the context carries no verified team")
	// ErrNoFile means the team's file does not exist, and only the router
	// creates one, through Ensure.
	ErrNoFile = errors.New("teamstore: the team has no file")
	// ErrWrongTeam means the file in a team's folder names another team.
	ErrWrongTeam = errors.New("teamstore: the file in the team's folder belongs to another team")
	// ErrBroken means the team's last migration failed and the store is not
	// yet trying again.
	ErrBroken = errors.New("teamstore: the team's migration failed")
	// ErrBusy means every handle that the caller may use was in use for
	// longer than Options.Wait.
	ErrBusy = errors.New("teamstore: every handle was busy")
	// ErrClosed means the store has been closed.
	ErrClosed = errors.New("teamstore: the store is closed")
)

// Options configure a Store.
type Options struct {
	// Dir holds one folder for each team. It is made if it is missing.
	Dir string
	// Migrations holds the team migrations, numbered as sqlitex.Migrate
	// reads them. Nil means none.
	Migrations fs.FS
	// OpenMax is the most handles open at once. Default 16.
	OpenMax int
	// JobMax is the most handles that running jobs may hold between them, so
	// that a sweep of every team cannot leave a request waiting. Default half
	// of OpenMax, and at least one.
	JobMax int
	// Idle is how long a handle may go unused before it is closed. Default
	// five minutes.
	Idle time.Duration
	// Wait is how long a caller waits for a handle when every one it may use
	// is in use. Default two seconds.
	Wait time.Duration
	// Retry is how long a team whose migration failed is refused before the
	// store tries it again. Default one minute.
	Retry time.Duration
	// Log receives one line for a refused open and each migration failure.
	Log *slog.Logger
}

// Store opens, caches and closes the team files in one folder.
type Store struct {
	o Options

	mu      sync.Mutex
	handles map[string]*handle
	opening map[string]*opening
	broken  map[string]broken
	changed chan struct{}
	closed  bool
	stop    chan struct{}
	done    chan struct{}
}

type handle struct {
	team     string
	db       *sql.DB
	reqLease int
	jobLease int
	last     time.Time
}

func (h *handle) idle() bool { return h.reqLease == 0 && h.jobLease == 0 }

type opening struct {
	job  bool
	done chan struct{}
}

type broken struct {
	until time.Time
	err   error
}

// New returns a Store over opts.Dir and starts the closer of idle handles.
func New(o Options) (*Store, error) {
	if o.Dir == "" {
		return nil, errors.New("teamstore: Options.Dir is empty")
	}
	if o.OpenMax <= 0 {
		o.OpenMax = 16
	}
	if o.JobMax <= 0 {
		o.JobMax = max(1, o.OpenMax/2)
	}
	o.JobMax = min(o.JobMax, o.OpenMax)
	if o.Idle <= 0 {
		o.Idle = 5 * time.Minute
	}
	if o.Wait <= 0 {
		o.Wait = 2 * time.Second
	}
	if o.Retry <= 0 {
		o.Retry = time.Minute
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{o: o, handles: map[string]*handle{}, opening: map[string]*opening{}, broken: map[string]broken{},
		changed: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	go s.closeIdle()
	return s, nil
}

// Close stops the closer and closes every handle. Calls in flight finish
// first only if they hold no lease; callers should stop using the store
// before closing it.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	hs := s.handles
	s.handles = map[string]*handle{}
	s.broadcast()
	s.mu.Unlock()
	close(s.stop)
	<-s.done
	var errs []error
	for _, h := range hs {
		errs = append(errs, h.db.Close())
	}
	return errors.Join(errs...)
}

// Open returns how many handles are open.
func (s *Store) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.handles)
}

// Teams lists the teams that have a file, sorted. It reads the folder and
// opens nothing, and it names no record.
func (s *Store) Teams() ([]string, error) {
	ents, err := os.ReadDir(s.o.Dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() || !gateway.ValidTeam(e.Name()) {
			continue
		}
		if st, err := os.Stat(filepath.Join(s.o.Dir, e.Name(), fileName)); err == nil && st.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

const fileName = "team.db"

// Reader is the part of a handle that a read-only function uses. It is not
// the *sql.DB, so it cannot be kept or asked for another connection.
type Reader interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type reader struct{ db *sql.DB }

func (r reader) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	return r.db.QueryContext(ctx, q, a...)
}
func (r reader) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	return r.db.QueryRowContext(ctx, q, a...)
}

// Tx runs fn in a transaction on the file of the team that ctx carries, and
// commits when fn returns nil. The handle is held for the length of the call.
func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	h, release, err := s.acquire(ctx, false)
	if err != nil {
		return err
	}
	defer release()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Read runs fn against the file of the team that ctx carries.
func (s *Store) Read(ctx context.Context, fn func(Reader) error) error {
	h, release, err := s.acquire(ctx, false)
	if err != nil {
		return err
	}
	defer release()
	return fn(reader{h.db})
}

// Ensure creates the file of the team that ctx carries when it does not
// exist, and migrates it. It is for the router, which calls it once the
// signed claim is verified; it can only ever create the verified team's own
// file. A job never calls it, so a job whose team has gone fails with
// ErrNoFile and does not bring the file back.
func (s *Store) Ensure(ctx context.Context) error {
	_, release, err := s.acquire(ctx, true)
	if err != nil {
		return err
	}
	release()
	return nil
}

// MigrateAll opens each existing file once, so that every file is migrated,
// with at most four open at a time. It returns the teams whose file could
// not be opened and migrated, each with its error, and never stops at the
// first.
func (s *Store) MigrateAll(ctx context.Context) map[string]error {
	teams, err := s.Teams()
	failed := map[string]error{}
	if err != nil {
		failed[""] = err
		return failed
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, t := range teams {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			tctx := verified.Mark(ctx, t)
			if _, release, err := s.acquire(tctx, false); err != nil {
				mu.Lock()
				failed[t] = err
				mu.Unlock()
			} else {
				release()
			}
		}()
	}
	wg.Wait()
	return failed
}

func (s *Store) broadcast() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// jobHeld counts the handles that running jobs hold or are opening. The
// caller holds s.mu.
func (s *Store) jobHeld() int {
	n := 0
	for _, h := range s.handles {
		if h.jobLease > 0 {
			n++
		}
	}
	for _, o := range s.opening {
		if o.job {
			n++
		}
	}
	return n
}

// acquire leases the handle of the context's team, opening it when needed.
func (s *Store) acquire(ctx context.Context, create bool) (*handle, func(), error) {
	team, ok := verified.Team(ctx)
	if !ok || !gateway.ValidTeam(team) {
		return nil, nil, ErrNoTeam
	}
	job := verified.IsJob(ctx)
	timer := time.NewTimer(s.o.Wait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, nil, ErrClosed
		}
		if b, bad := s.broken[team]; bad {
			if time.Now().Before(b.until) {
				s.mu.Unlock()
				return nil, nil, fmt.Errorf("%w: %v", ErrBroken, b.err)
			}
			delete(s.broken, team)
		}
		wait := s.changed
		h := s.handles[team]
		switch {
		case h != nil:
			if job && h.jobLease == 0 && s.jobHeld() >= s.o.JobMax {
				break // wait for a job to let go
			}
			s.lease(h, job)
			s.mu.Unlock()
			return h, s.releaser(h, job), nil
		case s.opening[team] != nil:
			wait = s.opening[team].done
		case job && s.jobHeld() >= s.o.JobMax:
			// wait for a job to let go
		default:
			if len(s.handles)+len(s.opening) >= s.o.OpenMax && !s.evictOne() {
				break // every handle is in use
			}
			op := &opening{job: job, done: make(chan struct{})}
			s.opening[team] = op
			s.mu.Unlock()
			h, err := s.openFile(ctx, team, create)
			s.mu.Lock()
			delete(s.opening, team)
			close(op.done)
			if err != nil {
				if errors.Is(err, errMigrate) {
					s.broken[team] = broken{until: time.Now().Add(s.o.Retry), err: err}
					s.o.Log.Error("team migration failed", "team", team, "err", err)
				}
				s.broadcast()
				s.mu.Unlock()
				return nil, nil, err
			}
			if s.closed {
				s.mu.Unlock()
				_ = h.db.Close()
				return nil, nil, ErrClosed
			}
			s.handles[team] = h
			s.lease(h, job)
			s.broadcast()
			s.mu.Unlock()
			return h, s.releaser(h, job), nil
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-timer.C:
			return nil, nil, ErrBusy
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (s *Store) lease(h *handle, job bool) {
	if job {
		h.jobLease++
	} else {
		h.reqLease++
	}
	h.last = time.Now()
}

func (s *Store) releaser(h *handle, job bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if job {
				h.jobLease--
			} else {
				h.reqLease--
			}
			h.last = time.Now()
			s.broadcast()
			s.mu.Unlock()
		})
	}
}

// evictOne closes the least recently used handle that nothing holds, and
// reports whether it found one. The caller holds s.mu.
func (s *Store) evictOne() bool {
	var lru *handle
	for _, h := range s.handles {
		if h.idle() && (lru == nil || h.last.Before(lru.last)) {
			lru = h
		}
	}
	if lru == nil {
		return false
	}
	delete(s.handles, lru.team)
	_ = lru.db.Close()
	return true
}

// closeIdle closes each handle that has gone unused for Options.Idle.
func (s *Store) closeIdle() {
	defer close(s.done)
	every := max(s.o.Idle/2, time.Millisecond)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-t.C:
			s.closeIdleBefore(now.Add(-s.o.Idle))
		}
	}
}

func (s *Store) closeIdleBefore(cut time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for team, h := range s.handles {
		if h.idle() && h.last.Before(cut) {
			delete(s.handles, team)
			_ = h.db.Close()
		}
	}
	s.broadcast()
}

var errMigrate = errors.New("migrate")

// openFile opens, identifies and migrates the team's file, creating it only
// when create is set.
func (s *Store) openFile(ctx context.Context, team string, create bool) (*handle, error) {
	path := filepath.Join(s.o.Dir, team, fileName)
	if st, err := os.Stat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if !create {
			return nil, ErrNoFile
		}
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("teamstore: %s is not a regular file", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sqlitex.OpenWith(path, func(d driver.Driver) driver.Driver { return guardDriver{d} })
	if err != nil {
		return nil, err
	}
	if err := s.identify(ctx, db, team); err != nil {
		_ = db.Close()
		return nil, err
	}
	if s.o.Migrations != nil {
		if err := sqlitex.Migrate(ctx, db, s.o.Migrations); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("%w: %w", errMigrate, err)
		}
	}
	return &handle{team: team, db: db, last: time.Now()}, nil
}

// identify writes the team's name into a new file and refuses a file that
// names another team.
func (s *Store) identify(ctx context.Context, db *sql.DB, team string) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_team (
		team TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		return err
	}
	var got string
	switch err := db.QueryRowContext(ctx, `SELECT team FROM kit_team`).Scan(&got); {
	case errors.Is(err, sql.ErrNoRows):
		_, err := db.ExecContext(ctx, `INSERT INTO kit_team(team, created_at) VALUES (?, ?)`, team, time.Now().UTC().Format(time.RFC3339))
		return err
	case err != nil:
		return err
	case got != team:
		return fmt.Errorf("%w: %q holds %q", ErrWrongTeam, team, got)
	}
	return nil
}
