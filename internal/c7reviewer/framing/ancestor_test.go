// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// FRAME_ANCESTOR: every start-up refusal the design lists, the look-alikes
// that a registrable-domain rule must catch, and the values that must be
// accepted. A refusal means the app does not start; a value that is
// silently dropped or rewritten is a failure here, because an operator would
// believe framing was on.
package framing

import (
	"strings"
	"testing"
)

// Every refusal listed in section 1 of the design.
func TestFrameAncestorRefusalsListedInTheDesign(t *testing.T) {
	cases := []struct{ name, v string }{
		// Anything other than https.
		{"http", "http://frontdesk.backbar.run"},
		{"no scheme", "frontdesk.backbar.run"},
		{"scheme-relative", "//frontdesk.backbar.run"},
		{"javascript", "javascript:alert(1)"},
		{"data", "data:text/html,x"},
		{"ws", "wss://frontdesk.backbar.run"},
		{"opaque https", "https:frontdesk.backbar.run"},
		{"empty authority", "https://"},
		{"triple slash", "https:///frontdesk.backbar.run"},
		{"CSP keyword self", "'self'"},
		{"CSP keyword none", "'none'"},
		{"scheme source", "https:"},
		// Wildcards.
		{"star", "*"},
		{"https star", "https://*"},
		{"wildcard subdomain", "https://*.backbar.run"},
		{"wildcard port", "https://frontdesk.backbar.run:*"},
		// Path, query, fragment, user info.
		{"slash path", "https://frontdesk.backbar.run/"},
		{"path", "https://frontdesk.backbar.run/desk"},
		{"query", "https://frontdesk.backbar.run?x=1"},
		{"empty query", "https://frontdesk.backbar.run?"},
		{"fragment", "https://frontdesk.backbar.run#x"},
		{"empty fragment", "https://frontdesk.backbar.run#"},
		{"user", "https://user@frontdesk.backbar.run"},
		{"user and password", "https://user:pw@frontdesk.backbar.run"},
		{"empty user info", "https://@frontdesk.backbar.run"},
		// More than one origin.
		{"two by space", "https://frontdesk.backbar.run https://evil.example"},
		{"two by comma", "https://frontdesk.backbar.run,https://evil.example"},
		{"trailing space", "https://frontdesk.backbar.run "},
		{"leading space", " https://frontdesk.backbar.run"},
		{"tab", "https://frontdesk.backbar.run\thttps://evil.example"},
		{"newline", "https://frontdesk.backbar.run\nhttps://evil.example"},
		{"CRLF header injection", "https://frontdesk.backbar.run\r\nX-Frame-Options: ALLOWALL"},
		// IP literals, including the forms a browser treats as IPs.
		{"IPv4", "https://127.0.0.1"},
		{"IPv4 with port", "https://127.0.0.1:8443"},
		{"IPv6", "https://[::1]"},
		{"IPv6 mapped", "https://[::ffff:127.0.0.1]"},
		{"IPv6 zone", "https://[fe80::1%25en0]"},
		{"decimal IPv4", "https://2130706433"},
		{"hex IPv4", "https://0x7f.0.0.1"},
		{"octal IPv4", "https://0177.0.0.1"},
		// Upper case and a trailing dot.
		{"upper host", "https://FrontDesk.backbar.run"},
		{"upper scheme", "HTTPS://frontdesk.backbar.run"},
		{"upper registrable", "https://frontdesk.BACKBAR.run"},
		{"trailing dot", "https://frontdesk.backbar.run."},
		{"trailing dot with port", "https://frontdesk.backbar.run.:8443"},
		// A different registrable domain.
		{"other domain", "https://frontdesk.evil.example"},
		{"suffix trick", "https://backbar.run.evil.example"},
		{"prefix trick", "https://evilbackbar.run"},
		{"hyphen trick", "https://frontdesk-backbar.run"},
		{"other tld", "https://frontdesk.backbar.com"},
		{"bare tld", "https://run"},
		{"punycode look-alike of the registrable domain", "https://frontdesk.xn--bckbar-cua.run"},
		{"unicode look-alike of the registrable domain", "https://frontdesk.bäckbar.run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := startup(t, cfg{FrameAncestor: val(tc.v)}); err == nil {
				t.Fatalf("FRAME_ANCESTOR=%q started the app; the design refuses it", tc.v)
			}
		})
	}
}

