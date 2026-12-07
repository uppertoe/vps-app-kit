// target: internal/c5reviewer/unchanged (package unchanged_test)
//
// "No setting means no change" (design, last section). Apps that never
// call mail.FromEnv, mail.Capture or mail.NewQueue, and jobs never
// enqueued with Ephemeral, behave exactly as on the base (kit #79).
package unchanged_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/mail"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
	kitmail "github.com/uppertoe/vps-app-kit/mail"
)

func msg() kitmail.Message {
	return kitmail.Message{
		From:    mail.Address{Address: "dept@example.org"},
		To:      []mail.Address{{Address: "ann@example.org"}},
		Subject: "Hello",
		Text:    "Body",
	}
}

// mail.SMTP still refuses a server without STARTTLS, before MAIL FROM and
// before any AUTH, and still sends to any domain it is given (the capture
// rules belong to mail.Capture only).
func TestSMTPStillRequiresSTARTTLS(t *testing.T) {
	srv := fixture.NewServer(t)
	srv.SetExt([]string{"AUTH PLAIN LOGIN", "8BITMIME"})
	port, _ := strconv.Atoi(srv.Port())
	s := kitmail.SMTP{Host: "127.0.0.1", Port: port, Username: "u", Password: "secret-pw"}
	err := s.Send(fixture.Bg(t), msg())
	srv.Close()
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v, want the STARTTLS refusal", err)
	}
	for _, c := range srv.Conns() {
		for _, cmd := range c.Commands {
			v := strings.ToUpper(strings.SplitN(cmd, " ", 2)[0])
			if v == "AUTH" || v == "MAIL" || v == "RCPT" || v == "DATA" {
				t.Errorf("mail.SMTP sent %q to a server without STARTTLS", cmd)
			}
		}
	}
	if bytes.Contains(srv.AllRaw(), []byte("secret-pw")) {
		t.Error("password on the wire")
	}
}

// mail.SMTP's STARTTLS still verifies the certificate: the fake server's
// STARTTLS never completes, so the send fails rather than going on in
// clear text.
func TestSMTPDoesNotFallBackToClearText(t *testing.T) {
	srv := fixture.NewServer(t)
	port, _ := strconv.Atoi(srv.Port())
	s := kitmail.SMTP{Host: "127.0.0.1", Port: port, Username: "u", Password: "secret-pw"}
	if err := s.Send(fixture.Bg(t), msg()); err == nil {
		t.Fatal("sent without completing STARTTLS")
	}
	srv.Close()
	for _, c := range srv.Conns() {
		for _, cmd := range c.Commands {
			if strings.HasPrefix(strings.ToUpper(cmd), "MAIL") || strings.HasPrefix(strings.ToUpper(cmd), "AUTH") {
				t.Errorf("sent %q after STARTTLS failed", cmd)
			}
		}
	}
}

