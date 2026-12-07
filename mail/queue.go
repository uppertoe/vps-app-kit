package mail

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/uppertoe/vps-app-kit/jobs"
)

// JobKind is the job kind Mailer registers.
const JobKind = "kit.mail"

// Checker is a Sender that can apply its own rules to a message without
// sending it. Capture is one, so that Mailer.Send refuses a message in the
// request rather than after it is queued.
type Checker interface {
	Check(m Message) error
}

// ContextChecker is a Checker whose rules also depend on the request, such
// as the sending tenant. Mailer.Send prefers it to Check.
type ContextChecker interface {
	CheckContext(ctx context.Context, m Message) error
}

// Mailer sends messages through the job queue, so that a request never
// waits on the mail server and a temporary failure is retried. Make one
// with NewQueue.
type Mailer struct {
	q *jobs.Queue
	s Sender
}

// NewQueue registers the kit.mail job on q, sending with s, and returns
// the Mailer that enqueues messages for it.
func NewQueue(q *jobs.Queue, s Sender) *Mailer {
	m := &Mailer{q: q, s: s}
	q.Handle(JobKind, m.handle)
	return m
}

// Send checks and renders the message now, so that a bad message fails in
// the request, and enqueues it as an Ephemeral kit.mail job: once sent or
// failed, the job keeps neither the addresses nor the text, and its
// recorded errors are only their class. The job keeps the request's tenant
// (package jobs), so expiring the tenant deletes its unsent mail, and the
// message is sent as that tenant.
func (m *Mailer) Send(ctx context.Context, msg Message) error {
	return m.SendTx(ctx, nil, msg)
}

// SendTx is Send inside tx, so that the message is queued only if the
// write that calls for it commits, such as a booking and its confirmation.
// A nil tx is Send.
func (m *Mailer) SendTx(ctx context.Context, tx *sql.Tx, msg Message) error {
	if m == nil || m.q == nil || m.s == nil {
		return errors.New("mail: the Mailer was not made with NewQueue")
	}
	if _, err := msg.Bytes(time.Now()); err != nil {
		return err
	}
	switch c := m.s.(type) {
	case ContextChecker:
		if err := c.CheckContext(ctx, msg); err != nil {
			return err
		}
	case Checker:
		if err := c.Check(msg); err != nil {
			return err
		}
	}
	payload, err := queuePayload(msg)
	if err != nil {
		return err
	}
	if len(payload) > jobs.MaxPayload {
		return fmt.Errorf("mail: the message is too large to queue (%d bytes of %d)", len(payload), jobs.MaxPayload)
	}
	if tx != nil {
		_, _, err = m.q.EnqueueTx(ctx, tx, JobKind, payload, jobs.Ephemeral())
	} else {
		_, _, err = m.q.Enqueue(ctx, JobKind, payload, jobs.Ephemeral())
	}
	return err
}

func (m *Mailer) handle(ctx context.Context, j jobs.Job) error {
	var msg Message
	if err := json.Unmarshal(j.Payload, &msg); err != nil {
		return jobs.Permanent(errors.New("mail: the queued message is unreadable"))
	}
	if err := m.s.Send(ctx, msg); err != nil {
		if IsPermanent(err) {
			return jobs.Permanent(err)
		}
		return err
	}
	return nil
}

// FromEnv chooses the transport from the server's settings:
//
//	MAIL_TRANSPORT=ses      mail.SMTP from SMTP_HOST, SMTP_PORT (587),
//	                        SMTP_USERNAME and SMTP_PASSWORD
//	MAIL_TRANSPORT=capture  mail.Capture from MAIL_CAPTURE_ADDR and
//	                        MAIL_CAPTURE_DOMAIN
//	MAIL_TRANSPORT=log      mail.Log
//
// Unset, it is ses when SMTP_HOST is set and log when nothing is. It
// refuses an unknown value, an unset MAIL_TRANSPORT beside capture settings
// (a demonstration that forgot the setting must not send through SES), ses
// without a host, a port outside 1 to 65535, and capture settings the
// capture transport would refuse. It never logs a credential.
func FromEnv(log *slog.Logger) (Sender, error) {
	if log == nil {
		log = slog.Default()
	}
	transport := os.Getenv("MAIL_TRANSPORT")
	capture := os.Getenv("MAIL_CAPTURE_ADDR") != "" || os.Getenv("MAIL_CAPTURE_DOMAIN") != ""
	if transport == "" {
		switch {
		case capture:
			return nil, errors.New("mail: MAIL_CAPTURE_ADDR or MAIL_CAPTURE_DOMAIN is set but MAIL_TRANSPORT is not; set MAIL_TRANSPORT=capture, or remove them")
		case os.Getenv("SMTP_HOST") != "":
			transport = "ses"
		default:
			transport = "log"
		}
	}
	switch transport {
	case "ses":
		host := os.Getenv("SMTP_HOST")
		if host == "" {
			return nil, errors.New("mail: MAIL_TRANSPORT=ses needs SMTP_HOST")
		}
		port := 587
		if p := os.Getenv("SMTP_PORT"); p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("mail: SMTP_PORT %q is not a port from 1 to 65535", p)
			}
			port = n
		}
		log.Info("mail: sending through SMTP", "host", host, "port", port)
		return SMTP{Host: host, Port: port, Username: os.Getenv("SMTP_USERNAME"), Password: os.Getenv("SMTP_PASSWORD")}, nil
	case "capture":
		c := Capture{Addr: os.Getenv("MAIL_CAPTURE_ADDR"), Domain: os.Getenv("MAIL_CAPTURE_DOMAIN")}
		if err := c.checkSettings(); err != nil {
			return nil, err
		}
		log.Info("mail: sending to the capture listener", "addr", c.Addr, "domain", c.Domain)
		return c, nil
	case "log":
		log.Info("mail: printing messages instead of sending them")
		return Log{Logger: log}, nil
	}
	return nil, fmt.Errorf("mail: MAIL_TRANSPORT must be ses, capture or log, not %q", transport)
}

// queuePayload is the message as the job stores it: JSON without HTML
// escaping, which would make <, > and & six bytes each.
func queuePayload(m Message) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
