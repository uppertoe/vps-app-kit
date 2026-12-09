package teamstore

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/verified"
)

var base = fstest.MapFS{
	"0001_notes.sql": {Data: []byte(`CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL)`)},
}

func newStore(t *testing.T, mut func(*Options)) *Store {
	t.Helper()
	o := Options{DataDir: t.TempDir(), Migrations: base, Wait: 100 * time.Millisecond}
	if mut != nil {
		mut(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func as(team string) context.Context { return verified.Mark(context.Background(), team) }
func asJob(team string) context.Context {
	return verified.MarkJob(verified.Mark(context.Background(), team))
}

func put(t *testing.T, s *Store, ctx context.Context, body string) {
	t.Helper()
	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO notes(id, body) VALUES (?, ?)`, NewID(), body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func bodies(t *testing.T, s *Store, ctx context.Context) []string {
	t.Helper()
	var out []string
	err := s.Read(ctx, func(r Reader) error {
		rows, err := r.QueryContext(ctx, `SELECT body FROM notes ORDER BY body`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b string
			if err := rows.Scan(&b); err != nil {
				return err
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNoVerifiedTeamNoHandle(t *testing.T) {
	s := newStore(t, nil)
	for name, ctx := range map[string]context.Context{
		"background":   context.Background(),
		"empty team":   verified.Mark(context.Background(), ""),
		"path":         verified.Mark(context.Background(), "../x"),
		"upper case":   verified.Mark(context.Background(), "Team"),
		"number word":  verified.Mark(context.Background(), "nan"),
		"a job's none": verified.MarkJob(context.Background()),
	} {
		if err := s.Tx(ctx, func(*sql.Tx) error { return nil }); !errors.Is(err, ErrNoTeam) {
			t.Errorf("%s: Tx %v, want ErrNoTeam", name, err)
		}
		if err := s.Read(ctx, func(Reader) error { return nil }); !errors.Is(err, ErrNoTeam) {
			t.Errorf("%s: Read %v, want ErrNoTeam", name, err)
		}
		if err := s.Ensure(ctx); !errors.Is(err, ErrNoTeam) && !errors.Is(err, ErrJobCreate) {
			t.Errorf("%s: Ensure %v, want ErrNoTeam", name, err)
		}
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Errorf("a refused call left %d entries in the folder", len(ents))
	}
}

func TestOnlyEnsureCreatesAFile(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Tx(as("north"), func(*sql.Tx) error { return nil }); !errors.Is(err, ErrNoFile) {
		t.Fatalf("Tx on a team with no file: %v, want ErrNoFile", err)
	}
	if err := s.Read(asJob("north"), func(Reader) error { return nil }); !errors.Is(err, ErrNoFile) {
		t.Fatalf("a job's Read on a team with no file: %v, want ErrNoFile", err)
	}
	if err := s.Ensure(as("north")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, "north", "team.db")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", st.Mode().Perm())
	}
	if d, _ := os.Stat(filepath.Dir(path)); d.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %v, want 0700", d.Mode().Perm())
	}
	if got, _ := s.Teams(); len(got) != 1 || got[0] != "north" {
		t.Errorf("Teams %v, want [north]", got)
	}
	put(t, s, as("north"), "hello")
}

func TestEachTeamSeesOnlyItsOwnFile(t *testing.T) {
	s := newStore(t, nil)
	for _, team := range []string{"north", "south"} {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		put(t, s, as(team), "only "+team)
	}
	for _, team := range []string{"north", "south"} {
		if got := bodies(t, s, as(team)); len(got) != 1 || got[0] != "only "+team {
			t.Errorf("%s reads %v", team, got)
		}
	}
	// A job sees the same file as a request of its team.
	if got := bodies(t, s, asJob("south")); len(got) != 1 || got[0] != "only south" {
		t.Errorf("a job of south reads %v", got)
	}
}

func TestTheHandleIsNotTheDatabase(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("north")); err != nil {
		t.Fatal(err)
	}
	_ = s.Read(as("north"), func(r Reader) error {
		if _, ok := r.(interface{ SetMaxOpenConns(int) }); ok {
			t.Error("a Reader exposes the *sql.DB")
		}
		if _, ok := r.(interface{ Close() error }); ok {
			t.Error("a Reader can close the database")
		}
		return nil
	})
}

func TestATeamsFileRefusesToReachAnother(t *testing.T) {
	s := newStore(t, nil)
	for _, team := range []string{"north", "south"} {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		put(t, s, as(team), "secret of "+team)
	}
	south := filepath.Join(s.dir, "south", "team.db")
	for _, q := range []string{
		`ATTACH DATABASE '` + south + `' AS other`,
		`attach '` + south + `' as o`,
		"/* c */ ATTACH '" + south + "' AS o",
		"-- c\nATTACH '" + south + "' AS o",
		`SELECT 1; ATTACH '` + south + `' AS o`,
		`DETACH other`,
		`VACUUM INTO '/tmp/copy.db'`,
		`vacuum   main  into '/tmp/copy.db'`,
		`SELECT load_extension('x')`,
	} {
		err := s.Tx(as("north"), func(tx *sql.Tx) error {
			_, err := tx.Exec(q)
			return err
		})
		if !errors.Is(err, ErrForbiddenSQL) {
			t.Errorf("%.40q: %v, want ErrForbiddenSQL", q, err)
		}
		err = s.Read(as("north"), func(r Reader) error {
			rows, err := r.QueryContext(context.Background(), q)
			if err == nil {
				rows.Close()
			}
			return err
		})
		if !errors.Is(err, ErrForbiddenSQL) {
			t.Errorf("read %.40q: %v, want ErrForbiddenSQL", q, err)
		}
	}
	// Words inside a string, a name or a comment are not statements.
	for _, q := range []string{
		`SELECT 'attach', "detach" FROM notes`,
		`SELECT body /* attach */ FROM notes`,
		"SELECT body -- vacuum into\nFROM notes",
		`SELECT body AS attached FROM notes`,
	} {
		if forbidden(q) {
			t.Errorf("%q refused", q)
		}
	}
	if got := bodies(t, s, as("north")); len(got) != 1 || got[0] != "secret of north" {
		t.Errorf("north reads %v after the attempts", got)
	}
}

func TestAFileCopiedToAnotherTeamsFolderIsRefused(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("north")); err != nil {
		t.Fatal(err)
	}
	put(t, s, as("north"), "n")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(s.dir, "north", "team.db")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "south"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "south", "team.db"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := New(s.o)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.Read(as("south"), func(Reader) error { return nil }); !errors.Is(err, ErrWrongTeam) {
		t.Fatalf("south opening north's file: %v, want ErrWrongTeam", err)
	}
	if got := bodies(t, s2, as("north")); len(got) != 1 {
		t.Errorf("north reads %v", got)
	}
}

func TestEachFileMigratesOnItsOwn(t *testing.T) {
	data := t.TempDir()
	s1 := newStore(t, func(o *Options) { o.DataDir = data })
	for _, team := range []string{"a", "b", "c"} {
		if err := s1.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		put(t, s1, as(team), "keep "+team)
	}
	s1.Close()
	two := fstest.MapFS{
		"0001_notes.sql": base["0001_notes.sql"],
		"0002_tag.sql":   {Data: []byte(`ALTER TABLE notes ADD COLUMN tag TEXT`)},
	}
	s2 := newStore(t, func(o *Options) { o.DataDir = data; o.Migrations = two })
	if failed := s2.MigrateAll(context.Background()); len(failed) != 0 {
		t.Fatalf("MigrateAll failed: %v", failed)
	}
	for _, team := range []string{"a", "b", "c"} {
		var n int
		err := s2.Read(as(team), func(r Reader) error {
			return r.QueryRowContext(context.Background(), `SELECT count(*) FROM pragma_table_info('notes') WHERE name = 'tag'`).Scan(&n)
		})
		if err != nil || n != 1 {
			t.Errorf("%s: tag column %d, %v", team, n, err)
		}
		if got := bodies(t, s2, as(team)); len(got) != 1 || got[0] != "keep "+team {
			t.Errorf("%s lost its rows: %v", team, got)
		}
	}
}

func TestOneTeamsFailedMigrationLeavesTheOthers(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, TeamsFolder)
	s1 := newStore(t, func(o *Options) { o.DataDir = data })
	for _, team := range []string{"good", "bad"} {
		if err := s1.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		put(t, s1, as(team), "x")
	}
	s1.Close()
	// Make "bad" fail only: its notes table already has the column.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "bad", "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE notes ADD COLUMN tag TEXT`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	mig := fstest.MapFS{
		"0001_notes.sql": base["0001_notes.sql"],
		"0002_tag.sql":   {Data: []byte(`ALTER TABLE notes ADD COLUMN tag TEXT`)},
	}
	s := newStore(t, func(o *Options) { o.DataDir = data; o.Migrations = mig; o.Retry = 50 * time.Millisecond })
	failed := s.MigrateAll(context.Background())
	if len(failed) != 1 || failed["bad"] == nil {
		t.Fatalf("MigrateAll failed %v, want only bad", failed)
	}
	// The first caller's error, and every later one, is ErrBroken wrapping the cause.
	if !errors.Is(failed["bad"], ErrBroken) || !strings.Contains(failed["bad"].Error(), "duplicate column name") {
		t.Fatalf("the first failure is %v, want ErrBroken wrapping the migration's error", failed["bad"])
	}
	if got := bodies(t, s, as("good")); len(got) != 1 {
		t.Errorf("good reads %v", got)
	}
	err = s.Read(as("bad"), func(Reader) error { return nil })
	if !errors.Is(err, ErrBroken) {
		t.Fatalf("bad: %v, want ErrBroken", err)
	}
	// After the retry period the migration runs again and fails again, and the
	// caller still gets ErrBroken and not the bare migration error.
	time.Sleep(80 * time.Millisecond)
	if err := s.Read(as("bad"), func(Reader) error { return nil }); !errors.Is(err, ErrBroken) {
		t.Fatalf("bad on the retry: %v, want ErrBroken", err)
	}
	// A fix that ships later heals the team on a later open, without a restart.
	mig["0002_tag.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE IF NOT EXISTS extra (id TEXT)`)}
	time.Sleep(80 * time.Millisecond)
	if err := s.Read(as("bad"), func(Reader) error { return nil }); err != nil {
		t.Fatalf("bad after the retry period: %v", err)
	}
}

// hold keeps a handle leased until release is closed, and reports when it holds it.
func hold(s *Store, ctx context.Context, got chan<- error, release <-chan struct{}) {
	go func() {
		err := s.Read(ctx, func(Reader) error {
			got <- nil
			<-release
			return nil
		})
		if err != nil {
			got <- err
		}
	}()
}

func TestTheCapOnOpenHandles(t *testing.T) {
	s := newStore(t, func(o *Options) { o.OpenMax = 3; o.JobMax = 2 })
	teams := []string{"a", "b", "c", "d", "e"}
	for _, team := range teams {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		if n := s.Open(); n > 3 {
			t.Fatalf("%d handles open, cap 3", n)
		}
	}
	// With three held, a fourth team waits and then gives up; it is not served.
	got, release := make(chan error, 4), make(chan struct{})
	for _, team := range teams[:3] {
		hold(s, as(team), got, release)
		if err := <-got; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Read(as("d"), func(Reader) error { return nil }); !errors.Is(err, ErrBusy) {
		t.Errorf("a fourth team with three held: %v, want ErrBusy", err)
	}
	// A held team is still served, and letting one go frees a place.
	if err := s.Read(as("a"), func(Reader) error { return nil }); err != nil {
		t.Errorf("a team with its handle open: %v", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := s.Read(as("d"), func(Reader) error { return nil }); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("d never served: %v", err)
		}
	}
	if n := s.Open(); n > 3 {
		t.Errorf("%d handles open, cap 3", n)
	}
}

func TestJobsHoldOnlyTheirShareOfTheHandles(t *testing.T) {
	s := newStore(t, func(o *Options) { o.OpenMax = 4; o.JobMax = 2 })
	for _, team := range []string{"a", "b", "c", "d"} {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
	}
	got, release := make(chan error, 4), make(chan struct{})
	for _, team := range []string{"a", "b"} {
		hold(s, asJob(team), got, release)
		if err := <-got; err != nil {
			t.Fatal(err)
		}
	}
	// A third job waits for as long as its context lives, however many
	// handles are free, and is not failed with ErrBusy.
	wctx, cancel := context.WithTimeout(asJob("c"), 250*time.Millisecond)
	if err := s.Read(wctx, func(Reader) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a third job: %v, want it to wait until its context ended", err)
	}
	cancel()
	// Requests keep the rest, for the teams the jobs hold and for others.
	for _, team := range []string{"a", "c", "d"} {
		if err := s.Read(as(team), func(Reader) error { return nil }); err != nil {
			t.Errorf("a request for %s while two jobs hold handles: %v", team, err)
		}
	}
	// A second job on a handle that a job already holds takes no new share.
	if err := s.Read(asJob("a"), func(Reader) error { return nil }); err != nil {
		t.Errorf("a second job on a team a job holds: %v", err)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := s.Read(asJob("c"), func(Reader) error { return nil }); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the third job was never served: %v", err)
		}
	}
}

func TestIdleHandlesClose(t *testing.T) {
	s := newStore(t, func(o *Options) { o.Idle = 40 * time.Millisecond })
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	put(t, s, as("a"), "kept")
	deadline := time.Now().Add(2 * time.Second)
	for s.Open() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the idle handle never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := bodies(t, s, as("a")); len(got) != 1 || got[0] != "kept" {
		t.Errorf("after reopening: %v", got)
	}
	// A handle in use is never closed under its caller.
	got, release := make(chan error, 1), make(chan struct{})
	hold(s, as("a"), got, release)
	<-got
	time.Sleep(150 * time.Millisecond)
	if s.Open() != 1 {
		t.Error("a handle in use was closed")
	}
	close(release)
}

func TestManyCallersForOneTeamOpenItOnce(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := as("a")
			if i%3 == 0 {
				ctx = asJob("a")
			}
			if err := s.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO notes(id, body) VALUES (?, 'x')`, NewID())
				return err
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := bodies(t, s, as("a")); len(got) != 30 {
		t.Errorf("%d rows, want 30", len(got))
	}
	if s.Open() != 1 {
		t.Errorf("%d handles for one team", s.Open())
	}
}

func TestATransactionThatFailsRollsBack(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err := s.Tx(as("a"), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO notes(id, body) VALUES ('1', 'x')`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if got := bodies(t, s, as("a")); len(got) != 0 {
		t.Errorf("rolled-back rows remain: %v", got)
	}
}

func TestClosedStoreRefuses(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := s.Read(as("a"), func(Reader) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: %v, want ErrClosed", err)
	}
}

func TestTeamsIgnoresStrays(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("real")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Upper/team.db", "empty/", "file"} {
		full := filepath.Join(s.dir, p)
		if strings.HasSuffix(p, "/") {
			os.MkdirAll(full, 0o700)
		} else {
			os.MkdirAll(filepath.Dir(full), 0o700)
			os.WriteFile(full, nil, 0o600)
		}
	}
	got, err := s.Teams()
	if err != nil || len(got) != 1 || got[0] != "real" {
		t.Errorf("Teams %v, %v, want [real]", got, err)
	}
	_ = fs.ErrNotExist
}

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	prev := ""
	for range 2000 {
		id := NewID()
		if len(id) != 26 || strings.Trim(id, crockford) != "" {
			t.Fatalf("bad id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate %q", id)
		}
		seen[id] = true
		if id[:10] < prev {
			t.Fatalf("time part went backwards: %q after %q", id[:10], prev)
		}
		prev = id[:10]
	}
}

func TestNestedCallsAreRefusedNotHung(t *testing.T) {
	s := newStore(t, func(o *Options) { o.Wait = 5 * time.Second })
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	ctx := as("a")
	derived, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Read inside Tx, with the same context and with one derived from it.
		for _, c := range []context.Context{ctx, derived} {
			err := s.Tx(ctx, func(*sql.Tx) error {
				return s.Read(c, func(Reader) error { return nil })
			})
			if !errors.Is(err, ErrNested) || !strings.Contains(err.Error(), "one Tx or Read at a time for each request") || !strings.Contains(err.Error(), "parallel queries inside one Read") {
				t.Errorf("Read inside Tx: %v, want ErrNested saying to use the outer handle", err)
			}
			err = s.Read(ctx, func(Reader) error {
				return s.Tx(c, func(*sql.Tx) error { return nil })
			})
			if !errors.Is(err, ErrNested) {
				t.Errorf("Tx inside Read: %v, want ErrNested", err)
			}
		}
		// Nothing is left held: the store serves the team, and closes it when idle.
		put(t, s, ctx, "after")
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a nested call hung")
	}
	// A different request of the same team is not nested.
	got, release := make(chan error, 1), make(chan struct{})
	hold(s, as("a"), got, release)
	<-got
	if err := s.Read(as("a"), func(Reader) error { return nil }); err != nil {
		t.Errorf("a second request while the first holds the handle: %v", err)
	}
	close(release)
}

func TestAJobCannotCreateAFile(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(asJob("ghost")); !errors.Is(err, ErrJobCreate) {
		t.Fatalf("Ensure from a job: %v, want ErrJobCreate", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "ghost")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a job's Ensure left a folder: %v", err)
	}
	if got, _ := s.Teams(); len(got) != 0 {
		t.Errorf("Teams %v", got)
	}
}

func TestTheTeamFolderIsFixedInTheDataDirectory(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "app.db"), []byte("the app"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStore(t, func(o *Options) { o.DataDir = data })
	// A team may be called snapshot, or anything else the data directory holds.
	for _, team := range []string{"snapshot", "app"} {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(data, "app.db")); string(b) != "the app" {
		t.Errorf("app.db changed: %q", b)
	}
	for _, team := range []string{"snapshot", "app"} {
		if _, err := os.Stat(filepath.Join(data, TeamsFolder, team, "team.db")); err != nil {
			t.Errorf("%s: %v", team, err)
		}
	}
	if _, err := New(Options{}); err == nil {
		t.Error("New accepted no data directory")
	}
}

func TestALinkInPlaceOfATeamsFileIsRefused(t *testing.T) {
	data := t.TempDir()
	s := newStore(t, func(o *Options) { o.DataDir = data })
	if err := s.Ensure(as("real")); err != nil {
		t.Fatal(err)
	}
	// A link to another database, such as the app's own, must not be adopted.
	other := filepath.Join(data, "app.db")
	db, err := sql.Open("sqlite", "file:"+other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE secrets (v TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := os.MkdirAll(filepath.Join(s.dir, "linked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(s.dir, "linked", "team.db")); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(as("linked"), func(Reader) error { return nil }); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a linked file: %v, want ErrNotRegular", err)
	}
	if err := s.Ensure(as("linked")); !errors.Is(err, ErrNotRegular) {
		t.Errorf("Ensure on a linked file: %v, want ErrNotRegular", err)
	}
	// A link in place of the folder.
	if err := os.Symlink(filepath.Join(s.dir, "real"), filepath.Join(s.dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(as("alias"), func(Reader) error { return nil }); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a linked folder: %v, want ErrNotRegular", err)
	}
	if got, _ := s.Teams(); len(got) != 1 || got[0] != "real" {
		t.Errorf("Teams %v, want [real]", got)
	}
}

func TestAFileNamesExactlyOneTeam(t *testing.T) {
	s := newStore(t, nil)
	if err := s.Ensure(as("a")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(s.dir, "a", "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kit_team(team, created_at) VALUES ('b', 'now')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s2, err := New(s.o)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.Read(as("a"), func(Reader) error { return nil }); !errors.Is(err, ErrWrongTeam) {
		t.Errorf("a file naming two teams: %v, want ErrWrongTeam", err)
	}
}

func TestTwoStoresCreatingOneFileWriteOneName(t *testing.T) {
	data := t.TempDir()
	var stores []*Store
	for range 4 {
		stores = append(stores, newStore(t, func(o *Options) { o.DataDir = data }))
	}
	var wg sync.WaitGroup
	for _, st := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := st.Ensure(as("shared")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	if err := stores[0].Read(as("shared"), func(r Reader) error {
		return r.QueryRowContext(context.Background(), `SELECT count(*) FROM kit_team`).Scan(&n)
	}); err != nil || n != 1 {
		t.Errorf("%d team rows, %v", n, err)
	}
}

func TestEnsureRefusesBeyondMaxTeams(t *testing.T) {
	dir := t.TempDir()
	open := func(max int) *Store {
		s, err := New(Options{DataDir: dir, MaxTeams: max})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	ctx := func(team string) context.Context { return verified.Mark(context.Background(), team) }
	s := open(2)
	for _, team := range []string{"ws-a", "ws-b"} {
		if err := s.Ensure(ctx(team)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Ensure(ctx("ws-c")); !errors.Is(err, ErrTooManyTeams) {
		t.Fatalf("third team: %v", err)
	}
	if teams, _ := s.Teams(); len(teams) != 2 {
		t.Errorf("teams %v, want two", teams)
	}
	// An existing team is still served, and the count survives a restart.
	if err := s.Ensure(ctx("ws-a")); err != nil {
		t.Errorf("existing team: %v", err)
	}
	s.Close()
	if err := open(2).Ensure(ctx("ws-c")); !errors.Is(err, ErrTooManyTeams) {
		t.Errorf("after restart: %v", err)
	}
	if err := open(3).Ensure(ctx("ws-c")); err != nil {
		t.Errorf("with the limit raised: %v", err)
	}
	t.Setenv("KIT_TEAM_MAX", "7")
	if s, _ := New(Options{DataDir: t.TempDir()}); s.o.MaxTeams != 7 {
		t.Errorf("KIT_TEAM_MAX not read: %d", s.o.MaxTeams)
	}
}