// Message.Bytes renders as before: same header names in the same order,
// and the base's own refusals.
func TestBytesUnchanged(t *testing.T) {
	b, err := msg().Bytes(time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range strings.Split(string(b[:bytes.Index(b, []byte("\r\n\r\n"))]), "\r\n") {
		names = append(names, l[:strings.IndexByte(l, ':')])
	}
	want := "From,To,Subject,Date,Message-ID,MIME-Version,Content-Type,Content-Transfer-Encoding"
	if strings.Join(names, ",") != want {
		t.Errorf("headers %s, want %s", strings.Join(names, ","), want)
	}
	m := msg()
	m.Subject = "a\nb"
	if _, err := m.Bytes(time.Now()); !errors.Is(err, kitmail.ErrHeaderInjection) {
		t.Errorf("subject with LF: %v", err)
	}
	// The base sends to any domain and any number of recipients; C5 must
	// not move its own limits into Bytes.
	m = msg()
	for i := range 20 {
		m.To = append(m.To, mail.Address{Address: "r" + strconv.Itoa(i) + "@example.com"})
	}
	if _, err := m.Bytes(time.Now()); err != nil {
		t.Errorf("Bytes now refuses 21 recipients at a public domain: %v", err)
	}
}

// mail.Log still validates and still logs instead of sending.
func TestLogUnchanged(t *testing.T) {
	var b bytes.Buffer
	l := kitmail.Log{Logger: slog.New(slog.NewTextHandler(&b, nil))}
	if err := l.Send(context.Background(), msg()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "email (not sent)") || !strings.Contains(b.String(), "ann@example.org") {
		t.Errorf("log output %q", b.String())
	}
	m := msg()
	m.Subject = "a\rb"
	if err := l.Send(context.Background(), m); !errors.Is(err, kitmail.ErrHeaderInjection) {
		t.Errorf("Log accepted a CR: %v", err)
	}
}

// An ordinary job keeps its payload after it is done and after it fails,
// and keeps its error text: Ephemeral's wiping applies to no other job.
func TestOrdinaryJobsKeepPayloadAndError(t *testing.T) {
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 2)
	q.Handle("ok", func(context.Context, jobs.Job) error { return nil })
	q.Handle("bad", func(context.Context, jobs.Job) error { return errors.New("record 42 is missing") })
	if _, _, err := q.Enqueue(fixture.InTenant("ws-a"), "ok", []byte(`{"id":7}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue(fixture.InTenant("ws-a"), "bad", []byte(`{"id":8}`)); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "both finished", func() bool {
		r := fixture.Rows(t, db, "")
		return len(r) == 2 && r[0].State == "done" && r[1].State == "failed"
	})
	r := fixture.Rows(t, db, "")
	if string(r[0].Payload) != `{"id":7}` || string(r[1].Payload) != `{"id":8}` {
		t.Errorf("payloads %q %q", r[0].Payload, r[1].Payload)
	}
	if r[1].LastError.String != "record 42 is missing" {
		t.Errorf("last_error %q", r[1].LastError.String)
	}
	if r[1].Attempts != 2 {
		t.Errorf("an ordinary error was tried %d times, want 2", r[1].Attempts)
	}
}

// No app gains a kit.mail handler unless it calls mail.NewQueue: a queue
// without it never claims a kit.mail job (one enqueued by a newer release
// waits, as for any unknown kind).
func TestNoMailKindWithoutNewQueue(t *testing.T) {
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 2)
	q.Handle("other", func(context.Context, jobs.Job) error { return nil })
	if _, _, err := q.Enqueue(context.Background(), fixture.MailKind, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	time.Sleep(200 * time.Millisecond)
	if r := fixture.Rows(t, db, fixture.MailKind); len(r) != 1 || r[0].State != "queued" || r[0].Attempts != 0 {
		t.Errorf("a queue without mail.NewQueue touched a kit.mail job: %+v", r)
	}
}

// A database made by the base release (kit_jobs without whatever column
// Ephemeral adds) opens, and its queued job runs, under the new release;
// and a job enqueued by the new release without Ephemeral still runs if
// the base release claims it during a deploy (same columns it knows).
func TestBaseSchemaStillWorks(t *testing.T) {
	db := fixture.OpenDB(t)
	baseSchema := `CREATE TABLE kit_jobs (
	id INTEGER PRIMARY KEY, kind TEXT NOT NULL, payload BLOB NOT NULL, idem_key TEXT UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'done', 'failed')),
	attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL, run_at INTEGER NOT NULL,
	locked_by TEXT, locked_until INTEGER, last_error TEXT, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, tenant TEXT);
CREATE INDEX kit_jobs_due ON kit_jobs (state, run_at);
INSERT INTO kit_jobs (kind, payload, state, max_attempts, run_at, created_at, updated_at)
	VALUES ('old', X'7B7D', 'queued', 5, 0, 0, 0);`
	if _, err := db.Exec(baseSchema); err != nil {
		t.Fatal(err)
	}
	q, _ := fixture.NewQueue(t, db, 2)
	ran := make(chan struct{}, 1)
	q.Handle("old", func(context.Context, jobs.Job) error { ran <- struct{}{}; return nil })
	fixture.Start(t, q)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("a job from the base schema never ran")
	}
	var payload []byte
	fixture.Eventually(t, "done", func() bool {
		var st string
		err := db.QueryRow(`SELECT state, payload FROM kit_jobs WHERE kind = 'old'`).Scan(&st, &payload)
		return err == nil && st == "done"
	})
	if string(payload) != "{}" {
		t.Errorf("the base job's payload became %q", payload)
	}
}
