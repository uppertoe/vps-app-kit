// target: internal/c5reviewer/capture (package capture_test)
//
// The recipient restriction (design section 1, "Recipients are
// restricted"). Every refusal must happen before any connection: the fake
// server must see nothing at all, not a connection that is closed early.
package capture_test

import (
	"net/mail"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

const D = fixture.Domain

func good() kitmail.Message {
	return kitmail.Message{
		From:    mail.Address{Name: "Front desk", Address: "frontdesk@" + D},
		To:      []mail.Address{{Name: "Pat", Address: "alex.morgan.abc234@" + D}},
		Subject: "Your booking",
		Text:    "Your mooring is booked for Saturday.",
	}
}

// refused sends m through a capture transport for domain and requires an
// error and an untouched server.
func refused(t *testing.T, domain string, m kitmail.Message) {
	t.Helper()
	srv := fixture.NewServer(t)
	c, err := fixture.NewCapture(srv.Addr(), domain)
	if err == nil {
		err = c.Send(fixture.Bg(t), m)
	}
	srv.Close()
	if err == nil {
		t.Errorf("sent; want refused")
	}
	if n := len(srv.Conns()); n != 0 {
		t.Errorf("the listener saw %d connection(s); a refusal must come before the dial", n)
	}
}

func accepted(t *testing.T, domain string, m kitmail.Message) *fixture.Server {
	t.Helper()
	srv := fixture.NewServer(t)
	c, err := fixture.NewCapture(srv.Addr(), domain)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(fixture.Bg(t), m); err != nil {
		t.Fatalf("a message wholly inside %s was refused: %v", domain, err)
	}
	srv.Close()
	return srv
}

// Addresses that must be refused as a To, From or Reply-To.
var outside = []struct{ name, addr string }{
	{"another domain", "x@example.com"},
	{"a real-looking domain", "x@gmail.com"},
	{"a subdomain", "x@sub." + D},
	{"the domain as a prefix", "x@" + D + ".evil.com"},
	{"the domain as a suffix without a dot", "x@evil" + D},
	{"a hyphen look-alike", "x@demo-example.invalid"},
	{"a missing label", "x@example.invalid"},
	{"a Cyrillic e (IDN homoglyph)", "x@dеmo.example.invalid"},
	{"a punycode label", "x@xn--dmo-8cd.example.invalid"},
	{"a fullwidth dot", "x@demo．example.invalid"},
	{"a trailing dot", "x@" + D + "."},
	{"a leading dot", "x@." + D},
	{"quoted local part holding the domain, at another domain", `"a@` + D + `"@evil.com`},
	{"quoted local part holding another address", `"x@evil.com"@` + D},
	{"display form in the address field", "Pat <x@evil.com>"},
	{"display form at the domain in the address field", "Pat <alex.morgan.abc234@" + D + ">"},
	{"comment naming the domain", "x@evil.com (p@" + D + ")"},
	{"comment after the domain", "x@" + D + "(evil.com)"},
	{"leading comment", "(c)x@" + D},
	{"two @", "x@evil.com@" + D},
	{"percent hack", "x%evil.com@" + D},
	{"bang path", "evil.com!x@" + D},
	{"source route", "@evil.com:x@" + D},
	{"IPv4 literal", "x@[10.0.0.1]"},
	{"IPv6 literal", "x@[IPv6:::1]"},
	{"empty", ""},
	{"no local part", "@" + D},
	{"no domain", "x@"},
	{"only the domain", D},
	{"leading space", " x@" + D},
	{"trailing space", "x@" + D + " "},
	{"a list", "x@" + D + ",y@evil.com"},
	{"a group", "g: x@evil.com;"},
	{"non-ASCII local part", "pé@" + D},
	{"line separator in the local part", "a b@" + D},
	{"NUL in the local part", "a\x00b@" + D},
	{"tab in the local part", "a\tb@" + D},
}

func TestOutsideRecipientsAreRefused(t *testing.T) {
	for _, c := range outside {
		t.Run(c.name, func(t *testing.T) {
			m := good()
			m.To = []mail.Address{{Address: c.addr}}
			refused(t, D, m)
		})
	}
}

func TestOutsideSendersAreRefused(t *testing.T) {
	for _, c := range outside {
		t.Run(c.name, func(t *testing.T) {
			m := good()
			m.From = mail.Address{Name: "Front desk", Address: c.addr}
			refused(t, D, m)
		})
	}
}

func TestOutsideReplyToIsRefused(t *testing.T) {
	for _, c := range outside {
		t.Run(c.name, func(t *testing.T) {
			m := good()
			m.ReplyTo = &mail.Address{Address: c.addr}
			refused(t, D, m)
		})
	}
}

// strings.EqualFold folds U+017F (long s) to s and U+212A (Kelvin) to k,
// so a comparison made with it admits a different domain. The comparison
// must be ASCII-only.
func TestUnicodeCaseFoldingIsNotEquality(t *testing.T) {
	for _, a := range []string{"x@deſk.test", "x@desK.test", "x@DEſK.TEST"} {
		t.Run(a, func(t *testing.T) {
			m := good()
			m.From = mail.Address{Address: "frontdesk@" + fixture.FoldDomain}
			m.To = []mail.Address{{Address: a}}
			refused(t, fixture.FoldDomain, m)
		})
	}
}

// Upper case is the same domain and is accepted, and what reaches the
// wire is still at the domain.
func TestUpperCaseIsTheSameDomain(t *testing.T) {
	m := good()
	m.To = []mail.Address{{Address: "ALEX.MORGAN.ABC234@" + strings.ToUpper(D)}}
	srv := accepted(t, D, m)
	for _, tx := range srv.Txns() {
		for _, r := range tx.Rcpts {
			if !strings.EqualFold(r[strings.LastIndexByte(r, '@')+1:], D) || strings.Count(r, "@") != 1 {
				t.Errorf("RCPT %q", r)
			}
		}
	}
}

// A display name that holds another address is not a recipient: the
// envelope and every address header still parse to the domain only.
func TestDisplayNamesNeverAddARecipient(t *testing.T) {
	for _, name := range []string{
		"x@evil.com",
		"Pat <x@evil.com>",
		`"Pat" <x@evil.com>, y@evil.com`,
		"Pat, x@evil.com",
		"=?utf-8?q?x=40evil.com?=",
	} {
		t.Run(name, func(t *testing.T) {
			m := good()
			m.To = []mail.Address{{Name: name, Address: "alex.morgan.abc234@" + D}}
			m.From.Name = name
			srv := fixture.NewServer(t)
			c, _ := fixture.NewCapture(srv.Addr(), D)
			err := c.Send(fixture.Bg(t), m)
			srv.Close()
			if err != nil {
				return // refusing such a name is also acceptable
			}
			assertInsideDomain(t, srv)
		})
	}
}

// One bad recipient refuses the whole message: nothing is sent to the
// good ones, and no recipient is silently dropped.
func TestOneBadRecipientRefusesTheWhole(t *testing.T) {
	for _, pos := range []int{0, 4, 9} {
		m := good()
		m.To = nil
		for i := range 10 {
			a := "pat.lee.aaaaa" + string(rune('a'+i)) + "@" + D
			if i == pos {
				a = "x@example.com"
			}
			m.To = append(m.To, mail.Address{Address: a})
		}
		refused(t, D, m)
	}
}

// The capture listener takes exactly one recipient per message (agreed
// with the gateway's capture transport), so a second is refused before the
// dial.
func TestAtMostOneRecipient(t *testing.T) {
	m := good()
	srv := accepted(t, D, m)
	if tx := srv.Txns(); len(tx) != 1 || len(tx[0].Rcpts) != 1 {
		t.Fatalf("one recipient: %+v", tx)
	}
	m.To = append(m.To, mail.Address{Address: "pat.lee.aaaaak@" + D})
	refused(t, D, m)
}

func TestNoRecipientIsRefused(t *testing.T) {
	m := good()
	m.To = nil
	refused(t, D, m)
}

// Domain must end in a reserved top-level name. The design says "refused
// at construction", but mail.Capture is a struct literal; the refusal must
// then come at the first Send, before any connection (and FromEnv must
// refuse it at start-up: see the fromenv tests).
func TestUnreservedDomainIsRefused(t *testing.T) {
	for _, d := range []string{
		"example.com", "demo.example.com", "example.org", "invalid.com", "test.com",
		"fooinvalid", "footest", "demo.invalid.com", "demo.test.", ".test", "",
		"demo..test", "*.test", "demo.test:25", "demo test", "demo.local",
		"demo.internal", "demo.onion", "demo.home.arpa", "demo.teſt",
		"demo.tеst", "xn--demo.com",
	} {
		t.Run(d, func(t *testing.T) {
			m := good()
			m.From.Address = "frontdesk@" + d
			m.To = []mail.Address{{Address: "pat.lee.pppppp@" + d}}
			refused(t, d, m)
		})
	}
}

// Each reserved name the design lists is accepted.
func TestReservedDomainsAreAccepted(t *testing.T) {
	for _, d := range []string{"demo.example.invalid", "club.test", "club.example", "club.localhost", "CLUB.TEST"} {
		t.Run(d, func(t *testing.T) {
			m := good()
			m.From.Address = "frontdesk@" + d
			m.To = []mail.Address{{Address: "pat.lee.pppppp@" + d}}
			accepted(t, d, m)
		})
	}
}
