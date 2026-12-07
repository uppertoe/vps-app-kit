// target: internal/c5reviewer/queue (package queue_test)
//
// Sending through the job queue (design section 3): validation in the
// request, the tenant beside the job, expiry, retry classes, and nothing of
// the message left in kit_jobs, its log or its file once the job finishes.
package queue_test

import (
	"bytes"
	"context"
	"errors"
	"net/mail"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

const (
	D       = fixture.Domain
	persona = "jamie.chen.zq7k2m@" + fixture.Domain
	subject = "Subject-Marker-7Q2"
	text    = "Body-Marker-9X4 your mooring is booked"
)

// Every way the message could show up in stored or logged text.
var markers = []string{persona, "jamie.chen.zq7k2m", subject, "Body-Marker-9X4", "Subject=2DMarker", "Body=2DMarker"}

func msg() kitmail.Message {
	return kitmail.Message{
		From:    mail.Address{Name: "Front desk", Address: "frontdesk@" + D},
		To:      []mail.Address{{Name: "Pat", Address: persona}},
		Subject: subject,
		Text:    text,
	}
}

func setup(t *testing.T, maxAttempts int) (*fixture.Server, *jobs.Queue, fixture.Mailer, *fixture.LogBuf, func() []fixture.Row) {
	t.Helper()
	srv := fixture.NewServer(t)
	db := fixture.OpenDB(t)
	q, lb := fixture.NewQueue(t, db, maxAttempts)
	s, err := fixture.NewCapture(srv.Addr(), D)
	if err != nil {
		t.Fatal(err)
	}
	m := fixture.NewMailer(q, s)
	return srv, q, m, lb, func() []fixture.Row { return fixture.Rows(t, db, fixture.MailKind) }
}

func noMarkers(t *testing.T, where, s string) {
	t.Helper()
	for _, m := range markers {
		if strings.Contains(s, m) {
			t.Errorf("%s holds %q", where, m)
		}
	}
}

// A message the transport would refuse fails in the request, and nothing
// is enqueued: an outside address is never written to kit_jobs. This
// needs the Mailer to apply the transport's own rules (finding F2), not
// only Message.validate.
func TestMailerRefusesInTheRequestAndEnqueuesNothing(t *testing.T) {
	bad := map[string]func(*kitmail.Message){
		"outside recipient": func(m *kitmail.Message) { m.To = []mail.Address{{Address: "victim@example.com"}} },
		"outside sender":    func(m *kitmail.Message) { m.From.Address = "x@example.com" },
		"outside reply-to":  func(m *kitmail.Message) { m.ReplyTo = &mail.Address{Address: "x@example.com"} },
		"header injection":  func(m *kitmail.Message) { m.Subject = "a\r\nBcc: victim@example.com" },
		"eleven recipients": func(m *kitmail.Message) {
			for i := range 10 {
				m.To = append(m.To, mail.Address{Address: "p" + string(rune('a'+i)) + "@" + D})
			}
		},
		"over 64 KiB":  func(m *kitmail.Message) { m.Text = strings.Repeat("a", 70<<10) },
		"no recipient": func(m *kitmail.Message) { m.To = nil },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			srv, _, mailer, _, rows := setup(t, 3)
			m := msg()
			mut(&m)
			if err := mailer.Send(fixture.InTenant("ws-a"), m); err == nil {
				t.Errorf("Mailer.Send accepted it")
			}
			if r := rows(); len(r) != 0 {
				t.Errorf("%d job(s) enqueued for a refused message", len(r))
			}
			srv.Close()
			if len(srv.Conns()) != 0 {
				t.Errorf("Mailer.Send connected")
			}
		})
	}
}

// Mailer.Send never sends inline: with no worker running, the listener
// sees nothing, and exactly one kit.mail job waits with the request's
// tenant in its own column.
func TestMailerEnqueuesWithTheRequestsTenant(t *testing.T) {
	srv, _, mailer, _, rows := setup(t, 3)
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	r := rows()
	if len(r) != 1 {
		t.Fatalf("%d jobs", len(r))
	}
	if !r[0].Tenant.Valid || r[0].Tenant.String != "ws-a" {
		t.Errorf("tenant %+v, want ws-a", r[0].Tenant)
	}
	if r[0].State != "queued" {
		t.Errorf("state %q", r[0].State)
	}
	if bytes.Contains(r[0].Payload, []byte("ws-a")) {
		t.Errorf("the payload names the tenant; the queue keeps it in its own column only")
	}
	srv.Close()
	if len(srv.Conns()) != 0 {
		t.Errorf("Mailer.Send connected inline")
	}
}

