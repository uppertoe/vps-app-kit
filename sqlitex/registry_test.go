package sqlitex

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func registered() int {
	n := 0
	opened.Range(func(any, any) bool { n++; return true })
	return n
}

// A database that is closed and no longer referenced leaves the registry,
// so an app that opens and closes databases (a test suite, a seed run) does
// not hold every one it ever opened.
func TestClosedDatabasesLeaveTheRegistry(t *testing.T) {
	before := registered()
	dir := t.TempDir()
	for i := 0; i < 20; i++ {
		db, err := Open(filepath.Join(dir, "r"+string(rune('a'+i))+".db"))
		if err != nil {
			t.Fatal(err)
		}
		if c := Counters(db); c.WALBytes < 0 {
			t.Fatalf("an open database is not in the registry: %+v", c)
		}
		db.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for registered() > before && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := registered(); n > before {
		t.Errorf("%d closed databases are still in the registry", n-before)
	}
}

// A database still in use stays registered through garbage collection.
func TestOpenDatabaseStaysRegistered(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "kept.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 5; i++ {
		runtime.GC()
	}
	if c := Counters(db); c.WALBytes < 0 {
		t.Errorf("an open database left the registry: %+v", c)
	}
}
