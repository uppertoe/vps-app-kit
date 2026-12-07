package sqlitex

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"
)

// The two-process test runs this test binary again as each starting app.
// In that mode TestMain runs migrateHelper() instead of the tests.
func TestMain(m *testing.M) {
	if os.Getenv("MIGRATE_HELPER_DB") != "" {
		os.Exit(migrateHelper())
	}
	os.Exit(m.Run())
}

// raceMigrations are not safe to run twice: the second run of each fails,
// on the table that exists or on the seeded row's key.
var raceMigrations = fstest.MapFS{
	"0001_init.sql":  {Data: []byte("CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT NOT NULL);")},
	"0002_seed.sql":  {Data: []byte("INSERT INTO people(id, name) VALUES (1, 'Ann');")},
	"0003_notes.sql": {Data: []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY, person INTEGER NOT NULL REFERENCES people(id));")},
	"0004_index.sql": {Data: []byte("CREATE INDEX notes_person ON notes(person);")},
}

// migrateHelper waits for the shared start time, so that every helper
// reads the applied list at once, then migrates.
func migrateHelper() int {
	at, err := strconv.ParseInt(os.Getenv("MIGRATE_HELPER_AT"), 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	db, err := Open(os.Getenv("MIGRATE_HELPER_DB"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	time.Sleep(time.Until(time.Unix(0, at)))
	if err := Migrate(context.Background(), db, raceMigrations); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// Several processes that start together on one database, as a crash-looping
// container can alongside a deploy's candidate, must all start: each
// migration runs once, and nobody fails on one another has just applied.
func TestProcessesStartingTogetherMigrateOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	path := filepath.Join(t.TempDir(), "app.db")
	db, err := Open(path) // creates the file and its WAL mode first
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS kit_migrations (
		name TEXT PRIMARY KEY, sha256 TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Second).UnixNano()
	const n = 4
	cmds := make([]*exec.Cmd, n)
	outs := make([][]byte, n)
	errs := make([]error, n)
	done := make(chan int)
	for i := range n {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "MIGRATE_HELPER_DB="+path, "MIGRATE_HELPER_AT="+strconv.FormatInt(at, 10))
		cmds[i] = cmd
		go func() { outs[i], errs[i] = cmd.CombinedOutput(); done <- i }()
	}
	for range n {
		<-done
	}
	for i := range n {
		if errs[i] != nil {
			t.Errorf("process %d did not start: %v: %s", i, errs[i], outs[i])
		}
	}
	var applied, people int
	if err := db.QueryRow(`SELECT count(*) FROM kit_migrations`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM people`).Scan(&people); err != nil {
		t.Fatal(err)
	}
	if applied != len(raceMigrations) || people != 1 {
		t.Fatalf("applied %d migrations and seeded %d people, want %d and 1", applied, people, len(raceMigrations))
	}
}
