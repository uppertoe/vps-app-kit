package sqlitex

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAppliedFollowsTheMigrations(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v1 := fstest.MapFS{"0001_init.sql": {Data: []byte("CREATE TABLE a (x INTEGER);")}}
	v2 := fstest.MapFS{
		"0001_init.sql": v1["0001_init.sql"],
		"0002_more.sql": {Data: []byte("ALTER TABLE a ADD COLUMN y TEXT;")},
	}

	if err := Applied(ctx, db, v1); err == nil {
		t.Fatal("Applied passed before any migration ran")
	}
	if err := Migrate(ctx, db, v1); err != nil {
		t.Fatal(err)
	}
	if err := Applied(ctx, db, v1); err != nil {
		t.Fatalf("Applied after Migrate: %v", err)
	}
	if err := Applied(ctx, db, v2); err == nil || !strings.Contains(err.Error(), "0002_more.sql") {
		t.Fatalf("Applied with a pending migration = %v, want it named", err)
	}
	if err := Migrate(ctx, db, v2); err != nil {
		t.Fatal(err)
	}
	// The older release, still draining, sees the newer migration and stays ready.
	if err := Applied(ctx, db, v1); err != nil {
		t.Fatalf("Applied for the older release: %v", err)
	}
	edited := fstest.MapFS{"0001_init.sql": {Data: []byte("CREATE TABLE a (x TEXT);")}}
	if err := Applied(ctx, db, edited); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("Applied with an edited migration = %v", err)
	}
}
