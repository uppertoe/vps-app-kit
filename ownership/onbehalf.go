package ownership

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// ErrNotAnAddress means the address named in CreateOnBehalf is not a plain
// email address. Answer it as a mistake in the form, with 422, because only
// a person allowed to add records for others ever receives it.
var ErrNotAnAddress = errors.New("ownership: the person named is not a plain email address")

// CreateOnBehalf decides whether the signed-in person may add a record to
// the table in the name of the person whose address is named, and returns a
// Grant whose Owner is that address and whose RecordedBy is the address of
// the person signed in. It is for a record one person keeps for another,
// such as a loan an administrator records for the member who borrows the
// item. The table must declare create: on_behalf:<role> and recorded_by in
// app.yaml.
//
// Only a signed-in holder of the role passes; everyone else receives
// ErrNotFound, before the address is looked at, so a refusal says nothing
// about the address. A holder of the role who names something other than a
// bare email address, such as "Name <a@example.org>", receives
// ErrNotAnAddress. The address is trimmed and kept in lower case, as the
// gateway sends addresses, so that the named person reaches the record when
// they sign in.
//
// named usually comes from the form, which is the one place an owner may.
// The store stores Owner as the owner and RecordedBy in the recorded_by
// column, and never takes either from the request. Check the address against
// the app's own list of people first, where it keeps one.
func (p *Policy) CreateOnBehalf(ctx context.Context, tableName, named string) (Grant, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Grant{}, err
	}
	if t.create.kind != manifest.ModeOnBehalf {
		return Grant{}, fmt.Errorf("ownership: %s does not declare create: on_behalf:<role> in app.yaml, so nobody may add its records for someone else", t.name)
	}
	who := identity(ctx)
	ok := p.holds(who, t.create.role)
	used := ok || switchedOff(t.name, opCreate) || (switchedOff(t.name, opRole) && who.Named())
	noteMutation(t.name, opCreate, who, used && !ok)
	if !used {
		return Grant{}, ErrNotFound
	}
	owner, valid := plainAddress(named)
	if !valid {
		return Grant{}, ErrNotAnAddress
	}
	return Grant{table: t.name, action: create, owner: owner, by: who.Email}, nil
}

// plainAddress accepts a bare email address, such as a@example.org, and
// gives it trimmed and in lower case.
func plainAddress(v string) (string, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || len(v) > 254 {
		return "", false
	}
	a, err := mail.ParseAddress(v)
	if err != nil || a.Name != "" || a.Address != v {
		return "", false
	}
	return v, true
}

// RecordedBy returns the address to store in the table's recorded_by
// column, provided the Grant came from Create, CreateUnder or
// CreateOnBehalf for this table: the person who asked to add the record. It
// is "" for a Grant from Unrestricted, which nobody in particular asked for,
// and for a visitor who is not signed in.
func (g Grant) RecordedBy(tableName string) (string, error) {
	if _, err := g.Owner(tableName); err != nil {
		return "", err
	}
	return g.by, nil
}
