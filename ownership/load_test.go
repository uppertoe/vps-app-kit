package ownership

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

func TestPolicyLoadCounters(t *testing.T) {
	p, st, db := filesSetup(t, "tenant-a", "tenant-b")
	read := func() LoadSnapshot {
		t.Helper()
		got, ok := p.LoadCounters()
		if !ok {
			t.Fatal("live policy was not measurable")
		}
		return got
	}
	before := read()
	if _, err := db.Exec("INSERT INTO categories VALUES ('one','One')"); err != nil {
		t.Fatal(err)
	}
	for i, team := range []string{"tenant-a", "tenant-b"} {
		ctx := as(gateway.Identity{Team: team})
		err := st.Read(ctx, func(r teamstore.Reader) error {
			for j := 0; j <= i; j++ {
				var n int
				if err := r.QueryRowContext(ctx, "SELECT count(*) FROM requests").Scan(&n); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	after := read()
	if after.Statements-before.Statements != 4 || before.Lifetime == [16]byte{} ||
		after.Lifetime != before.Lifetime || after != read() {
		t.Fatalf("expected one shared and three team statements, stable repeat: %+v => %+v", before, after)
	}

	// Produce one real SQLite busy error using a separate connection whose
	// busy timeout is zero. Retry that error once, independently of either team.
	locker, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	conn, err := locker.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(t.Context(), "ROLLBACK")
	_, busy := locker.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	if !sqlitex.IsBusy(busy) {
		t.Fatalf("expected real busy error, got %v", busy)
	}
	first := true
	if err := sqlitex.RetryBusy(t.Context(), func() error {
		if first {
			first = false
			return busy
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.ProcessBusyRetries-after.ProcessBusyRetries != 1 || got.Statements != after.Statements {
		t.Fatalf("expected just one process-wide retry: %+v => %+v", after, got)
	}

	m, err := manifest.Parse([]byte(filesManifest))
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := NewWithStore(t.Context(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	other, ok := replacement.LoadCounters()
	if !ok || other.Lifetime == after.Lifetime {
		t.Fatal("replacement policy must have a new sampling lifetime")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.LoadCounters(); ok {
		t.Fatal("closed team store reported a complete reading")
	}
}
