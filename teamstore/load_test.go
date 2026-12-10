package teamstore

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func TestLoadTotalsSurviveHandleRetirement(t *testing.T) {
	s := newStore(t, func(o *Options) { o.OpenMax = 1 })
	var want int64
	for _, team := range []string{"tenant-a", "tenant-b", "tenant-a"} {
		if err := s.Ensure(as(team)); err != nil {
			t.Fatal(err)
		}
		before, ok := s.LoadTotals()
		if !ok {
			t.Fatal("expected live totals")
		}
		put(t, s, as(team), "fixture")
		after, ok := s.LoadTotals()
		if !ok || after.Statements != before.Statements+1 {
			t.Fatalf("one insert: %+v => %+v", before, after)
		}
		// Include the actual SQLite work from opening and migrating each
		// handle. The live handle has never previously contributed to want.
		handle, ok := sqlitex.ReadLoadTotals(s.handles[team].db)
		if !ok {
			t.Fatal("expected instrumented handle")
		}
		want += handle.Statements
		if after.Statements != want {
			t.Fatalf("retired+live %d, want %d", after.Statements, want)
		}
	}
	s.closeIdleBefore(time.Now().Add(time.Hour))
	idle, ok := s.LoadTotals()
	if !ok || s.Open() != 0 || idle.Statements != want {
		t.Fatalf("idle retirement lost counted work: %+v", idle)
	}
	if err := s.Ensure(as("tenant-a")); err != nil {
		t.Fatal(err)
	}
	before, _ := s.LoadTotals()
	if err := s.Remove(verified.LifecycleKey, t.Context(), "tenant-a"); err != nil {
		t.Fatal(err)
	}
	removed, ok := s.LoadTotals()
	if !ok || removed != before {
		t.Fatalf("remove changed totals: %+v => %+v", before, removed)
	}
}

func TestLoadTotalsWithConcurrentRotation(t *testing.T) {
	s := newStore(t, func(o *Options) { o.OpenMax = 1 })
	done := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		var previous int64
		for {
			select {
			case <-done:
				return
			default:
			}
			if got, ok := s.LoadTotals(); ok {
				if got.Statements < previous {
					t.Errorf("total fell from %d to %d", previous, got.Statements)
					return
				}
				previous = got.Statements
			}
		}
	}()
	defer func() { close(done); readers.Wait() }()
	for i := 0; i < 20; i++ {
		ctx := as([]string{"tenant-a", "tenant-b"}[i%2])
		if err := s.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		put(t, s, ctx, "one")
	}
}

type blockingMigrations struct {
	fs.FS
	started, resume chan struct{}
	once            sync.Once
}

func (m *blockingMigrations) Open(name string) (fs.File, error) {
	m.once.Do(func() { close(m.started); <-m.resume })
	return m.FS.Open(name)
}

func TestLoadTotalsOpeningAndFailedMigration(t *testing.T) {
	m := &blockingMigrations{FS: fstest.MapFS{"0001_bad.sql": {Data: []byte("CREATE INDEX missing ON absent(col)")}}, started: make(chan struct{}), resume: make(chan struct{})}
	s := newStore(t, func(o *Options) { o.Migrations = m })
	done := make(chan error, 1)
	go func() { done <- s.Ensure(as("tenant-a")) }()
	<-m.started
	_, available := s.LoadTotals()
	close(m.resume)
	err := <-done
	if available || err == nil {
		t.Fatalf("opening reported available %t, migration error %v", available, err)
	}
	got, ok := s.LoadTotals()
	if !ok || got.Statements == 0 || s.Open() != 0 {
		t.Fatalf("failed migration lost its SQL: %+v %t", got, ok)
	}
}

func TestLoadTotalsUnmeasurableOpen(t *testing.T) {
	s := newStore(t, nil)
	dir := filepath.Join(s.dir, "tenant-a")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("invalid fixture database"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(as("tenant-a")); err == nil {
		t.Fatal("expected invalid database to fail opening")
	}
	if err := s.Ensure(as("tenant-b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.LoadTotals(); ok {
		t.Fatal("unobservable failed opening was silently lost")
	}
}
