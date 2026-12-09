package ownership

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// vctx is a context as the router builds it: the identity, and the verified
// team beside it.
func vctx(id gateway.Identity) context.Context {
	return verified.Mark(gateway.WithIdentity(context.Background(), id), id.Tenant)
}

// Work that concerns every team runs once in each, with only that team
// verified, however the caller's own context is marked.
func TestEnqueueEachTeamRunsOnceInEachTeam(t *testing.T) {
	p, db := tenantSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q, err := jobs.New(ctx, db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	q.Handle("stats", func(jctx context.Context, j jobs.Job) error {
		team, _ := verified.Team(jctx)
		var n int
		if err := db.QueryRowContext(jctx, `SELECT count(*) FROM requests WHERE workspace = ?`, team).Scan(&n); err != nil {
			return err
		}
		got <- strings.Join([]string{j.Tenant, team, string(rune('0' + n))}, ":")
		return nil
	})
	// Called from a request of team A, it still queues one job for each team,
	// and none for the baseline's NULL.
	n, err := p.EnqueueEachTeam(vctx(ownerA), q, "stats", nil)
	if err != nil || n != 2 {
		t.Fatalf("queued %d (%v)", n, err)
	}
	go q.Run(ctx)
	var seen []string
	for i := 0; i < 2; i++ {
		seen = append(seen, <-got)
	}
	sort.Strings(seen)
	if strings.Join(seen, ",") != "ws-a:ws-a:2,ws-b:ws-b:1" {
		t.Fatalf("jobs saw %v", seen)
	}
	// A second call queues nothing new while keyed jobs are pending.
	if _, err := p.EnqueueEachTeam(ctx, q, "stats", nil, jobs.Key("daily")); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueEachTeamNeedsTenancy(t *testing.T) {
	// Other tests register Unrestricted tables of their own manifests.
	regMu.Lock()
	saved := registry
	registry = nil
	regMu.Unlock()
	defer func() { regMu.Lock(); registry = saved; regMu.Unlock() }()
	p, db := setup(t)
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnqueueEachTeam(context.Background(), q, "stats", nil); err != ErrNotTenanted {
		t.Fatalf("%v", err)
	}
}
