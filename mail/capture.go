package mail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// HeaderTenant carries the sending tenant to the capture listener, which
// refuses a message whose recipient is not in that tenant (its own registry
// decides the recipient's tenant; the header is a cross-check). The
// transport writes it exactly once, from the identity in the context (in a
// job, the queue's tenant), and omits it when there is no tenant. The name
// and format are agreed with the gateway's capture transport.
const HeaderTenant = "X-Backbar-Workspace"

// PersonaRe is the shape of a demonstration persona's address, agreed with
// the gateway: first.last.suffix at the demonstration domain. The capture
// transport applies it to the recipient when Domain is
// demo.example.invalid.
var PersonaRe = regexp.MustCompile(`^[a-z]+\.[a-z]+\.[a-z2-7]{6,26}@demo\.example\.invalid$`)

// Capture limits.
const (
	MaxCaptureRecipients = 1
	MaxCaptureBytes      = 64 << 10
)

// Capture sends plain SMTP, with no STARTTLS and no AUTH, to the
// demonstration's capture listener on an internal Docker network. It sends
// no credential, so there is none to protect in transit, and it refuses,
// before any connection:
//
//   - an Addr that is not a single Docker service name (a letter, then
//     letters, digits and inner hyphens, at most 63) or a private IP literal
//     (10/8, 172.16/12, 192.168/16, fc00::/7 or loopback), with a port from
//     1 to 65535; after dialling, a remote that is not private or loopback
//     is closed with nothing written;
//   - a Domain that is not lower-case ASCII ending in .invalid, .test,
//     .example or .localhost, which can never be delivered on the internet;
//   - any From, To or ReplyTo whose address is not exactly
//     local@Domain, with an ASCII local part of letters, digits, dots,
//     plus, underscore and hyphen; a display name holding "@", "<" or ">";
//     more than one recipient (the listener takes exactly one); at the
//     demonstration domain, a recipient that is not a persona's address
//     (PersonaRe); a message over 64 KiB;
//   - in an app that declares tenancy, a message sent with no tenant.
//
// One bad address refuses the whole message; nothing is dropped silently.
type Capture struct {
	Addr   string
	Domain string
	// Dial, if set, replaces the network dialler, for tests.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// CaptureWithDial is a Capture whose dialler is dial, for tests.
func CaptureWithDial(addr, domain string, dial func(ctx context.Context, network, address string) (net.Conn, error)) Capture {
	return Capture{Addr: addr, Domain: domain, Dial: dial}
}

var (
	serviceRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	labelRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	localRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	reserved  = []string{".invalid", ".test", ".example", ".localhost"}
	private4  = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("127.0.0.0/8")}
	private6  = []netip.Prefix{netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("::1/128")}
)

// ErrCaptureRefused is wrapped by every refusal of the capture transport.
var ErrCaptureRefused = errors.New("mail: the capture transport refuses this")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCaptureRefused}, a...)...)
}

