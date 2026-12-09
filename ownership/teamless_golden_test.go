package ownership

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/teamless-conditions.golden")

// teamlessConditions lists every condition the package builds for an app
// that declares no teams: Check for reading and changing, and Visible, for
// every table and every kind of reader.
func teamlessConditions(t *testing.T, team string) string {
	t.Helper()
	p, _ := setup(t)
	ids := []struct {
		name string
		id   gateway.Identity
	}{{"owner", owner}, {"peer", peer}, {"admin", admin}, {"reviewer", reviewer}, {"network", network}, {"card", card}, {"wardCard", wardCard}, {"adminCard", adminCard}}
	var b strings.Builder
	for _, tbl := range []string{"drafts", "cases", "reviews", "wardlist", "notes"} {
		for _, who := range ids {
			id := who.id
			id.Team = team
			ctx := verified.MarkPerson(gateway.WithIdentity(context.Background(), id), id.Email, id.Card, id.Roles)
			for _, a := range []Action{Read, Edit} {
				g, err := p.Check(ctx, tbl, 1, a)
				cond, args, werr := g.Where(tbl, a)
				fmt.Fprintf(&b, "%s %s check %v: %v | %q %v %v\n", tbl, who.name, a, err, cond, args, werr)
			}
			sc, err := p.Visible(ctx, tbl)
			cond, args, werr := sc.Where(tbl)
			fmt.Fprintf(&b, "%s %s visible: %v | %q %v %v\n", tbl, who.name, err, cond, args, werr)
		}
	}
	return b.String()
}

// An app that declares no teams gets exactly the conditions it got before
// teams existed, byte for byte, whether or not the identity names a
// team. The golden file was written by the same test run against the
// release before teams (v0.16.0), with no team on the identity.
func TestTeamlessConditionsUnchanged(t *testing.T) {
	const path = "testdata/teamless-conditions.golden"
	got := teamlessConditions(t, "")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("the conditions for an app without teams changed:\n%s", got)
	}
	if withTeam := teamlessConditions(t, "ws-a"); withTeam != string(want) {
		t.Fatalf("a team on the identity changed the conditions for an app without teams:\n%s", withTeam)
	}
}
