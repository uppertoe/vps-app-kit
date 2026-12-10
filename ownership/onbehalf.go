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
// Only a signed-in holder of the role passes, never a break-glass card or
// a request admitted by the network; everyone else receives
// ErrNotFound, before the address is looked at, so a refusal says nothing
// about the address. A holder of the role who names something other than a
// bare email address, such as "Name <a@example.org>", receives
// ErrNotAnAddress. The address is trimmed and kept in lower case, as the
// gateway sends addresses, so that the named person reaches the record when
// they sign in.
//
// named usually comes from the form, which is the one place an owner may.
// Pass it unchanged: testkit names the address in capitals with spaces
// around it, and expects the record to belong to the address in lower case.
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
	ok := who.Named() && p.holds(who, t.create.role)
	used := ok || switchedOff(t.name, opCreate) || (switchedOff(t.name, opRole) && who.Named())
	noteMutation(t.name, opCreate, who, used && !ok)
	if !used {
		return Grant{}, ErrNotFound
	}
	if err := p.inTeam(t, opCreate, who); err != nil {
		return Grant{}, err
	}
	owner, valid := PlainAddress(named)
	if !valid {
		return Grant{}, ErrNotAnAddress
	}
	// The record is stored in the team of the person who adds it. The
	// address named cannot move it into another team.
	return createGrant(t, owner, who.Email, who.Team, nil), nil
}

// PlainAddress accepts a bare email address, such as a@example.org, and
// gives it trimmed and in lower case. It matches the gateway's own test for
// an address that arrives from a form: printable ASCII only, so no
// look-alike letters, invisible characters or encoded words, and a dotted
// domain of letters, digits and hyphens whose last label is not all digits,
// so no IP literal, bare host such as localhost, or wildcard in the domain.
// The local part may hold any character an address allows, * included.
func PlainAddress(v string) (string, bool) {
	v = strings.Trim(v, " \t\n\v\f\r")
	if v == "" || len(v) > 254 || strings.Contains(v, "=?") {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return "", false
		}
	}
	v = strings.ToLower(v)
	a, err := mail.ParseAddress(v)
	if err != nil || a.Name != "" || a.Address != v {
		return "", false
	}
	domain := v[strings.LastIndexByte(v, '@')+1:]
	if !strings.Contains(domain, ".") {
		return "", false
	}
	labels := strings.Split(domain, ".")
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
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
