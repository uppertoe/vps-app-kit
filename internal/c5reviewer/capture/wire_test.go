// target: internal/c5reviewer/capture (package capture_test)
//
// What the capture transport writes on the wire: no STARTTLS and no AUTH,
// an envelope that matches the message, headers that cannot be injected,
// a data section that cannot be smuggled, a 64 KiB ceiling, timeouts, and
// no mixing of two messages.
package capture_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/quotedprintable"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

// assertInsideDomain checks every transaction on srv: each envelope path
// and each address in From, To, Cc, Bcc, Reply-To and Sender parses as one
// address exactly at the domain.
func assertInsideDomain(t *testing.T, srv *fixture.Server) {
	t.Helper()
	at := func(where, a string) {
		if strings.Count(a, "@") != 1 || !strings.EqualFold(a[strings.IndexByte(a, '@')+1:], fixture.Domain) {
			t.Errorf("%s holds %q, outside %s", where, a, fixture.Domain)
		}
		for _, r := range a {
			if r < 0x21 || r > 0x7e {
				t.Errorf("%s holds a non-printable or non-ASCII character: %q", where, a)
				break
			}
		}
	}
	for _, tx := range srv.Txns() {
		at("MAIL FROM", tx.MailFrom)
		for _, r := range tx.Rcpts {
			at("RCPT TO", r)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(fixture.Unstuff(tx.Data)))
		if err != nil {
			t.Errorf("the listener cannot parse the message: %v", err)
			continue
		}
		for _, h := range []string{"From", "To", "Cc", "Bcc", "Reply-To", "Sender", "Resent-To", "Resent-From"} {
			for _, v := range msg.Header[h] {
				list, err := mail.ParseAddressList(v)
				if err != nil {
					t.Errorf("%s header %q does not parse: %v", h, v, err)
					continue
				}
				for _, a := range list {
					at(h+" header", a.Address)
				}
			}
		}
		for _, h := range []string{"Cc", "Bcc", "Resent-To", "Sender"} {
			if len(msg.Header[h]) > 0 {
				t.Errorf("message carries a %s header: %q", h, msg.Header[h])
			}
		}
	}
}

func sendOK(t *testing.T, m kitmail.Message) *fixture.Server {
	t.Helper()
	srv := fixture.NewServer(t)
	c, err := fixture.NewCapture(srv.Addr(), D)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(fixture.Bg(t), m); err != nil {
		t.Fatalf("send: %v", err)
	}
	srv.Close()
	return srv
}

// The server offers STARTTLS and AUTH; the capture transport uses neither,
// and nothing resembling a credential crosses the wire, even with SMTP
// credentials present in the environment.
func TestNoAuthAndNoCredentialOnTheWire(t *testing.T) {
	t.Setenv("SMTP_USERNAME", "AKIAREVIEWERUSERNAME")
	t.Setenv("SMTP_PASSWORD", "reviewer-password-must-not-appear")
	srv := sendOK(t, good())
	for _, c := range srv.Conns() {
		for _, cmd := range c.Commands {
			v := strings.ToUpper(strings.SplitN(cmd, " ", 2)[0])
			if v == "AUTH" || v == "STARTTLS" {
				t.Errorf("client sent %q on the capture transport", cmd)
			}
		}
	}
	raw := string(srv.AllRaw())
	for _, secret := range []string{"AKIAREVIEWERUSERNAME", "reviewer-password-must-not-appear", "AHJldmlld2Vy"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the wire carries %q", secret)
		}
	}
}

// The envelope is exactly the message's From and To: Reply-To is never a
// recipient, nothing is added, nothing is dropped, and one Send is one
// transaction.
func TestEnvelopeMatchesTheMessage(t *testing.T) {
	m := good()
	m.ReplyTo = &mail.Address{Address: "bookings@" + D}
	srv := sendOK(t, m)
	tx := srv.Txns()
	if len(tx) != 1 {
		t.Fatalf("%d transactions, want 1", len(tx))
	}
	if tx[0].MailFrom != m.From.Address {
		t.Errorf("MAIL FROM %q, want %q", tx[0].MailFrom, m.From.Address)
	}
	want := []string{m.To[0].Address}
	if !slices.Equal(tx[0].Rcpts, want) {
		t.Errorf("RCPT %q, want %q", tx[0].Rcpts, want)
	}
	assertInsideDomain(t, srv)
}

