// target: internal/c4reviewer/expire (package expire_test)
//
// Children whose tenant differs from their parent's. The kit's own calls
// never store one (CreateUnder stores the parent's tenant), but a migration,
// a seed script, a restore of an older backup, or an app's own INSERT can.
// The design promises that Expire "never deletes ... another tenant's row"
// and never a NULL-tenant row, yet a child table must reference its parent,
// and the kit recommends ON DELETE CASCADE. Deleting the tenant's parent
// would then take the other tenant's child with it, and with NO ACTION it
// would fail the whole transaction for ever.
//
// Either outcome below is acceptable; silently deleting the other row is
// not:
//   - Expire succeeds and the foreign row survives (impossible with a
//     cascade unless the parent is kept), or
//   - Expire refuses with an error and deletes nothing, naming the table,
//     so the operator can repair the data.
package expire_test

import (
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
)

type stray struct {
	name, insert, body string
}

// strays inserts, under ws-a parents, children in ws-b, in NULL, and in a
// look-alike tenant; and a grandchild in ws-b under a ws-a comment.
func strays() []stray {
	return []stray{
		{"ws-b comment under ws-a request",
			`INSERT INTO comments(request_id, ws, body) SELECT id, 'ws-b', 'stray-com-b' FROM requests WHERE ws = 'ws-a'`, "comments/stray-com-b"},
		{"NULL comment under ws-a request",
			`INSERT INTO comments(request_id, ws, body) SELECT id, NULL, 'stray-com-null' FROM requests WHERE ws = 'ws-a'`, "comments/stray-com-null"},
		{"WS-A comment under ws-a request",
			`INSERT INTO comments(request_id, ws, body) SELECT id, 'WS-A', 'stray-com-upper' FROM requests WHERE ws = 'ws-a'`, "comments/stray-com-upper"},
		{"ws-b booking on ws-a resource",
			`INSERT INTO bookings(resource_id, booker_email, ws, body) SELECT id, 'x@example.org', 'ws-b', 'stray-book-b' FROM resources WHERE ws = 'ws-a'`, "bookings/stray-book-b"},
		{"ws-b reply under ws-a comment",
			`INSERT INTO replies(comment_id, ws, body) SELECT id, 'ws-b', 'stray-rep-b' FROM comments WHERE ws = 'ws-a'`, "replies/stray-rep-b"},
	}
}

func TestExpireNeverCascadesIntoAnotherTenantsChild(t *testing.T) {
	for _, fk := range []struct{ name, action string }{{"cascade", fixture.Cascade}, {"no action", fixture.NoAction}} {
		for _, s := range strays() {
			t.Run(fk.name+"/"+s.name, func(t *testing.T) {
				p, db := fixture.SetupWith(t, fk.action)
				fixture.Exec(t, db, s.insert)
				before := fixture.Rows(t, db)
				if _, ok := before[s.body]; !ok {
					t.Fatal("fixture: stray row not inserted")
				}
				_, _, err := fixture.Expire(bg, p, fixture.Target)
				after := fixture.Rows(t, db)
				if _, ok := after[s.body]; !ok {
					t.Fatalf("Expire(%q) deleted %s, which is not the tenant's (err %v)", fixture.Target, s.body, err)
				}
				if err != nil {
					// The refusal must be whole.
					fixture.CheckUnchanged(t, before, after, "a refused Expire")
				}
			})
		}
	}
}

// Usage agrees with Expire when strays exist: if Expire would refuse,
// Usage either refuses too or still counts only the tenant's own rows; it
// never counts the stray.
func TestUsageNeverCountsAnotherTenantsChild(t *testing.T) {
	for _, s := range strays() {
		t.Run(s.name, func(t *testing.T) {
			p, db := fixture.Setup(t)
			fixture.Exec(t, db, s.insert)
			before := fixture.Rows(t, db)
			want, wantTotal := fixture.Expected(before, fixture.Target)
			u, ut, err := fixture.Usage(bg, p, fixture.Target)
			if err != nil {
				return
			}
			if !fixture.SameCounts(u, want) || ut != wantTotal {
				t.Errorf("Usage = %v (%d), want %v (%d)", u, ut, want, wantTotal)
			}
		})
	}
}
