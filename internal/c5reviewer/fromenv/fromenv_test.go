// target: internal/c5reviewer/fromenv (package fromenv_test)
//
// mail.FromEnv (design section 2): which transport each setting chooses,
// refusal of unknown values, and refusal at start-up of a capture
// transport that could never be used safely.
package fromenv_test

import (
	"io"
	"log/slog"
	"net/mail"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

var settings = []string{"MAIL_TRANSPORT", "SMTP_HOST", "SMTP_PORT", "SMTP_USERNAME", "SMTP_PASSWORD",
	"MAIL_CAPTURE_ADDR", "MAIL_CAPTURE_DOMAIN"}

func env(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range settings {
		t.Setenv(k, "") // t.Setenv restores; an empty value reads as unset
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestNothingSetIsLog(t *testing.T) {
	env(t, nil)
	s, err := fixture.FromEnv(quiet())
	if err != nil || fixture.Kind(s) != "log" {
		t.Fatalf("got %T, %v; want the log transport", s, err)
	}
}

func TestSMTPHostDefaultsToSES(t *testing.T) {
	env(t, map[string]string{"SMTP_HOST": "email-smtp.ap-southeast-2.amazonaws.com", "SMTP_PORT": "587",
		"SMTP_USERNAME": "u", "SMTP_PASSWORD": "p"})
	s, err := fixture.FromEnv(quiet())
	if err != nil || fixture.Kind(s) != "smtp" {
		t.Fatalf("got %T, %v", s, err)
	}
	want := kitmail.SMTP{Host: "email-smtp.ap-southeast-2.amazonaws.com", Port: 587, Username: "u", Password: "p"}
	if got := fixture.SMTPOf(s); got != want {
		t.Errorf("SMTP %+v, want %+v", got, want)
	}
}

func TestExplicitChoices(t *testing.T) {
	cases := []struct {
		name string
		kv   map[string]string
		want string
	}{
		{"ses", map[string]string{"MAIL_TRANSPORT": "ses", "SMTP_HOST": "smtp.example.com"}, "smtp"},
		{"log beats SMTP_HOST", map[string]string{"MAIL_TRANSPORT": "log", "SMTP_HOST": "smtp.example.com"}, "log"},
		{"capture beats SMTP_HOST", map[string]string{"MAIL_TRANSPORT": "capture", "SMTP_HOST": "smtp.example.com",
			"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": fixture.Domain}, "capture"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env(t, c.kv)
			s, err := fixture.FromEnv(quiet())
			if err != nil || fixture.Kind(s) != c.want {
				t.Fatalf("got %T, %v; want %s", s, err, c.want)
			}
		})
	}
	env(t, cases[2].kv)
	s, _ := fixture.FromEnv(quiet())
	if a, d := fixture.CaptureOf(s); a != "frontdesk:2525" || d != fixture.Domain {
		t.Errorf("capture %q %q", a, d)
	}
}

// An unknown value is an error. Values that are almost right are unknown
// too: a typo must never fall through to the default (which, with
// SMTP_HOST set, is real delivery through SES).
func TestUnknownTransportIsRefused(t *testing.T) {
	for _, v := range []string{"smtp", "SES", "Capture", "CAPTURE", " capture", "capture ", "captured",
		"logs", "none", "off", "true", "capture,ses", "capture\n"} {
		t.Run(v, func(t *testing.T) {
			env(t, map[string]string{"MAIL_TRANSPORT": v, "SMTP_HOST": "smtp.example.com",
				"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": fixture.Domain})
			if s, err := fixture.FromEnv(quiet()); err == nil {
				t.Errorf("MAIL_TRANSPORT=%q chose %T", v, s)
			}
		})
	}
}

// A capture transport that Send would refuse is refused at start-up, so
// an app with a bad setting fails to start rather than failing every
// message later. Missing settings are refused too, never defaulted.
func TestBadCaptureSettingsAreRefusedAtStartUp(t *testing.T) {
	for name, kv := range map[string]map[string]string{
		"no addr":            {"MAIL_CAPTURE_DOMAIN": fixture.Domain},
		"no domain":          {"MAIL_CAPTURE_ADDR": "frontdesk:2525"},
		"public domain":      {"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": "example.com"},
		"real domain":        {"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": "example.org"},
		"dotted addr":        {"MAIL_CAPTURE_ADDR": "smtp.gmail.com:25", "MAIL_CAPTURE_DOMAIN": fixture.Domain},
		"public addr":        {"MAIL_CAPTURE_ADDR": "8.8.8.8:25", "MAIL_CAPTURE_DOMAIN": fixture.Domain},
		"metadata addr":      {"MAIL_CAPTURE_ADDR": "169.254.169.254:25", "MAIL_CAPTURE_DOMAIN": fixture.Domain},
		"addr without port":  {"MAIL_CAPTURE_ADDR": "frontdesk", "MAIL_CAPTURE_DOMAIN": fixture.Domain},
		"domain with a port": {"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": fixture.Domain + ":25"},
	} {
		t.Run(name, func(t *testing.T) {
			kv["MAIL_TRANSPORT"] = "capture"
			env(t, kv)
			if s, err := fixture.FromEnv(quiet()); err == nil {
				t.Errorf("FromEnv chose %T", s)
			}
		})
	}
}

// Capture settings present while MAIL_TRANSPORT is unset and SMTP_HOST is
// set: the default rule would pick SES, so a demonstration that forgot
// MAIL_TRANSPORT would mail through SES. Mixed signals must be refused
// (finding F7).
func TestCaptureSettingsWithoutTransportAreNotSilentlySES(t *testing.T) {
	env(t, map[string]string{"SMTP_HOST": "email-smtp.ap-southeast-2.amazonaws.com",
		"MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": fixture.Domain})
	s, err := fixture.FromEnv(quiet())
	if err == nil && fixture.Kind(s) == "smtp" {
		t.Errorf("capture settings were present and FromEnv chose SES")
	}
}

func TestSESWithoutHostIsRefused(t *testing.T) {
	env(t, map[string]string{"MAIL_TRANSPORT": "ses"})
	if s, err := fixture.FromEnv(quiet()); err == nil {
		t.Errorf("MAIL_TRANSPORT=ses with no SMTP_HOST chose %T", s)
	}
}

func TestBadPortIsRefused(t *testing.T) {
	for _, p := range []string{"abc", "-1", "0x24b", "99999", "587 "} {
		env(t, map[string]string{"SMTP_HOST": "smtp.example.com", "SMTP_PORT": p})
		if s, err := fixture.FromEnv(quiet()); err == nil {
			t.Errorf("SMTP_PORT=%q chose %+v", p, fixture.SMTPOf(s))
		}
	}
}

// FromEnv never logs a credential, whatever it chooses.
func TestFromEnvNeverLogsTheCredential(t *testing.T) {
	var b strings.Builder
	lg := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, tr := range []string{"", "ses", "capture", "log", "bogus"} {
		env(t, map[string]string{"MAIL_TRANSPORT": tr, "SMTP_HOST": "smtp.example.com", "SMTP_USERNAME": "AKIAUSERMARK",
			"SMTP_PASSWORD": "pw-mark-123", "MAIL_CAPTURE_ADDR": "frontdesk:2525", "MAIL_CAPTURE_DOMAIN": fixture.Domain})
		s, err := fixture.FromEnv(lg)
		if err != nil && (strings.Contains(err.Error(), "pw-mark-123") || strings.Contains(err.Error(), "AKIAUSERMARK")) {
			t.Errorf("FromEnv's error names a credential")
		}
		if s != nil && fixture.Kind(s) == "log" {
			_ = s.Send(t.Context(), kitmail.Message{From: mail.Address{Address: "a@" + fixture.Domain},
				To: []mail.Address{{Address: "taylor.reid.bbbbbb@" + fixture.Domain}}, Subject: "s", Text: "t"})
		}
	}
	if strings.Contains(b.String(), "pw-mark-123") || strings.Contains(b.String(), "AKIAUSERMARK") {
		t.Errorf("the log holds a credential: %s", b.String())
	}
}

// FromEnv's capture transport carries no credential on the wire even
// though SMTP credentials are set in the same environment.
func TestCaptureFromEnvIgnoresSMTPCredentials(t *testing.T) {
	srv := fixture.NewServer(t)
	env(t, map[string]string{"MAIL_TRANSPORT": "capture", "SMTP_HOST": "smtp.example.com", "SMTP_USERNAME": "AKIAUSERMARK",
		"SMTP_PASSWORD": "pw-mark-123", "MAIL_CAPTURE_ADDR": srv.Addr(), "MAIL_CAPTURE_DOMAIN": fixture.Domain})
	s, err := fixture.FromEnv(quiet())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(fixture.Bg(t), kitmail.Message{From: mail.Address{Address: "a@" + fixture.Domain},
		To: []mail.Address{{Address: "taylor.reid.bbbbbb@" + fixture.Domain}}, Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	raw := string(srv.AllRaw())
	if strings.Contains(raw, "AUTH") || strings.Contains(raw, "pw-mark-123") || strings.Contains(raw, "AKIAUSERMARK") {
		t.Errorf("credentials or AUTH on the capture wire: %q", raw)
	}
}