// Header injection through the subject, a name or an address, with CR, LF,
// NUL and the Unicode line breaks. Either Send refuses, or every header on
// the wire is printable ASCII and the header set is exactly the expected one.
func TestHeaderInjectionIsRefusedOrInert(t *testing.T) {
	breaks := map[string]string{
		"CR": "\r", "LF": "\n", "CRLF": "\r\n", "NUL": "\x00", "VT": "\v", "FF": "\f",
		"NEL": "\u0085", "LS": " ", "PS": " ",
	}
	inject := func(b string) string { return "x" + b + "Bcc: victim@evil.com" + b + "X-Injected: 1" }
	for bn, b := range breaks {
		cases := map[string]func(*kitmail.Message){
			"subject":   func(m *kitmail.Message) { m.Subject = inject(b) },
			"to name":   func(m *kitmail.Message) { m.To[0].Name = inject(b) },
			"from name": func(m *kitmail.Message) { m.From.Name = inject(b) },
			"reply name": func(m *kitmail.Message) {
				m.ReplyTo = &mail.Address{Name: inject(b), Address: "taylor.reid.bbbbbb@" + D}
			},
			"to address":   func(m *kitmail.Message) { m.To[0].Address = "p" + b + "Bcc: victim@evil.com@" + D },
			"from address": func(m *kitmail.Message) { m.From.Address = "f" + b + "x@" + D },
		}
		for cn, mut := range cases {
			t.Run(bn+"/"+cn, func(t *testing.T) {
				m := good()
				mut(&m)
				srv := fixture.NewServer(t)
				c, _ := fixture.NewCapture(srv.Addr(), D)
				err := c.Send(fixture.Bg(t), m)
				srv.Close()
				if b == "\r" || b == "\n" || b == "\r\n" {
					if !errors.Is(err, kitmail.ErrHeaderInjection) && err == nil {
						t.Fatalf("a line break in the %s was sent", cn)
					}
				}
				if err != nil {
					if len(srv.Conns()) != 0 {
						t.Errorf("refused after connecting")
					}
					return
				}
				for _, tx := range srv.Txns() {
					data := fixture.Unstuff(tx.Data)
					head := data[:bytes.Index(data, []byte("\r\n\r\n"))+2]
					for i, ch := range head {
						if (ch < 0x20 && ch != '\r' && ch != '\n' && ch != '\t') || ch > 0x7e {
							t.Errorf("header section byte %d is %#x", i, ch)
							break
						}
					}
					if fixture.BareLineBreaks(head) {
						t.Errorf("header section holds a bare CR or LF")
					}
					msg, err := mail.ReadMessage(bytes.NewReader(data))
					if err != nil {
						t.Fatalf("parse: %v", err)
					}
					for k := range msg.Header {
						if !slices.Contains([]string{"From", "To", "Reply-To", "Subject", "Date", "Message-Id",
							"Mime-Version", "Content-Type", "Content-Transfer-Encoding", fixture.TenantHeader}, k) {
							t.Errorf("unexpected header %q", k)
						}
					}
				}
				assertInsideDomain(t, srv)
			})
		}
	}
}

