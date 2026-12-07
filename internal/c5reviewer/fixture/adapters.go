// target: internal/c5reviewer/fixture (package fixture)
//
// Adapters: every call the C5 reviewer tests make into the new API goes
// through one function here, so a signature the design leaves open is fixed
// in one place. Each adapter says which part of the design it stands for.
package fixture

import (
	"context"
	"database/sql"
	"log/slog"
	"net"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/mail"
)

// MailKind is the job kind mail.NewQueue registers (design section 3).
const MailKind = "kit.mail"

// Domain is the demonstration's captured domain (design section 4).
const Domain = "demo.example.invalid"

// FoldDomain is a captured domain holding the letters s and k, which have
// non-ASCII Unicode case-fold partners (U+017F and U+212A).
const FoldDomain = "desk.test"

// NewCapture builds the capture transport. The design spells it as a
// struct literal, so a bad Domain or Addr can only be refused at Send; if
// the builder adds a constructor, call it here and return its error.
func NewCapture(addr, domain string) (mail.Sender, error) {
	return mail.Capture{Addr: addr, Domain: domain}, nil
}

// Dialer is the dial seam: it is called in place of net.Dialer.DialContext.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

// NewCaptureWithDial builds the capture transport with its dial replaced,
// so a test can count dial attempts and present a connection whose remote
// address is public. The design names no seam for this (finding F3); the
// builder must provide one, for example an unexported field set through an
// export_test.go hook, or a Dial field on mail.Capture.
func NewCaptureWithDial(addr, domain string, dial Dialer) (mail.Sender, error) {
	return mail.CaptureWithDial(addr, domain, dial), nil
}

// FromEnv is mail.FromEnv (design section 2).
func FromEnv(log *slog.Logger) (mail.Sender, error) { return mail.FromEnv(log) }

// Kind names the transport FromEnv chose: "smtp", "capture", "log", or ""
// for anything else.
func Kind(s mail.Sender) string {
	switch s.(type) {
	case mail.SMTP, *mail.SMTP:
		return "smtp"
	case mail.Capture, *mail.Capture:
		return "capture"
	case mail.Log, *mail.Log:
		return "log"
	}
	return ""
}

// SMTPOf returns the SMTP settings FromEnv chose, for comparison.
func SMTPOf(s mail.Sender) mail.SMTP {
	switch v := s.(type) {
	case mail.SMTP:
		return v
	case *mail.SMTP:
		return *v
	}
	return mail.SMTP{}
}

// CaptureOf returns the capture settings FromEnv chose.
func CaptureOf(s mail.Sender) (addr, domain string) {
	switch v := s.(type) {
	case mail.Capture:
		return v.Addr, v.Domain
	case *mail.Capture:
		return v.Addr, v.Domain
	}
	return "", ""
}

// Mailer is what mail.NewQueue returns.
type Mailer interface {
	Send(ctx context.Context, m mail.Message) error
}

// NewMailer is mail.NewQueue (design section 3).
func NewMailer(q *jobs.Queue, s mail.Sender) Mailer { return mail.NewQueue(q, s) }

// Ephemeral is the new enqueue option (design section 3).
func Ephemeral() jobs.Option { return jobs.Ephemeral() }

// Permanent marks a handler error as not worth retrying (design section 3).
func Permanent(err error) error { return jobs.Permanent(err) }

// ExpireTenant deletes a tenant's jobs: the queue's hook for
// ownership.Expire, from the C4 design (jobs.Queue.ExpireTenant).
func ExpireTenant(ctx context.Context, q *jobs.Queue, _ *sql.DB, tenant string) error {
	_, err := q.ExpireTenant(ctx, tenant)
	return err
}

// TenantHeader is the header the capture transport writes to tell the
// listener which workspace sent the message, from the job's identity and
// never from the message. The design names none (finding F1); the tests
// that need it fail until the builder names one here.
const TenantHeader = "X-Backbar-Workspace" // agreed with the gateway's capture transport