// The registrable domain is the public suffix plus one label, with the
// private section of the list honoured: two sites on github.io belong to two
// different people.
func TestFrameAncestorRegistrableDomainUsesThePublicSuffixList(t *testing.T) {
	cases := []struct {
		name, public, ancestor string
		ok                     bool
	}{
		{"github.io neighbours", "https://bookings.github.io", "https://frontdesk.github.io", false},
		{"github.io same owner", "https://bookings.club.github.io", "https://frontdesk.club.github.io", true},
		{"co.uk neighbours", "https://bookings.example.co.uk", "https://frontdesk.other.co.uk", false},
		{"co.uk same", "https://bookings.example.co.uk", "https://frontdesk.example.co.uk", true},
		{"co.uk suffix itself", "https://bookings.example.co.uk", "https://co.uk", false},
		{"vercel neighbours", "https://bookings.vercel.app", "https://frontdesk.vercel.app", false},
		{"apex desk", publicURL, "https://backbar.run", true},
		{"deeper desk", publicURL, "https://a.b.backbar.run", true},
		{"app on its apex", "https://backbar.run", desk, true},
		// An app whose own host has no registrable domain cannot name one.
		{"app on localhost", "https://localhost:8443", "https://frontdesk.localhost", false},
		{"app on an IP", "https://127.0.0.1:8443", "https://frontdesk.backbar.run", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := startup(t, cfg{PublicOrigin: tc.public, FrameAncestor: val(tc.ancestor)})
			if tc.ok && err != nil {
				t.Fatalf("PUBLIC_URL=%s FRAME_ANCESTOR=%s refused: %v", tc.public, tc.ancestor, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("PUBLIC_URL=%s FRAME_ANCESTOR=%s started the app", tc.public, tc.ancestor)
			}
		})
	}
}

// The design allows an origin with a port, and the port is part of the
// exact origin: it reaches the CSP and the redirect unchanged, and an origin
// without a port never turns into one that admits any port.
func TestFrameAncestorPortIsPartOfTheExactOrigin(t *testing.T) {
	for _, v := range []string{"https://frontdesk.backbar.run:8443", desk} {
		t.Run(v, func(t *testing.T) {
			a := mustStart(t, cfg{FrameAncestor: val(v)})
			r := a.get(t, "/boats", nil)
			csp := r.header.Get("Content-Security-Policy")
			if !strings.Contains(csp, "frame-ancestors "+v+";") {
				t.Fatalf("CSP does not name %s exactly: %s", v, csp)
			}
			if strings.Contains(csp, ":*") {
				t.Fatalf("CSP admits any port: %s", csp)
			}
			loc := a.get(t, "/boats", topLevel).header.Get("Location")
			if !strings.HasPrefix(loc, v+"/"+appName+"/") {
				t.Fatalf("redirect %q does not start at %s", loc, v)
			}
		})
	}
	for _, bad := range []string{
		"https://frontdesk.backbar.run:",
		"https://frontdesk.backbar.run:0",
		"https://frontdesk.backbar.run:65536",
		"https://frontdesk.backbar.run:99999",
		"https://frontdesk.backbar.run:abc",
		"https://frontdesk.backbar.run:+443",
		"https://frontdesk.backbar.run:8443:8443",
	} {
		t.Run("bad port "+bad, func(t *testing.T) {
			if _, _, err := startup(t, cfg{FrameAncestor: val(bad)}); err == nil {
				t.Fatalf("FRAME_ANCESTOR=%q started the app", bad)
			}
		})
	}
}

