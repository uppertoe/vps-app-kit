package sqlitex_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func TestLoadTotalsLeaveLegacyIntervalAlone(t *testing.T) {
	db, _ := openDB(t)
	before, ok := sqlitex.ReadLoadTotals(db)
	if !ok {
		t.Fatal("sqlitex handle was not measured")
	}
	sqlitex.Counters(db)
	holdTx(t, db, sqlitex.SlowTxThreshold+5*time.Millisecond, true)
	after, ok := sqlitex.ReadLoadTotals(db)
	if !ok || after.SlowTx != before.SlowTx+1 || after.Statements != before.Statements+1 {
		t.Fatalf("one slow write: %+v => %+v", before, after)
	}
	if got := sqlitex.Counters(db); got.LongestTx < sqlitex.SlowTxThreshold {
		t.Fatal("cumulative sampler drained the original interval maximum")
	}
	if got := sqlitex.Counters(db); got.LongestTx != 0 {
		t.Fatal("legacy counter no longer resets")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sqlitex.LogEvery(ctx, db, time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	holdTx(t, db, sqlitex.SlowTxThreshold+5*time.Millisecond, true)
	cancel()
	<-done
	got, ok := sqlitex.ReadLoadTotals(db)
	if !ok || got.SlowTx != after.SlowTx+1 || got.Statements != after.Statements+1 {
		t.Fatalf("logging affected totals: %+v => %+v", after, got)
	}
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, ok := sqlitex.ReadLoadTotals(raw); ok {
		t.Fatal("untracked handle claimed complete totals")
	}
}