// SMTP smuggling: whatever the body holds, the data section has no bare CR
// or LF, a line holding only "." is stuffed, the listener sees exactly one
// transaction, and the body decodes to the text with line endings made CRLF.
func TestBodyCannotSmuggleASecondMessage(t *testing.T) {
	evil := "MAIL FROM:<x@evil.com>\r\nRCPT TO:<victim@evil.com>\r\nDATA\r\nSubject: smuggled\r\n\r\nhi\r\n.\r\n"
	for name, body := range map[string]string{
		"CRLF dot CRLF":      "a\r\n.\r\n" + evil,
		"LF dot LF":          "a\n.\n" + evil,
		"CR dot CR":          "a\r.\r" + evil,
		"LF dot CRLF":        "a\n.\r\n" + evil,
		"CRLF dot LF":        "a\r\n.\n" + evil,
		"leading dot line":   ".\r\n" + evil,
		"only a dot":         ".",
		"dot at a soft wrap": strings.Repeat("a", 75) + ".\r\n.",
		"NUL":                "a\x00b",
		"long line":          strings.Repeat(".", 2000),
	} {
		t.Run(name, func(t *testing.T) {
			m := good()
			m.Text = body
			srv := sendOK(t, m)
			conns := srv.Conns()
			if len(conns) != 1 {
				t.Fatalf("%d connections", len(conns))
			}
			mails := 0
			for _, c := range conns[0].Commands {
				if strings.HasPrefix(strings.ToUpper(c), "MAIL") {
					mails++
				}
			}
			if mails != 1 || len(conns[0].Txns) != 1 {
				t.Fatalf("%d MAIL commands and %d transactions; want one of each", mails, len(conns[0].Txns))
			}
			tx := conns[0].Txns[0]
			if fixture.BareLineBreaks(tx.Data) {
				t.Errorf("the data section holds a bare CR or LF; a lenient listener could end the data there")
			}
			for _, line := range strings.Split(string(tx.Data), "\r\n") {
				if line == "." {
					t.Errorf("an unstuffed lone dot reached the wire")
				}
				if len(line) > 998 {
					t.Errorf("a line of %d octets exceeds RFC 5321's limit", len(line))
				}
			}
			msg, err := mail.ReadMessage(bytes.NewReader(fixture.Unstuff(tx.Data)))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
			if err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"), "\n", "\r\n")
			// The dot-writer ends unterminated data with CRLF before the
			// final dot, so one trailing CRLF is the transport's, not the text's.
			if strings.TrimSuffix(string(got), "\r\n") != strings.TrimSuffix(want, "\r\n") {
				t.Errorf("body decodes to %q, want %q", got, want)
			}
		})
	}
}

// The rendered message is at most 64 KiB, counting the encoding's growth:
// 30 KiB of non-ASCII text renders to about three times that.
func TestSixtyFourKiBCeiling(t *testing.T) {
	m := good()
	m.Text = strings.Repeat("Sailing is fun.\n", 56<<10/16)
	sendOK(t, m)

	for name, text := range map[string]string{
		"ASCII over 64 KiB":            strings.Repeat("a", 64<<10),
		"non-ASCII growing past it":    strings.Repeat("é", 15<<10), // 30 KiB raw, ~90 KiB as QP
		"a long subject plus the text": strings.Repeat("b", 64<<10-200),
	} {
		t.Run(name, func(t *testing.T) {
			m := good()
			m.Text = text
			if name == "a long subject plus the text" {
				m.Subject = strings.Repeat("é", 2000)
			}
			refused(t, D, m)
		})
	}
}

// A listener that never answers cannot hold the sender past the context's
// deadline.
func TestSilentListenerTimesOut(t *testing.T) {
	srv := fixture.NewServer(t)
	srv.SetSilent(true)
	c, _ := fixture.NewCapture(srv.Addr(), D)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	err := c.Send(ctx, good())
	if err == nil {
		t.Fatal("sent to a silent listener")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("Send took %v with a 1 s deadline", d)
	}
}

// A listener that stalls after accepting DATA is cut off too.
func TestStallDuringDataTimesOut(t *testing.T) {
	srv := fixture.NewServer(t)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	srv.SetReply(func(verb string, n int) string {
		if verb == "DATA-END" {
			<-block
		}
		return ""
	})
	c, _ := fixture.NewCapture(srv.Addr(), D)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := c.Send(ctx, good()); err == nil {
		t.Fatal("no error from a stalled listener")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("Send took %v with a 1 s deadline", d)
	}
}

