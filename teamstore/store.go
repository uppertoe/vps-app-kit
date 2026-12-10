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
	"strconv"
	"strings"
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
	// ErrNested means the request or job already holds its team's handle:
	// Tx or Read was called while another Tx or Read of the same request or
	// job was running, whether from inside it or from another goroutine. A
	// team's file has one connection, so the inner call would wait for ever.
	// Make one Tx or Read at a time for each request, and run parallel
	// queries inside a single Read. Overlap is refused by timing, so a test
	// that happens not to overlap can pass where production fails.
	ErrNested = errors.New("teamstore: a Tx or Read is already running for this request or job, whether nested or from another goroutine; make one Tx or Read at a time for each request, and run parallel queries inside one Read, using the transaction or Reader the outer call gave you")
	// ErrJobCreate means a job asked for its team's file to be created. Only
	// the router creates a file, from a verified request.
	ErrJobCreate = errors.New("teamstore: a job cannot create a team's file")
	// ErrTooManyTeams means Ensure refused to create a file because the store
	// already holds the most that Options.MaxTeams allows.
	ErrTooManyTeams = errors.New("teamstore: the store already holds the most team files it is allowed, so no new team's file is created")
	// ErrNotRegular means the team's folder or file is a link or something
	// other than a plain folder and file.
	ErrNotRegular = errors.New("teamstore: the team's folder or file is not a plain folder and file")
	// ErrClosed means the store has been closed.
	ErrClosed = errors.New("teamstore: the store is closed")
)

