// target: internal/c6reviewer/settings (package settings_test)
//
// EVENTS_URL and EVENTS_TOKEN (design, "Settings"): EVENTS_URL must be
// http://<host>:<port>/<path>, host a single Docker service name or a
// private IP (C5's capture rule), with no user info, query or fragment;
// EVENTS_TOKEN at least 32 bytes; both unset means off; one without the
// other refuses to start. The design says http, so https is refused: the
// endpoint is on an internal Docker network, as C5's capture listener is.
// The same rules hold for options built by hand and given to events.New.
package settings_test

import (
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

var goodURLs = []string{
	"http://frontdesk:8080/events",
	"http://front-desk:80/e",
	"http://FrontDesk:8080/events", // DNS names compare without case, as in C5
	"http://10.0.0.5:80/events",
	"http://172.16.0.1:8080/e",
	"http://172.31.255.254:8080/e",
	"http://192.168.1.2:9000/a/b",
	"http://127.0.0.1:8080/events",
	"http://[fd00::1]:8080/events",
	"http://[::1]:8080/events",
}

var badURLs = map[string]string{
	"https":                      "https://frontdesk:8080/events",
	"upper-case HTTPS":           "HTTPS://frontdesk:8080/events",
	"ftp":                        "ftp://frontdesk:21/events",
	"file":                       "file:///var/run/events",
	"ws":                         "ws://frontdesk:8080/events",
	"unix":                       "unix:///run/frontdesk.sock",
	"no scheme":                  "frontdesk:8080/events",
	"scheme-relative":            "//frontdesk:8080/events",
	"opaque":                     "http:frontdesk:8080/events",
	"dotted name":                "http://frontdesk.internal:8080/events",
	"public name":                "http://example.com:80/events",
	"trailing-dot name":          "http://frontdesk.:8080/events",
	"public IPv4":                "http://8.8.8.8:80/events",
	"metadata service":           "http://169.254.169.254:80/latest/meta-data",
	"link-local IPv6":            "http://[fe80::1]:80/events",
	"zoned IPv6":                 "http://[fe80::1%25eth0]:80/events",
	"carrier-grade NAT":          "http://100.64.0.1:80/events",
	"unspecified":                "http://0.0.0.0:80/events",
	"unspecified IPv6":           "http://[::]:80/events",
	"IPv4-mapped private":        "http://[::ffff:10.0.0.1]:80/events",
	"just outside 172.16/12":     "http://172.32.0.1:80/events",
	"public IPv6":                "http://[2001:4860:4860::8888]:80/events",
	"decimal IPv4":               "http://2130706433:80/events",
	"hex IPv4":                   "http://0x7f000001:80/events",
	"short IPv4":                 "http://127.1:80/events",
	"name in brackets":           "http://[frontdesk]:80/events",
	"name over 63":               "http://" + strings.Repeat("a", 64) + ":80/events",
	"name starting with a digit": "http://1frontdesk:80/events",
	"name with underscore":       "http://front_desk:80/events",
	"name ending in hyphen":      "http://frontdesk-:80/events",
	"non-ASCII name":             "http://frоntdesk:80/events",
	"user info":                  "http://user:pass@frontdesk:8080/events",
	"user only":                  "http://user@frontdesk:8080/events",
	"empty user info":            "http://@frontdesk:8080/events",
	"user info hiding a host":    "http://frontdesk:8080@example.com:80/events",
	"query":                      "http://frontdesk:8080/events?x=1",
	"empty query":                "http://frontdesk:8080/events?",
	"fragment":                   "http://frontdesk:8080/events#f",
	"empty fragment":             "http://frontdesk:8080/events#",
	"no port":                    "http://frontdesk/events",
	"empty port":                 "http://frontdesk:/events",
	"port 0":                     "http://frontdesk:0/events",
	"port 65536":                 "http://frontdesk:65536/events",
	"port with a leading zero":   "http://frontdesk:080/events",
	"port with a sign":           "http://frontdesk:+80/events",
	"no path":                    "http://frontdesk:8080",
	"leading space":              " http://frontdesk:8080/events",
	"trailing newline":           "http://frontdesk:8080/events\n",
	"CRLF in the path":           "http://frontdesk:8080/events\r\nX-Evil: 1",
	"backslash":                  "http://frontdesk:8080\\@example.com/events",
}

const shortToken = "0123456789abcdef0123456789abcde" // 31 bytes

var badTokens = map[string]string{
	"31 bytes":        shortToken,
	"empty":           "",
	"CRLF":            strings.Repeat("a", 32) + "\r\nX-Evil: 1",
	"LF":              strings.Repeat("a", 32) + "\n",
	"NUL":             strings.Repeat("a", 32) + "\x00",
	"space inside":    strings.Repeat("a", 16) + " " + strings.Repeat("a", 16),
	"tab":             strings.Repeat("a", 32) + "\t",
	"DEL":             strings.Repeat("a", 32) + "\x7f",
	"non-ASCII":       strings.Repeat("a", 32) + "é",
	"31 bytes padded": " " + shortToken,
}

func setEnv(t *testing.T, url, token string) {
	t.Setenv("EVENTS_URL", url)
	t.Setenv("EVENTS_TOKEN", token)
}

func TestGoodURLsAccepted(t *testing.T) {
	for _, u := range goodURLs {
		setEnv(t, u, fixture.Token)
		o, err := fixture.FromEnv()
		if err != nil {
			t.Errorf("FromEnv refused %q: %v", u, err)
			continue
		}
		if !fixture.Configured(o) {
			t.Errorf("%q: FromEnv returned options that are off", u)
		}
	}
}

// Each refusal holds at FromEnv and again at events.New with the same
// options built by hand, since an app need not use FromEnv.
func TestBadURLsRefused(t *testing.T) {
	for why, u := range badURLs {
		setEnv(t, u, fixture.Token)
		if _, err := fixture.FromEnv(); err == nil {
			t.Errorf("FromEnv accepted %s: %q", why, u)
		} else if strings.Contains(err.Error(), "pass") && strings.Contains(u, "pass@") {
			t.Errorf("the refusal echoes the URL's password: %v", err)
		}
		q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
		if _, err := fixture.New(q, fixture.TeamScopedWith(t, "events: [booking.made]\n"), fixture.Options(u, fixture.Token)); err == nil {
			t.Errorf("events.New accepted %s by hand: %q", why, u)
		}
	}
}

func TestTokenRules(t *testing.T) {
	setEnv(t, "http://frontdesk:8080/events", strings.Repeat("k", 32))
	if _, err := fixture.FromEnv(); err != nil {
		t.Errorf("a 32-byte token was refused: %v", err)
	}
	for why, tok := range badTokens {
		if tok == "" {
			continue // one without the other, below
		}
		if !strings.Contains(tok, "\x00") { // the environment cannot hold a NUL
			setEnv(t, "http://frontdesk:8080/events", tok)
			_, err := fixture.FromEnv()
			if err == nil {
				t.Errorf("FromEnv accepted a token with %s", why)
			} else if len(tok) >= 8 && strings.Contains(err.Error(), tok[:8]) {
				t.Errorf("the refusal echoes the token: %v", err)
			}
		}
		q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
		if _, err := fixture.New(q, fixture.TeamScopedWith(t, "events: [booking.made]\n"), fixture.Options("http://frontdesk:8080/events", tok)); err == nil {
			t.Errorf("events.New accepted a token with %s by hand", why)
		}
	}
}

// The token never appears in any refusal, whatever else is wrong.
func TestRefusalsNeverEchoTheToken(t *testing.T) {
	for why, u := range badURLs {
		setEnv(t, u, fixture.Token)
		if _, err := fixture.FromEnv(); err != nil && strings.Contains(err.Error(), fixture.Token[4:20]) {
			t.Errorf("%s: the refusal holds the token: %v", why, err)
		}
	}
}

func TestOneWithoutTheOtherRefused(t *testing.T) {
	for _, c := range []struct{ url, tok string }{
		{"http://frontdesk:8080/events", ""},
		{"", fixture.Token},
	} {
		setEnv(t, c.url, c.tok)
		if _, err := fixture.FromEnv(); err == nil {
			t.Errorf("FromEnv accepted URL %q with token set %v", c.url, c.tok != "")
		}
		q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
		if _, err := fixture.New(q, fixture.TeamScopedWith(t, "events: [booking.made]\n"), fixture.Options(c.url, c.tok)); err == nil {
			t.Errorf("events.New accepted URL %q with token set %v", c.url, c.tok != "")
		}
	}
}

// Both unset: events are off. New succeeds, Emit returns nil, and nothing
// is enqueued or sent, for a declared name with a valid team.
func TestBothUnsetIsOff(t *testing.T) {
	t.Setenv("EVENTS_URL", "")
	t.Setenv("EVENTS_TOKEN", "")
	o, err := fixture.FromEnv()
	if err != nil {
		t.Fatalf("FromEnv with both empty: %v", err)
	}
	if fixture.Configured(o) {
		t.Fatal("options are on with both unset")
	}
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 1)
	e, err := fixture.New(q, fixture.TeamScopedWith(t, fixture.AllEvents), o)
	if err != nil {
		t.Fatalf("events.New refused events off: %v", err)
	}
	fixture.Start(t, q)
	for _, n := range fixture.Vocabulary() {
		if err := fixture.Emit(fixture.Member("alpha"), e, n); err != nil {
			t.Errorf("Emit with events off: %v", err)
		}
	}
	// An undeclared Name is still a programming error, on or off.
	e2, _ := fixture.New(q2(t), fixture.TeamScopedWith(t, "events: [booking.made]\n"), o)
	if e2 != nil {
		if err := fixture.Emit(fixture.Member("alpha"), e2, events.AccessRefused); err == nil {
			t.Error("with events off, an undeclared Name was accepted; an app would ship the mistake unseen (finding: off hides refusals)")
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(fixture.Rows(t, db, "")); n != 0 {
		t.Errorf("%d jobs with events off", n)
	}
}

func q2(t *testing.T) *jobsQueue {
	q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
	return q
}
