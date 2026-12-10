//go:build ownership_mutate

// The mutation build. Under the ownership_mutate tag, package ownership stops
// enforcing the checks that KIT_OWNERSHIP_DISABLE names, as though the app
// had forgotten them there. cmd/kitmutate runs an app's tests in this build
// once for each declared table, and, with -ops, once for each operation on
// it, and each run must fail its access matrix, which proves the matrix
// would catch the missing check.
//
// KIT_OWNERSHIP_DISABLE takes one of these forms:
//
//	drafts         every check on drafts
//	drafts:read    Check(..., Read): showing one record
//	drafts:edit    Check(..., Edit): changing or deleting one record
//	drafts:create  Create: adding a record
//	drafts:list    Visible: a list, a count or an export
//	drafts:role    the role in a role: or managed: mode, which every
//	               signed-in person then counts as holding
//	requests:assignee      the assigned address on an ordinary volunteer action
//	requests:assignee-role the role required to act on that address
//	requests:edit-own      the sender on a sender-only action
//	notes:parent   a child table's link to its parent, so that a child
//	               record is reached under its own rule alone
//	drafts:team  the team condition, on every operation and every
//	               parent up the chain, so that a person reaches every
//	               team's records as though they were their own team's
//
// While a check is switched off, package ownership appends a line to the
// file named in KIT_OWNERSHIP_REPORT each time a request reaches it: the
// table, the operation, who made the request, and whether switching the
// check off let them reach a record the check would have refused. A check
// that was reached but never widened anyone's reach is one the route's guard
// already covers, and cmd/kitmutate reports it as guarded rather than missed.
//
// A list read through VisibleUnder adds a fifth field, parent:<table>:<action>,
// when switching the check off would have widened the person's reach over
// the whole table, but not over the records under the parent record the
// Grant names. cmd/kitmutate reports such a check as guarded by the parent,
// but only when its run of the parent's own check is caught.

package ownership

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

const (
	envDisable = "KIT_OWNERSHIP_DISABLE"
	envReport  = "KIT_OWNERSHIP_REPORT"
)

var mutationOps = map[string]bool{"": true, "read": true, "edit": true, opCreate: true, opList: true, opRole: true, opParent: true, opTeam: true, opAssignee: true, opAssigneeRole: true, "edit-own": true}

// mutationBuild is true only in the mutation build.
const mutationBuild = true

// target is the table and operation the run switches off. The environment
// is read afresh each time, so a test can change it with t.Setenv.
func target() (table, op string) {
	table, op, _ = strings.Cut(os.Getenv(envDisable), ":")
	if op == "tenant" {
		op = opTeam // the operation's name before the rename
	}
	return table, op
}

func switchedOff(table, op string) bool {
	tt, to := target()
	if tt == "" || tt != table {
		return false
	}
	// Switching off every check on a table opens it to everyone, so the
	// role check has nothing left to switch off.
	return to == op || (to == "" && op != opRole)
}

var noted sync.Map

// noteMutation appends one line to the report the first time each
// combination is seen. A failure to write is printed and otherwise
// ignored: kitmutate then reads the check as never reached, which fails
// the run rather than excusing it.
func noteMutation(table, op string, who gateway.Identity, widened bool) {
	noteMutationUnder(table, op, who, widened, "")
}

// noteMutationUnder is noteMutation with a fifth field, parent, for a list
// read through VisibleUnder: "" when the parent's key changed nothing, and
// otherwise the parent table and the grant's action, such as
// "requests:read", when switching the check off widened the person's reach
// over the whole table but not over the records under the parent the
// Grant names. cmd/kitmutate reads such a line as guarded by the parent's
// check, and accepts it only when switching that check off is caught.
func noteMutationUnder(table, op string, who gateway.Identity, widened bool, parent string) {
	tt, to := target()
	if tt == "" || tt != table || (to != "" && to != op && to != opRole) {
		return
	}
	path := os.Getenv(envReport)
	if path == "" {
		return
	}
	fields := []string{table, op, describe(who), fmt.Sprint(widened)}
	if parent != "" {
		fields = append(fields, "parent:"+parent)
	}
	line := strings.Join(fields, "\t") + "\n"
	if _, seen := noted.LoadOrStore(path+"\x00"+line, true); seen {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ownership: the mutation report:", err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		fmt.Fprintln(os.Stderr, "ownership: the mutation report:", err)
	}
}

// describe names who made a request, for the report: an address, or the
// kind of request that names nobody.
func describe(who gateway.Identity) string {
	name := "anonymous"
	switch {
	case who.IsCard():
		name = "a break-glass card"
	case who.Named():
		name = who.Email
	case len(who.Roles) > 0:
		name = "the network"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
}

// guardMutation stops a program built with the tag from running outside a
// test, so that a binary without its checks can never serve, and refuses an
// operation it does not know, so that a misspelt one cannot pass unnoticed.
func guardMutation() {
	if !testing.Testing() {
		panic("ownership: this binary was built with the ownership_mutate tag, which switches checks off; it runs only under go test")
	}
	if _, op := target(); !mutationOps[op] {
		panic(fmt.Sprintf("ownership: %s names the operation %q; use read, edit, create, list, role, parent, team, assignee, assignee-role or edit-own", envDisable, op))
	}
}

// mutateFile is the team arm for an app whose teams keep their records in
// files. There is no team condition to switch off, so the run hands the
// lookup the file of the first team that has one, whoever asks, as an app
// that opened the wrong team's file would. It notes whether that was
// another team's file than the caller's.
func (p *Policy) mutateFile(ctx context.Context, t table) context.Context {
	if p.store == nil || t.appScope || !switchedOff(t.name, opTeam) {
		return ctx
	}
	teams, err := p.store.Teams()
	if err != nil || len(teams) == 0 {
		return ctx
	}
	own, _ := verified.Team(ctx)
	who, _ := gateway.From(ctx)
	noteMutation(t.name, opTeam, who, own != teams[0])
	return verified.Mark(ctx, teams[0])
}
