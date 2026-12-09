package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// The independent review launched a job into another team by swapping the
// identity after the router had verified the first. A job's team now comes
// only from the verified team, and an identity that names another is refused.
func TestAJobCannotBeLaunderedIntoAnotherTeam(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	count := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM kit_jobs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	verifiedA := verified.Mark(gateway.WithIdentity(context.Background(), gateway.Identity{Team: "ws-a"}), "ws-a")
	for name, ctx := range map[string]context.Context{
		"identity swapped after verification": gateway.WithIdentity(verifiedA, gateway.Identity{Team: "ws-b"}),
		"an identity nobody verified":         gateway.WithIdentity(context.Background(), gateway.Identity{Team: "ws-b"}),
		"verified absence, identity naming":   gateway.WithIdentity(verified.Mark(context.Background(), ""), gateway.Identity{Team: "ws-b"}),
	} {
		if _, _, err := q.Enqueue(ctx, "peek", nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := q.EnqueueTx(ctx, tx, "peek", nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: EnqueueTx: %v", name, err)
		}
		_ = tx.Rollback()
	}
	if n := count(); n != 0 {
		t.Fatalf("%d jobs were queued", n)
	}
	// A verified request queues under its own team; a verified team with no
	// identity does too.
	if _, _, err := q.Enqueue(verifiedA, "peek", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue(verified.Mark(context.Background(), "ws-b"), "peek", nil, Key("k")); err != nil {
		t.Fatal(err)
	}
	var got []string
	rows, err := db.Query(`SELECT tenant FROM kit_jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		got = append(got, s)
	}
	if len(got) != 2 || got[0] != "ws-a" || got[1] != "ws-b" {
		t.Fatalf("queued for %v", got)
	}
}

// A handler's context is marked as a job's, which the team stores read to
// hold jobs to a share of their handles; a request's context is not.
func TestAJobsContextIsMarkedAsAJob(t *testing.T) {
	db := openDB(t, dbPath(t))
	q := newQueue(t, db, Options{})
	var marked atomic.Int32
	q.Handle("peek", func(ctx context.Context, j Job) error {
		if verified.IsJob(ctx) {
			marked.Add(1)
		}
		return nil
	})
	start(t, q)
	rctx := verified.Mark(context.Background(), "ws-a")
	if verified.IsJob(rctx) {
		t.Fatal("a request's context is marked as a job's")
	}
	if _, _, err := q.Enqueue(rctx, "peek", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue(context.Background(), "peek", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both jobs marked", func() bool { return marked.Load() == 2 })
}