// If the listener refuses any one recipient, no DATA is sent: the message
// must not reach the recipients the listener did accept.
func TestListenerRefusingOneRecipientStopsTheMessage(t *testing.T) {
	for _, code := range []string{"550 5.1.1 no such persona", "451 4.3.0 try later"} {
		t.Run(code, func(t *testing.T) {
			srv := fixture.NewServer(t)
			srv.SetReply(func(verb string, n int) string {
				if verb == "RCPT" && n == 2 {
					return code
				}
				return ""
			})
			m := good()
			m.To = append(m.To, mail.Address{Address: "pat.lee.bbbbbb@" + D}, mail.Address{Address: "pat.lee.cccccc@" + D})
			c, _ := fixture.NewCapture(srv.Addr(), D)
			if err := c.Send(fixture.Bg(t), m); err == nil {
				t.Error("Send reported success with a refused recipient")
			}
			srv.Close()
			for _, cn := range srv.Conns() {
				for _, cmd := range cn.Commands {
					if strings.EqualFold(cmd, "DATA") {
						t.Errorf("DATA was sent after a recipient was refused")
					}
				}
			}
		})
	}
}

// Two visitors' messages sent at once through one transport never share a
// transaction, and neither's text or address appears in the other's.
func TestConcurrentMessagesNeverMix(t *testing.T) {
	srv := fixture.NewServer(t)
	c, _ := fixture.NewCapture(srv.Addr(), D)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			who := "pat.lee.aaaaa" + string(rune('a'+i))
			m := good()
			m.To = []mail.Address{{Address: who + "@" + D}}
			m.Subject = "for " + who
			m.Text = "secret-of-" + who
			if err := c.Send(fixture.Bg(t), m); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	srv.Close()
	tx := srv.Txns()
	if len(tx) != 20 {
		t.Fatalf("%d transactions, want 20", len(tx))
	}
	for _, x := range tx {
		if len(x.Rcpts) != 1 {
			t.Errorf("a transaction has %d recipients", len(x.Rcpts))
			continue
		}
		who := strings.TrimSuffix(x.Rcpts[0], "@"+D)
		body := string(x.Data)
		for i := range 20 {
			other := "pat.lee.aaaaa" + string(rune('a'+i))
			if other != who && strings.Contains(body, "secret-of-"+other+"\r") {
				t.Errorf("%s's message holds %s's text", who, other)
			}
		}
	}
}

// Finding F1. The capture listener must deliver only to "live personas"
// and "never let one visitor read another's mail" (spec 5.7, 9), but SMTP
// carries no workspace, and the domain rule admits every persona of every
// workspace. The transport should state the sending workspace, taken from
// the job's identity (gateway.From), never from the message, so the
// listener can refuse a recipient outside it. This test fails against the
// design as written.
func TestTheSendingWorkspaceIsStatedFromTheIdentity(t *testing.T) {
	srv := fixture.NewServer(t)
	c, _ := fixture.NewCapture(srv.Addr(), D)
	ctx := verified.Mark(gateway.WithIdentity(fixture.Bg(t), gateway.Identity{Tenant: "ws-a"}), "ws-a")
	m := good()
	m.Subject = "hello"
	if err := c.Send(ctx, m); err != nil {
		t.Fatal(err)
	}
	// No identity: the header is absent, never empty-and-trusted.
	if err := c.Send(fixture.Bg(t), m); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	tx := srv.Txns()
	if len(tx) != 2 {
		t.Fatalf("%d transactions", len(tx))
	}
	for i, want := range []string{"ws-a", ""} {
		msg, err := mail.ReadMessage(bytes.NewReader(fixture.Unstuff(tx[i].Data)))
		if err != nil {
			t.Fatal(err)
		}
		got := msg.Header[fixture.TenantHeader]
		switch {
		case want == "" && len(got) != 0:
			t.Errorf("a message sent with no identity names a workspace: %q", got)
		case want != "" && (len(got) != 1 || got[0] != want):
			t.Errorf("%s = %q, want exactly [%q]", fixture.TenantHeader, got, want)
		}
	}
}