// Expiring a tenant deletes its unsent mail and keeps everyone else's.
func TestExpiryDeletesTheTenantsUnsentMail(t *testing.T) {
	srv := fixture.NewServer(t)
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 3)
	s, _ := fixture.NewCapture(srv.Addr(), D)
	mailer := fixture.NewMailer(q, s)
	for _, ten := range []string{"ws-a", "ws-a", "ws-b"} {
		if err := mailer.Send(fixture.InTenant(ten), msg()); err != nil {
			t.Fatal(err)
		}
	}
	if err := mailer.Send(context.Background(), msg()); err != nil {
		t.Fatal(err)
	}
	if err := fixture.ExpireTenant(context.Background(), q, db, "ws-a"); err != nil {
		t.Fatal(err)
	}
	var tenants []string
	for _, r := range fixture.Rows(t, db, fixture.MailKind) {
		tenants = append(tenants, r.Tenant.String)
	}
	if strings.Join(tenants, ",") != "ws-b," {
		t.Errorf("after expiring ws-a the queue holds tenants %q, want ws-b and the untenanted job", tenants)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "the remaining jobs", func() bool { return len(srv.Txns()) == 2 })
	time.Sleep(100 * time.Millisecond)
	if n := len(srv.Txns()); n != 2 {
		t.Errorf("%d messages sent after expiry, want 2", n)
	}
}

// The job runs in its tenant: the transport sees the job's tenant on ctx,
// so the workspace header (finding F1) comes from the queue's column.
func TestTheJobSendsAsItsTenant(t *testing.T) {
	srv, q, mailer, _, rows := setup(t, 3)
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "done", func() bool { r := rows(); return len(r) == 1 && r[0].State == "done" })
	srv.Close()
	tx := srv.Txns()
	if len(tx) != 1 {
		t.Fatalf("%d transactions", len(tx))
	}
	if !bytes.Contains(tx[0].Data, []byte(fixture.TenantHeader+": ws-a\r\n")) {
		t.Errorf("the message does not state its workspace ws-a")
	}
}

// After success the payload is empty and nothing of the message is left
// in kit_jobs or the queue's log.
func TestDoneJobKeepsNothingOfTheMessage(t *testing.T) {
	srv, q, mailer, lb, rows := setup(t, 3)
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "done", func() bool { r := rows(); return len(r) == 1 && r[0].State == "done" })
	r := rows()[0]
	if len(r.Payload) != 0 && string(r.Payload) != "{}" && string(r.Payload) != "null" {
		t.Errorf("a done mail job keeps a payload of %d bytes", len(r.Payload))
	}
	noMarkers(t, "payload", string(r.Payload))
	noMarkers(t, "last_error", r.LastError.String)
	noMarkers(t, "the queue's log", lb.String())
	srv.Close()
}

// A permanent refusal (5xx) is tried once and marked failed; nothing of
// the message is left, and last_error keeps a class, not the reply text
// (which here echoes the address, as real servers do).
func TestPermanentFailureIsNotRetriedAndKeepsNothing(t *testing.T) {
	for _, at := range []string{"GREETING", "MAIL", "RCPT", "DATA", "DATA-END"} {
		t.Run(at, func(t *testing.T) {
			srv, q, mailer, lb, rows := setup(t, 4)
			srv.SetReply(func(verb string, n int) string {
				if verb == at {
					return "550 5.1.1 <" + persona + "> " + subject + " refused"
				}
				return ""
			})
			if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
				t.Fatal(err)
			}
			fixture.Start(t, q)
			fixture.Eventually(t, "failed", func() bool { r := rows(); return len(r) == 1 && r[0].State == "failed" })
			r := rows()[0]
			if r.Attempts != 1 {
				t.Errorf("a 5xx at %s was tried %d times, want 1", at, r.Attempts)
			}
			if len(srv.Conns()) != 1 {
				t.Errorf("%d connections for a permanent failure", len(srv.Conns()))
			}
			if len(r.Payload) != 0 && string(r.Payload) != "{}" && string(r.Payload) != "null" {
				t.Errorf("a failed mail job keeps a payload of %d bytes", len(r.Payload))
			}
			if !r.LastError.Valid || r.LastError.String == "" {
				t.Errorf("a failed mail job records no error class at all")
			}
			noMarkers(t, "last_error", r.LastError.String)
			noMarkers(t, "the queue's log", lb.String())
		})
	}
}

// A temporary failure (4xx, or no listener) is retried until the attempts
// are spent. While it waits between attempts, last_error and the log must
// already hold no address or text (finding F4: the design wipes only "when
// such a job finishes").
func TestTemporaryFailureIsRetriedAndLeaksNothingMeanwhile(t *testing.T) {
	for _, at := range []string{"GREETING", "MAIL", "RCPT", "DATA", "DATA-END"} {
		t.Run(at, func(t *testing.T) {
			srv, q, mailer, lb, rows := setup(t, 3)
			srv.SetReply(func(verb string, n int) string {
				if verb == at {
					return "451 4.3.0 <" + persona + "> " + subject + " busy"
				}
				return ""
			})
			if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
				t.Fatal(err)
			}
			fixture.Start(t, q)
			checked := false
			fixture.Eventually(t, "failed", func() bool {
				r := rows()
				if !checked && len(r) == 1 && r[0].State == "queued" && r[0].Attempts > 0 {
					checked = true
					noMarkers(t, "last_error between attempts", r[0].LastError.String)
				}
				return len(r) == 1 && r[0].State == "failed"
			})
			r := rows()[0]
			if r.Attempts != 3 {
				t.Errorf("a 4xx at %s was tried %d times, want 3", at, r.Attempts)
			}
			if n := len(srv.Conns()); n != 3 {
				t.Errorf("%d connections, want 3", n)
			}
			noMarkers(t, "last_error", r.LastError.String)
			noMarkers(t, "the queue's log", lb.String())
		})
	}
}

