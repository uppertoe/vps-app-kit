package ownership

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// vctx is a context as the router builds it: the identity, and the verified
// team beside it.
func vctx(id gateway.Identity) context.Context {
	return verified.MarkPerson(verified.Mark(gateway.WithIdentity(context.Background(), id), id.Team), id.Email, id.Card, id.Roles)
}

// Work that concerns every team runs once in each, with only that team
// verified, however the caller's own context is marked.
func TestEnqueueEachTeamRunsOnceInEachTeam(t *testing.T) {
	p, st, db := filesSetup(t, "ws-a", "ws-b", "ws-empty")
	addRequest(t, st, ownerA, "one", "first")
	addRequest(t, st, ownerA, "two", "second")
	addRequest(t, st, ownerB, "one", "third")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	q, err := jobs.New(ctx, db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	q.Handle("stats", func(jctx context.Context, j jobs.Job) error {
		team, _ := verified.Team(jctx)
		var n int
		if err := st.Read(jctx, func(rd teamstore.Reader) error {
			return rd.QueryRowContext(jctx, `SELECT count(*) FROM requests`).Scan(&n)
		}); err != nil {
			return err
		}
		got <- fmt.Sprintf("%s:%s:%d", j.Team, team, n)
		return nil
	})
	// Called with no team in the context, it queues one job for each team,
	// including teams whose files currently hold no rows.
	n, err := p.EnqueueEachTeam(context.Background(), q, "stats", nil)
	if err != nil || n != 3 {
		t.Fatalf("queued %d (%v)", n, err)
	}
	go q.Run(ctx)
	var seen []string
	for i := 0; i < 3; i++ {
		select {
		case item := <-got:
			seen = append(seen, item)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for a team job; completed %v", seen)
		}
	}
	sort.Strings(seen)
	if strings.Join(seen, ",") != "ws-a:ws-a:2,ws-b:ws-b:1,ws-empty:ws-empty:0" {
		t.Fatalf("jobs saw %v", seen)
	}
	// A second call queues nothing new while keyed jobs are pending.
	if _, err := p.EnqueueEachTeam(ctx, q, "stats", nil, jobs.Key("daily")); err != nil {
		t.Fatal(err)
	}
}

// A request or a job of one team cannot start work in every other.
func TestEnqueueEachTeamRefusesATeamContext(t *testing.T) {
	p, _, db := filesSetup(t, "ws-a", "ws-b")
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]context.Context{
		"a request of team A":   vctx(ownerA),
		"a verified team alone": verified.Mark(context.Background(), "ws-a"),
	} {
		if n, err := p.EnqueueEachTeam(ctx, q, "stats", nil); err != ErrTeamContext || n != 0 {
			t.Fatalf("%s: queued %d (%v)", name, n, err)
		}
	}
	// A verified absence, as a scheduled job's context carries, may fan out.
	if n, err := p.EnqueueEachTeam(verified.Mark(context.Background(), ""), q, "stats", nil); err != nil || n != 2 {
		t.Fatalf("a context that names no team: queued %d (%v)", n, err)
	}
}

func TestEnqueueEachTeamNeedsTeams(t *testing.T) {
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
	if _, err := p.EnqueueEachTeam(context.Background(), q, "stats", nil); err != ErrNotTeamScoped {
		t.Fatalf("%v", err)
	}
}
