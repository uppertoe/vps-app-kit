package main

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// The shapes below come from clean-room round 5, which built a booking app.
// kitlint used to judge a whole function at once: any mention of the
// ownership package, even ownership.ErrNotFound or a scope for another
// table, excused every statement in it. The same statement was then warned
// about in one function and not in the next. Each statement is now judged
// by the table it reaches.

const bookingStoreGo = `package store

import (
	"context"
	"database/sql"

	"github.com/uppertoe/vps-app-kit/ownership"
)

type Store struct{ db *sql.DB }
`

const bookingCheckGo = `package store

import (
	"context"
	"database/sql"

	"github.com/uppertoe/vps-app-kit/ownership"
)

var conflictCheck = ownership.Unrestricted("reservations", "The booking check reads every reservation of the resource, times only")

// closures reads a public table with a condition passed in as text: no
// warning, because everyone may read every closure.
func closures(ctx context.Context, q *sql.Tx, cond string, args []any) error {
	_, err := q.QueryContext(ctx, "SELECT c.id FROM closures c WHERE "+cond, args...)
	return err
}

// checkRules reads the same kind of public table, beside a scope for
// another: no warning, the same as closures. Its count of reservations
// takes the Unrestricted scope declared for them: no warning.
func checkRules(ctx context.Context, tx *sql.Tx, id int64) error {
	var slot int
	if err := tx.QueryRowContext(ctx, "SELECT slot_minutes FROM resources WHERE id = ?", id).Scan(&slot); err != nil {
		return err
	}
	cond, args, err := conflictCheck.Scope().Where("reservations")
	if err != nil {
		return err
	}
	_, err = tx.QueryContext(ctx, "SELECT count(*) FROM reservations WHERE "+cond, args...)
	return err
}

// reserveTx writes reservations with an address passed in as text. The
// Unrestricted scope it reads with is no proof that the person may add a
// reservation: a warning on the UPDATE and on the INSERT.
func reserveTx(ctx context.Context, tx *sql.Tx, owner string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE reservations SET status = status WHERE id = -1"); err != nil {
		return err
	}
	cond, args, err := conflictCheck.Scope().Where("reservations")
	if err != nil {
		return err
	}
	if _, err := tx.QueryContext(ctx, "SELECT count(*) FROM reservations WHERE "+cond, args...); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO reservations (owner_email) VALUES (?)", owner)
	return err
}

// mentionsNotFound reads reservations with no condition at all. Naming
// ownership.ErrNotFound does not excuse it: a warning.
func mentionsNotFound(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.QueryContext(ctx, "SELECT purpose FROM reservations"); err != nil {
		return ownership.ErrNotFound
	}
	return nil
}

// otherTable reads reservations beside a condition for resources: a
// warning, as in mentionsNotFound.
func otherTable(ctx context.Context, tx *sql.Tx, g ownership.Policy) error {
	if _, err := g.Visible(ctx, "resources"); err != nil {
		return err
	}
	_, err := tx.QueryContext(ctx, "SELECT purpose FROM reservations")
	return err
}

// reserve takes the grant and writes: no warning.
func reserve(ctx context.Context, tx *sql.Tx, g ownership.Grant) error {
	owner, err := g.Owner("reservations")
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO reservations (owner_email) VALUES (?)", owner)
	return err
}
`

func TestOwnershipStatementByStatement(t *testing.T) {
	m := &manifest.Manifest{Name: "bookings", Records: []manifest.Record{
		{Table: "resources", Label: "Boats and rooms", Read: "public", Change: "role:admin", Reason: "Every member sees them"},
		{Table: "closures", Label: "Closures", Read: "public", Change: "role:admin", Reason: "Shown on the calendar"},
		{Table: "reservations", Label: "Reservations", Owner: "owner_email", Read: "managed:admin", Change: "managed:admin"},
	}}
	root := t.TempDir()
	write(t, root, "internal/store/store.go", bookingStoreGo)
	write(t, root, "internal/store/reservations.go", bookingCheckGo)
	fs := must(checkOwnershipCode(root, m))
	var got []string
	for _, f := range fs {
		got = append(got, f.pos+" "+f.msg)
	}
	all := strings.Join(got, "\n")
	want := []string{"in reserveTx", "in reserveTx", "in mentionsNotFound", "in otherTable"}
	if len(fs) != len(want) {
		t.Fatalf("%d warnings, want %d:\n%s", len(fs), len(want), all)
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) || !strings.Contains(got[i], "reaches reservations") {
			t.Errorf("warning %d: %s\nwant one %s", i, got[i], w)
		}
	}
	for _, quiet := range []string{"closures", "checkRules", "in reserve,"} {
		if strings.Contains(all, quiet) {
			t.Errorf("%s was warned about:\n%s", quiet, all)
		}
	}
}