// Values that pass every listed refusal but whose host holds characters no
// DNS name has. The CSP header splits directives on ';', so a host such as
// "evil.example;x.backbar.run" would read to a browser as
// "frame-ancestors https://evil.example" followed by a junk directive: a
// clickjacking hole made of a value that has the right registrable domain,
// no space, no comma and no wildcard. The script and the Location header
// would carry the same characters. Only an LDH host grammar
// (letters, digits, hyphens, dots) closes this.
func TestFrameAncestorHostMustBeLettersDigitsHyphens(t *testing.T) {
	for _, v := range []string{
		"https://evil.example;x.backbar.run",
		"https://evil.example;.backbar.run",
		`https://x".backbar.run`,
		`https://x"+alert(1)+".backbar.run`,
		"https://x'.backbar.run",
		"https://x(1).backbar.run",
		"https://x+y.backbar.run",
		"https://x=y.backbar.run",
		"https://x&y.backbar.run",
		"https://x$y.backbar.run",
		"https://x!y.backbar.run",
		"https://x_y.backbar.run",
		"https://x<y.backbar.run",
		"https://x>y.backbar.run",
		"https://x%3By.backbar.run",
		"https://x%2Fy.backbar.run",
		"https://x .backbar.run",
		"https://x..backbar.run",
		"https://.backbar.run",
		"https://-x.backbar.run",
		"https://x-.backbar.run",
		"https://" + strings.Repeat("a", 64) + ".backbar.run",
		"https://" + strings.Repeat("a.", 130) + "backbar.run",
	} {
		t.Run(v, func(t *testing.T) {
			if _, _, err := startup(t, cfg{FrameAncestor: val(v)}); err == nil {
				t.Fatalf("FRAME_ANCESTOR=%q started the app; its host is not a DNS name", v)
			}
		})
	}
}

// A punycode label that is the operator's own subdomain shares the
// registrable domain, so the design accepts it. It must reach the CSP in its
// ASCII form, unchanged.
func TestFrameAncestorPunycodeSubdomainIsKeptAsIs(t *testing.T) {
	v := "https://xn--frntdesk-n2a.backbar.run"
	a := mustStart(t, cfg{FrameAncestor: val(v)})
	csp := a.get(t, "/boats", nil).header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors "+v+";") {
		t.Fatalf("CSP: %s", csp)
	}
}

// PublicOrigin is the one source of the app's origin, and it must be https;
// the app's name is required; the desk must not be the app itself; ":443"
// is refused rather than rewritten; whitespace is never trimmed.
func TestFrameAncestorRevisionRefusals(t *testing.T) {
	for name, c := range map[string]cfg{
		"http app":        {PublicOrigin: "http://bookings.backbar.run", FrameAncestor: val(desk)},
		"no app name":     {NoApp: true, FrameAncestor: val(desk)},
		"own origin":      {FrameAncestor: val(publicURL)},
		"own origin port": {PublicOrigin: "https://bookings.backbar.run:8443", FrameAncestor: val("https://bookings.backbar.run:8443")},
		"own origin :443": {PublicOrigin: publicURL + ":443", FrameAncestor: val(publicURL)},
		"explicit 443":    {FrameAncestor: val(desk + ":443")},
		"spaces only":     {FrameAncestor: val("  ")},
		"tab only":        {FrameAncestor: val("\t")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := startup(t, c); err == nil {
				t.Fatalf("%+v started the app", c)
			}
		})
	}
	// The same app on another port is a different origin, and allowed.
	if _, _, err := startup(t, cfg{FrameAncestor: val(publicURL + ":8443")}); err != nil {
		t.Fatalf("the app's host on another port refused: %v", err)
	}
}

// FromEnv and New apply the same rules.
func TestFrameNewMatchesFromEnv(t *testing.T) {
	for _, v := range []string{desk, "https://evil.example;x.backbar.run", publicURL, desk + ":443", "https://FrontDesk.backbar.run"} {
		_, _, envErr := startup(t, cfg{FrameAncestor: val(v)})
		_, newErr := newConfig(v, publicURL, appName, "")
		if (envErr == nil) != (newErr == nil) {
			t.Errorf("%q: FromEnv error %v, New error %v", v, envErr, newErr)
		}
	}
}