func privateAddr(a netip.Addr) bool {
	if a.Is4In6() || !a.IsValid() || a.Zone() != "" {
		return false
	}
	for _, p := range append(private4, private6...) {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// checkSettings checks Addr and Domain. Host names and the domain compare
// without regard to case, as DNS does.
func (c Capture) checkSettings() error {
	// ASCII first: strings.ToLower maps the Kelvin sign to k and U+0130 to
	// i, which would let a look-alike setting pass.
	for _, v := range []string{c.Addr, c.Domain} {
		if strings.IndexFunc(v, func(r rune) bool { return r > 0x7e || r <= ' ' }) >= 0 {
			return refuse("the setting %q is not plain ASCII", v)
		}
	}
	host, port, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return refuse("the address %q is not host:port", c.Addr)
	}
	if _, perr := netip.ParseAddr(host); strings.ContainsAny(c.Addr, "[]") && perr != nil {
		return refuse("%q puts a name in brackets", c.Addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return refuse("the port %q is not 1 to 65535", port)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !privateAddr(ip) {
			return refuse("%s is not a private address", host)
		}
	} else if !serviceRe.MatchString(strings.ToLower(host)) {
		return refuse("%q is not a single Docker service name", host)
	}
	return checkDomain(strings.ToLower(c.Domain))
}

func checkDomain(d string) error {
	ok := false
	for _, r := range reserved {
		if strings.HasSuffix(d, r) && len(d) > len(r) {
			ok = true
		}
	}
	if !ok {
		return refuse("the domain %q does not end in .invalid, .test, .example or .localhost", d)
	}
	for _, l := range strings.Split(d, ".") {
		if !labelRe.MatchString(l) {
			return refuse("the domain %q is not lower-case ASCII", d)
		}
	}
	return nil
}

// CheckContext is Check with the sending tenant's rule, which needs the
// context: in an app that declares tenancy, a message with no tenant is
// refused. Mailer.Send calls it in the request.
func (c Capture) CheckContext(ctx context.Context, m Message) error {
	if err := c.Check(m); err != nil {
		return err
	}
	_, err := sendingTenant(ctx)
	return err
}

// sendingTenant is the tenant to write in HeaderTenant, or a refusal. It is
// the team the kit verified (package verified), never the Tenant field of an
// identity a caller built with gateway.WithIdentity. An identity that names a
// tenant the context has not verified names no team.
func sendingTenant(ctx context.Context) (string, error) {
	return sendingTenantIn(ctx, gateway.TenancyRequired())
}

// sendingTenantIn is sendingTenant for an app that does or does not declare
// tenancy.
func sendingTenantIn(ctx context.Context, tenancy bool) (string, error) {
	team, _ := verified.Team(ctx)
	if id, ok := gateway.From(ctx); ok && id.Tenant != "" && id.Tenant != team {
		team = ""
	}
	if team != "" && !gateway.ValidTenant(team) {
		return "", refuse("the tenant is not a tenant identifier")
	}
	if team == "" && tenancy {
		return "", refuse("the app declares tenancy, and the message is sent with no verified team")
	}
	return team, nil
}

// Check applies the capture transport's rules to a message without sending
// it, so that Mailer.Send refuses in the request rather than in the job.
func (c Capture) Check(m Message) error {
	if err := c.checkSettings(); err != nil {
		return err
	}
	if len(m.To) == 0 || len(m.To) > MaxCaptureRecipients {
		return refuse("a message needs 1 to %d recipients, not %d", MaxCaptureRecipients, len(m.To))
	}
	addrs := append([]mail.Address{m.From}, m.To...)
	if m.ReplyTo != nil {
		addrs = append(addrs, *m.ReplyTo)
	}
	for _, a := range addrs {
		if err := c.checkAddress(a); err != nil {
			return err
		}
	}
	if strings.ToLower(c.Domain) == "demo.example.invalid" {
		for _, a := range m.To {
			if !PersonaRe.MatchString(strings.ToLower(a.Address)) {
				return refuse("the recipient %q is not a persona's address", a.Address)
			}
		}
	}
	b, err := m.Bytes(time.Now())
	if err != nil {
		return err
	}
	if len(b) > MaxCaptureBytes {
		return refuse("the message is %d bytes, over %d", len(b), MaxCaptureBytes)
	}
	// The queue must take what the transport takes (Mailer.Send).
	if p, err := queuePayload(m); err != nil || len(p) > jobs.MaxPayload {
		return refuse("the message is too large to queue")
	}
	return nil
}

func (c Capture) checkAddress(a mail.Address) error {
	if strings.ContainsAny(a.Name, "@<>") || strings.IndexFunc(a.Name, func(r rune) bool { return r < ' ' || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 }) >= 0 {
		return refuse("the display name %q", a.Name)
	}
	local, domain, ok := strings.Cut(a.Address, "@")
	// The domain must be ASCII before it is compared: strings.ToLower maps
	// the Kelvin sign to k, and would let a look-alike domain pass.
	if strings.IndexFunc(domain, func(r rune) bool { return r > 0x7e || r <= ' ' }) >= 0 {
		return refuse("the address %q is not at %s", a.Address, c.Domain)
	}
	if !ok || !localRe.MatchString(local) || strings.Contains(local, "..") || strings.HasSuffix(local, ".") ||
		!strings.EqualFold(domain, c.Domain) || strings.Contains(domain, "@") {
		return refuse("the address %q is not at %s", a.Address, c.Domain)
	}
	if p, err := mail.ParseAddress(a.Address); err != nil || p.Address != a.Address {
		return refuse("the address %q is not in its plain form", a.Address)
	}
	return nil
}

// Send renders the message, adds the tenant header and sends it.
func (c Capture) Send(ctx context.Context, m Message) error {
	if err := c.Check(m); err != nil {
		return err
	}
	tenant, err := sendingTenant(ctx)
	if err != nil {
		return err
	}
	// A persona's address goes on the wire in lower case, as the listener
	// matches it.
	if strings.EqualFold(c.Domain, "demo.example.invalid") {
		to := make([]mail.Address, len(m.To))
		for i, a := range m.To {
			to[i] = mail.Address{Name: a.Name, Address: strings.ToLower(a.Address)}
		}
		m.To = to
	}
	body, err := m.Bytes(time.Now())
	if err != nil {
		return err
	}
	if tenant != "" {
		body = append([]byte(HeaderTenant+": "+tenant+"\r\n"), body...)
	}
	dial := c.Dial
	if dial == nil {
		d := net.Dialer{Timeout: 15 * time.Second}
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	remote, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil || !privateAddr(remote.Addr().Unmap()) || remote.Addr().Is4In6() {
		conn.Close()
		return refuse("the listener's address %s is not private", conn.RemoteAddr())
	}
	deadline := time.Now().Add(60 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	host, _, _ := net.SplitHostPort(c.Addr)
	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if err := cl.Mail(m.From.Address); err != nil {
		return err
	}
	for _, a := range m.To {
		if err := cl.Rcpt(a.Address); err != nil {
			return err
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The listener has accepted the message (250 after the data). A lost
	// QUIT reply must not make the job send it again.
	_ = cl.Quit()
	return nil
}

// IsPermanent reports whether an error from sending is permanent: a 5xx
// SMTP reply or a refusal by the capture transport. Anything else (a 4xx, a
// network error) is temporary. (jobs.Permanent, by contrast, wraps an error
// so that the queue does not retry it.)
func IsPermanent(err error) bool {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code >= 500
	}
	return errors.Is(err, ErrCaptureRefused) || errors.Is(err, ErrHeaderInjection)
}
