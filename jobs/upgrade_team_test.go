package jobs

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
)

func TestPreV030QueuePreservesStoredTeamAndProcessing(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	oldSchema, err := os.ReadFile("testdata/v029-queue.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(oldSchema)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kit_jobs(id,kind,payload,state,max_attempts,run_at,created_at,updated_at,tenant)
		VALUES(41,'sync','{"synthetic":true}','queued',5,0,unixepoch(),unixepoch(),'ws-a')`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := db.QueryRow("PRAGMA schema_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openDB(t, path)
	q := newQueue(t, db, Options{})
	var after int
	if err := db.QueryRow("PRAGMA schema_version").Scan(&after); err != nil || before != after {
		t.Fatalf("queue schema changed on upgrade: %d -> %d, %v", before, after, err)
	}
	seen := make(chan bool, 1)
	q.Handle("sync", func(ctx context.Context, j Job) error {
		id, ok := gateway.From(ctx)
		seen <- j.ID == 41 && j.Team == "ws-a" && string(j.Payload) == `{"synthetic":true}` && ok && id.Team == "ws-a"
		return nil
	})
	start(t, q)
	select {
	case ok := <-seen:
		if !ok {
			t.Fatal("stored job lost its team, identity or payload")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stored job did not run")
	}
	eventually(t, "stored job completed", func() bool {
		var state, team string
		err := db.QueryRow("SELECT state,tenant FROM kit_jobs WHERE id=41").Scan(&state, &team)
		return err == nil && state == "done" && team == "ws-a"
	})
}
