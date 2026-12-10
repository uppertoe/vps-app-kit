//go:build ownership_mutate

package ownership

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// The root is checked once, before it changes hands. Only operations on
// comments run while the root's mutation is enabled.
func TestMutationSeesAssignmentThroughAChild(t *testing.T) {
	for _, arm := range []string{opAssignee, opAssigneeRole} {
		t.Run(arm, func(t *testing.T) {
			p, st := assignmentFixture(t)
			actor := gateway.Identity{Team: "ws-a", Email: "worker@example.org", Roles: []string{"user"}}
			next := "worker@example.org"
			if arm == opAssignee {
				actor.Roles = append(actor.Roles, "volunteer")
				next = "other@example.org"
			}
			ctx := as(actor)
			write := func(stmt string, args ...any) {
				t.Helper()
				if err := st.Tx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, stmt, args...); return err }); err != nil {
					t.Fatal(err)
				}
			}
			write("INSERT INTO requests(id,author_email,assignee_email,body) VALUES ('r',?,?,'root')", actor.Email, actor.Email)
			write("INSERT INTO comments VALUES ('c','r','child')")
			parent, err := p.Check(ctx, "requests", "r", Read)
			if err != nil {
				t.Fatal(err)
			}
			write("UPDATE requests SET author_email='sender@example.org', assignee_email=? WHERE id='r'", next)
			for _, off := range []bool{false, true} {
				if off {
					t.Setenv(envDisable, "requests:"+arm)
				}
				report := filepath.Join(t.TempDir(), "report")
				t.Setenv(envReport, report)
				for _, action := range []Action{Read, Edit} {
					_, err := p.Check(ctx, "comments", "c", action)
					if off && err != nil || !off && !errors.Is(err, ErrNotFound) {
						t.Errorf("%s with mutation %t: %v", action, off, err)
					}
				}
				checkRows := func(sc Scope, err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
					w, args, err := sc.WhereAsContext(ctx, "comments", "c")
					if err != nil {
						t.Fatal(err)
					}
					var n int
					err = st.Read(ctx, func(rd teamstore.Reader) error {
						return rd.QueryRowContext(ctx, "SELECT count(*) FROM comments AS c WHERE "+w, args...).Scan(&n)
					})
					if err != nil || off != (n == 1) {
						t.Errorf("child list with mutation %t: %d, %v", off, n, err)
					}
				}
				checkRows(p.Visible(ctx, "comments"))
				checkRows(p.VisibleUnder(ctx, "comments", parent))
				if off {
					data, err := os.ReadFile(report)
					if err != nil || !strings.Contains(string(data), "requests\t"+arm+"\t"+actor.Email+"\ttrue\n") {
						t.Errorf("no widened root assignment reported by the child: %s, %v", data, err)
					}
				}
			}
		})
	}
}
