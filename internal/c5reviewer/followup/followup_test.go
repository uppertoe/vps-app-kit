// target: internal/c5reviewer/followup (package followup_test)
//
// Reviewer follow-up for PR #83: the persona rule, the request-time
// tenancy refusal, and ASCII-only settings. Each refusal must happen before
// any connection, and in Mailer.Send before anything is enqueued.
package followup_test

import (
	"context"
	"net/mail"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

const D = fixture.Domain

func msg(to string) kitmail.Message {
	return kitmail.Message{From: mail.Address{Address: "frontdesk@" + D}, To: []mail.Address{{Address: to}}, Subject: "s", Text: "t"}
}

// At the demonstration domain only a persona's address is a recipient.
func TestOnlyPersonasAtTheDemoDomain(t *testing.T) {
	for _, a := range []string{"frontdesk@" + D, "ann.lee.abc@" + D, "ann.lee.abcdef1@" + D, "ann.abcdef@" + D,
		"ann.lee.abcdef.x@" + D, "ann-lee.x.abcdef@" + D, "ann.lee." + "abcdefghijklmnopqrstuvwxyza" + "@" + D} {
		t.Run(a, func(t *testing.T) {
			srv := fixture.NewServer(t)
			c, _ := fixture.NewCapture(srv.Addr(), D)
			if err := c.Send(fixture.Bg(t), msg(a)); err == nil {
				t.Errorf("sent to %q, which is not a persona's address", a)
			}
			srv.Close()
			if len(srv.Conns()) != 0 {
				t.Errorf("connected before refusing")
			}
		})
	}
}

// What reaches RCPT TO is the persona's address in the form the listener
// matches (lower case), whatever case the app used.
func TestPersonaReachesTheWireInLowerCase(t *testing.T) {
	srv := fixture.NewServer(t)
	c, _ := fixture.NewCapture(srv.Addr(), D)
	err := c.Send(fixture.Bg(t), msg("Ann.Lee.ABCDEF@"+D))
	srv.Close()
	if err != nil {
		return // refusing upper case is also acceptable
	}
	for _, tx := range srv.Txns() {
		for _, r := range tx.Rcpts {
			if !kitmail.PersonaRe.MatchString(r) {
				t.Errorf("RCPT %q does not match the listener's persona pattern", r)
			}
		}
	}
}

// In an app that declares tenancy, Mailer.Send with no tenant is refused in
// the request, and nothing (no address) is written to kit_jobs.
// gateway.RequireTenancy is process-wide, so this test lives in its own package.
func TestNoTenantIsRefusedInTheRequest(t *testing.T) {
	gateway.RequireTenancy()
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 3)
	srv := fixture.NewServer(t)
	s, _ := fixture.NewCapture(srv.Addr(), D)
	m := fixture.NewMailer(q, s)
	if err := m.Send(context.Background(), msg("ann.lee.abcdef@"+D)); err == nil {
		t.Errorf("Mailer.Send with no tenant was accepted in a tenancy app")
	}
	if r := fixture.Rows(t, db, ""); len(r) != 0 {
		t.Errorf("%d job(s) enqueued; the address is now in kit_jobs", len(r))
	}
}

// Settings are ASCII before they are lower-cased: strings.ToLower maps the
// Kelvin sign (U+212A) to k, so a check made after it accepts a name or
// domain that is not the one it checked.
func TestSettingsAreASCIIBeforeLowerCasing(t *testing.T) {
	for _, c := range []struct{ addr, domain string }{
		{"Kapture:25", D},
		{"frontdesk:25", "desK.test"},
		{"İnbox:25", D},
	} {
		s := kitmail.Capture{Addr: c.addr, Domain: c.domain}
		m := kitmail.Message{From: mail.Address{Address: "a@desk.test"}, To: []mail.Address{{Address: "b@desk.test"}}, Subject: "s", Text: "t"}
		if c.domain == D {
			m = msg("ann.lee.abcdef@" + D)
		}
		if err := s.Check(m); err == nil {
			t.Errorf("Capture{%q, %q} was accepted", c.addr, c.domain)
		}
	}
}