// Options configure a Store.
type Options struct {
	// DataDir is the app's data directory. The team folders are under its
	// teams folder, <DataDir>/teams, which is fixed so that no team's name
	// can collide with anything else kept in the data directory. It is made
	// if it is missing.
	DataDir string
	// Migrations holds the team migrations, numbered as sqlitex.Migrate
	// reads them. Nil means none.
	Migrations fs.FS
	// MaxTeams is the most team files Ensure will create. Default 1000, or
	// the number in the environment variable KIT_TEAM_MAX when that is set.
	// The files already present are counted whenever a new one is asked for,
	// so the limit holds across restarts.
	MaxTeams int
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

// DataDir is the data directory the store was made with.
func (s *Store) DataDir() string { return s.o.DataDir }

// Store opens, caches and closes the team files in one folder.
type Store struct {
	observer       queryObserver
	retired        sqlitex.LoadTotals // guarded by mu
	finishing      []*sql.DB          // retired handles that still have driver work in flight, bounded by OpenMax
	loadIncomplete bool               // a final cumulative measurement was unavailable
	createMu       sync.Mutex
	o              Options
	dir            string

	mu      sync.Mutex
	handles map[string]*handle
	opening map[string]*opening
	broken  map[string]broken
	// dead holds the tombstoned teams.
	dead map[string]bool
	// tombstoned asks the shared database, and is nil until the policy sets it.
	tombstoned func(ctx context.Context, team string) (bool, error)
	changed    chan struct{}
	closed     bool
	// inCall holds the token of each request or job that holds a handle.
	inCall map[any]struct{}
	stop   chan struct{}
	done   chan struct{}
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
	if o.DataDir == "" {
		return nil, errors.New("teamstore: Options.DataDir is empty")
	}
	if o.MaxTeams <= 0 {
		o.MaxTeams = 1000
		if n, err := strconv.Atoi(os.Getenv("KIT_TEAM_MAX")); err == nil && n > 0 {
			o.MaxTeams = n
		}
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
	dir := filepath.Join(o.DataDir, TeamsFolder)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{o: o, dir: dir, inCall: map[any]struct{}{}, handles: map[string]*handle{}, opening: map[string]*opening{}, broken: map[string]broken{},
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
	s.finishing = nil
	s.observer.invalidate("")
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
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() || !gateway.ValidTeam(e.Name()) {
			continue
		}
		if st, err := os.Lstat(filepath.Join(s.dir, e.Name(), fileName)); err == nil && st.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// TeamsFolder is the folder in the data directory that holds the team folders.
const (
	TeamsFolder = "teams"
	fileName    = "team.db"
)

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
	if verified.IsJob(ctx) {
		return ErrJobCreate
	}
	if team, ok := verified.Team(ctx); ok {
		s.mu.Lock()
		dead := s.dead[team]
		s.mu.Unlock()
		if dead {
			return ErrTombstoned
		}
		if _, err := os.Lstat(filepath.Join(s.dir, team, fileName)); errors.Is(err, fs.ErrNotExist) {
			// A file is about to be made: count the files, and make this one
			// under the same lock, so that two new teams cannot both pass.
			s.createMu.Lock()
			defer s.createMu.Unlock()
			s.mu.Lock()
			check := s.tombstoned
			s.mu.Unlock()
			if check != nil {
				gone, err := check(ctx, team)
				if err != nil {
					return err
				}
				if gone {
					s.mu.Lock()
					if s.dead == nil {
						s.dead = map[string]bool{}
					}
					s.dead[team] = true
					s.mu.Unlock()
					return ErrTombstoned
				}
			}
			if teams, terr := s.Teams(); terr == nil && len(teams) >= s.o.MaxTeams {
				s.o.Log.Error("a new team's file was refused because the limit is reached", "team", team, "limit", s.o.MaxTeams, "files", len(teams))
				return ErrTooManyTeams
			}
		}
	}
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
	token := verified.Token(ctx)
	// A request waits a short while and is then refused. A job waits for its
	// share of the handles for as long as its context lives, since failing it
	// would only queue it again.
	var timeout <-chan time.Time
	if !job {
		timer := time.NewTimer(s.o.Wait)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, nil, ErrClosed
		}
		if _, nested := s.inCall[token]; nested {
			s.mu.Unlock()
			return nil, nil, ErrNested
		}
		if s.dead[team] {
			s.mu.Unlock()
			return nil, nil, ErrTombstoned
		}
		if b, bad := s.broken[team]; bad {
			if time.Now().Before(b.until) {
				s.mu.Unlock()
				return nil, nil, fmt.Errorf("%w: %w", ErrBroken, b.err)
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
			s.lease(h, job, token)
			s.mu.Unlock()
			return h, s.releaser(h, job, token), nil
		case s.opening[team] != nil:
			wait = s.opening[team].done
		case job && s.jobHeld() >= s.o.JobMax:
			// wait for a job to let go
		default:
			var victim *handle
			if len(s.handles)+len(s.opening) >= s.o.OpenMax {
				if victim = s.evictOne(); victim == nil {
					break // every handle is in use
				}
			}
			op := &opening{job: job, done: make(chan struct{})}
			s.opening[team] = op
			s.mu.Unlock()
			if victim != nil {
				_ = victim.db.Close() // outside the lock: closing checkpoints the WAL
			}
			h, err := s.openFile(ctx, team, create)
			s.mu.Lock()
			delete(s.opening, team)
			close(op.done)
			if err != nil {
				if errors.Is(err, errMigrate) {
					// Every caller of a team whose migration failed gets
					// ErrBroken, the first one and the ones refused during
					// the retry period alike, each wrapping the cause.
					s.broken[team] = broken{until: time.Now().Add(s.o.Retry), err: err}
					if analyzingTestQueries(ctx) {
						s.o.Log.Error("query observation: team database unavailable for analysis")
					} else {
						s.o.Log.Error("team migration failed", "team", team, "err", err)
					}
					err = fmt.Errorf("%w: %w", ErrBroken, err)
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
			s.lease(h, job, token)
			s.broadcast()
			s.mu.Unlock()
			return h, s.releaser(h, job, token), nil
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-timeout:
			return nil, nil, ErrBusy
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (s *Store) lease(h *handle, job bool, token any) {
	if token != nil {
		s.inCall[token] = struct{}{}
	}
	if job {
		h.jobLease++
	} else {
		h.reqLease++
	}
	h.last = time.Now()
}

func (s *Store) releaser(h *handle, job bool, token any) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.inCall, token)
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

// evictOne removes the least recently used handle that nothing holds and
// returns it for the caller to close once s.mu is released, or nil when every
// handle is in use. The caller holds s.mu.
func (s *Store) evictOne() *handle {
	var lru *handle
	for _, h := range s.handles {
		if h.idle() && (lru == nil || h.last.Before(lru.last)) {
			lru = h
		}
	}
	if lru != nil {
		s.retire(lru)
	}
	return lru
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
	var shut []*handle
	for _, h := range s.handles {
		if h.idle() && h.last.Before(cut) {
			s.retire(h)
			shut = append(shut, h)
		}
	}
	s.broadcast()
	s.mu.Unlock()
	for _, h := range shut {
		_ = h.db.Close()
	}
}

var errMigrate = errors.New("migrate")

// openFile opens, identifies and migrates the team's file, creating it only
// when create is set.
func (s *Store) openFile(ctx context.Context, team string, create bool) (*handle, error) {
	folder := filepath.Join(s.dir, team)
	path := filepath.Join(folder, fileName)
	// A link in either place could point at another database, such as the
	// app's own, which a file named for a team would then adopt.
	switch st, err := os.Lstat(folder); {
	case err == nil && !st.IsDir():
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, folder)
	case errors.Is(err, fs.ErrNotExist):
		if !create {
			return nil, ErrNoFile
		}
		if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	case err != nil:
		return nil, err
	}
	switch st, err := os.Lstat(path); {
	case err == nil && !st.Mode().IsRegular():
		return nil, fmt.Errorf("%w: %s", ErrNotRegular, path)
	case errors.Is(err, fs.ErrNotExist):
		if !create {
			return nil, ErrNoFile
		}
	case err != nil:
		return nil, err
	}
	var db *sql.DB
	var err error
	// Two processes making the same new file at once (the old and the new
	// release in a deploy) can find it locked while one switches it to WAL.
	for try := 0; try < 10; try++ {
		db, err = sqlitex.OpenWith(path, func(d driver.Driver) driver.Driver { return guardDriver{d} })
		if err != nil {
			// OpenWith may have issued SQL before returning no handle. Do not
			// describe a later cumulative sum as complete, including on retry.
			s.mu.Lock()
			s.loadIncomplete = true
			s.mu.Unlock()
		}
		if err == nil || !strings.Contains(err.Error(), "database is locked") {
			break
		}
		if analyzingTestQueries(ctx) {
			s.o.Log.Warn("query observation: retrying team database for analysis")
		} else {
			s.o.Log.Warn("team file open retried", "team", team, "try", try+1, "err", err)
		}
		select {
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	if err := s.identify(ctx, db, team); err != nil {
		s.closeUnpublished(db)
		return nil, err
	}
	if s.o.Migrations != nil {
		if err := sqlitex.Migrate(ctx, db, s.o.Migrations); err != nil {
			s.closeUnpublished(db)
			return nil, fmt.Errorf("%w: %w", errMigrate, err)
		}
	}
	h := &handle{team: team, db: db, last: time.Now()}
	if err := s.observer.bind(h); err != nil {
		s.closeUnpublished(db)
		return nil, err
	}
	return h, nil
}

// identify writes the team's name into a new file and refuses a file that
// names another team, or more than one. It runs in one immediate transaction,
// so that two processes opening a new file cannot both write a name.
func (s *Store) identify(ctx context.Context, db *sql.DB, team string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_team (
		team TEXT PRIMARY KEY, created_at TEXT NOT NULL)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT team FROM kit_team`)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	switch {
	case len(names) > 1:
		return fmt.Errorf("%w: %q holds %d team names", ErrWrongTeam, team, len(names))
	case len(names) == 1 && names[0] != team:
		return fmt.Errorf("%w: %q holds %q", ErrWrongTeam, team, names[0])
	case len(names) == 0:
		if _, err := tx.ExecContext(ctx, `INSERT INTO kit_team(team, created_at) VALUES (?, ?)`, team, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