func TestNoListenerIsTemporary(t *testing.T) {
	srv, q, mailer, lb, rows := setup(t, 3)
	srv.Close() // connection refused from now on
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "failed", func() bool { r := rows(); return len(r) == 1 && r[0].State == "failed" })
	if r := rows()[0]; r.Attempts != 3 {
		t.Errorf("a refused connection was tried %d times, want 3", r.Attempts)
	}
	noMarkers(t, "the queue's log", lb.String())
}

// Once the listener has answered 250 to the end of data, the message is
// delivered; a lost QUIT reply must not make the job retry and deliver it
// twice. (mail.SMTP today returns c.Quit()'s error.)
func TestLostQuitAfterAcceptedDataIsNotRetried(t *testing.T) {
	srv, q, mailer, _, rows := setup(t, 3)
	srv.SetReply(func(verb string, n int) string {
		if verb == "QUIT" {
			return "-"
		}
		return ""
	})
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "finished", func() bool {
		r := rows()
		return len(r) == 1 && (r[0].State == "done" || r[0].State == "failed")
	})
	time.Sleep(100 * time.Millisecond)
	if n := len(srv.Txns()); n != 1 {
		t.Errorf("the message was delivered %d times", n)
	}
	if r := rows()[0]; r.State != "done" {
		t.Errorf("state %q, want done", r.State)
	}
}

// A message the transport accepts directly is also accepted through the
// queue: the 64 KiB rendered limit and jobs.MaxPayload (64 KiB of JSON)
// must agree (finding F5). '<', '>' and '&' render as one byte each but
// JSON-escape to six.
func TestQueueAcceptsWhatTheTransportAccepts(t *testing.T) {
	m := msg()
	m.Text = strings.Repeat("<a&b>\n", 30<<10/6) // 30 KiB rendered, ~130 KiB as JSON
	srv := fixture.NewServer(t)
	s, _ := fixture.NewCapture(srv.Addr(), D)
	if err := s.Send(fixture.Bg(t), m); err != nil {
		t.Fatalf("the transport refused it: %v", err)
	}
	_, _, mailer, _, _ := setup(t, 3)
	if err := mailer.Send(fixture.InTenant("ws-a"), m); err != nil {
		t.Errorf("the queue refused a message the transport accepts (payload limit: %v): %v", errors.Is(err, jobs.ErrInvalid), err)
	}
}

// The worker that died during the final attempt: the reclaim path marks
// the job failed without running it, and must wipe the payload too.
func TestReclaimedFinalAttemptAlsoWipes(t *testing.T) {
	srv := fixture.NewServer(t)
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 1)
	s, _ := fixture.NewCapture(srv.Addr(), D)
	mailer := fixture.NewMailer(q, s)
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE kit_jobs SET state = 'running', attempts = 1, locked_by = 'dead', locked_until = 0`); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "failed", func() bool {
		r := fixture.Rows(t, db, fixture.MailKind)
		return len(r) == 1 && r[0].State == "failed"
	})
	r := fixture.Rows(t, db, fixture.MailKind)[0]
	noMarkers(t, "payload after reclaim", string(r.Payload))
	if len(srv.Conns()) != 0 {
		t.Errorf("a reclaimed final attempt was sent")
	}
}

// After the job finishes, the message is not recoverable from the
// database file or its WAL either: an UPDATE leaves the old row in freed
// pages unless secure_delete is on (finding F6).
func TestNoResidueInTheDatabaseFiles(t *testing.T) {
	srv := fixture.NewServer(t)
	db, path := fixture.OpenDBAt(t)
	q, _ := fixture.NewQueue(t, db, 3)
	s, _ := fixture.NewCapture(srv.Addr(), D)
	mailer := fixture.NewMailer(q, s)
	if err := mailer.Send(fixture.InTenant("ws-a"), msg()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "done", func() bool {
		r := fixture.Rows(t, db, fixture.MailKind)
		return len(r) == 1 && r[0].State == "done"
	})
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, m := range []string{persona, "Body-Marker-9X4"} {
			if bytes.Contains(b, []byte(m)) {
				t.Errorf("%s still holds %q after the job finished", f, m)
			}
		}
	}
}
