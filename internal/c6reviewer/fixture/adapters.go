// target: internal/c6reviewer/fixture (package fixture)
//
// Adapters: every call the C6 reviewer tests make into the new API goes
// through one function here, so a signature or a seam that the design
// leaves open is fixed in one place. Each adapter names the part of the
// design it stands for. The base is Circuit v0.19.0 plus the C5 PR (#83),
// for jobs.Ephemeral.
package fixture

import (
	"context"
	"database/sql"
	"net"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// Kind is the job kind events.New registers (design, "Emitting").
const Kind = "kit.event"

// Vocabulary is the kit's fixed vocabulary, wire name to value (design,
// "The vocabulary is fixed in the kit").
func Vocabulary() map[string]events.Name {
	return map[string]events.Name{
		"booking.made":      events.BookingMade,
		"booking.cancelled": events.BookingCancelled,
		"request.submitted": events.RequestSubmitted,
		"request.resolved":  events.RequestResolved,
		"access.refused":    events.AccessRefused,
		"loan.made":         events.LoanMade,
	}
}

// New is events.New.
func New(q *jobs.Queue, m *manifest.Manifest, o events.Options) (*events.Emitter, error) {
	return events.New(q, m, o)
}

// Emit is (*Emitter).Emit.
func Emit(ctx context.Context, e *events.Emitter, n events.Name) error { return e.Emit(ctx, n) }

// FromEnv is events.FromEnv. The design names it but not its signature;
// this assumes it reads the process environment and returns the options
// or the refusal.
func FromEnv() (events.Options, error) { return events.FromEnv() }

// Options builds the options by hand, as an app could without FromEnv. The
// design names EVENTS_URL and EVENTS_TOKEN but not the fields.
func Options(url, token string) events.Options {
	return events.Options{URL: url, Token: token}
}

// Configured reports whether the options turn events on.
func Configured(o events.Options) bool { return o.URL != "" || o.Token != "" }

// Dialer is the dial seam: it is called in place of net.Dialer.DialContext.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

// OptionsWithDial builds options whose dialler is replaced, so a test can
// use a Docker-style service name (which Go's proxy rules do not exempt,
// unlike loopback), count dials, and present a public remote address. The
// design names no seam (finding: dial seam); C5 added one to mail.Capture,
// and the builder needs the same here, for example a Dial field or an
// export_test.go hook. If the builder names it differently, change only
// this function.
func OptionsWithDial(url, token string, d Dialer) events.Options {
	o := Options(url, token)
	o.Dial = d
	return o
}

// Declared returns the event names the manifest declares, as parsed. The
// design gives the YAML key (events) but not the field.
func Declared(m *manifest.Manifest) []string { return m.Events }

// SetDeclared sets the declared names on a manifest after parsing, as app
// code could, to test that events.New does not trust a manifest that
// manifest.Parse never saw.
func SetDeclared(m *manifest.Manifest, names []string) { m.Events = names }

// Ephemeral is the C5 enqueue option the design reuses.
func Ephemeral() jobs.Option { return jobs.Ephemeral() }

// EmitFor is (*Emitter).EmitFor (design addendum, resource keys): the
// event with a resource KEY, dropped to no resource when undeclared.
func EmitFor(ctx context.Context, e *events.Emitter, n events.Name, key string) error {
	return e.EmitFor(ctx, n, key)
}

// EmitForTx is (*Emitter).EmitForTx: the job exists only if tx commits.
func EmitForTx(ctx context.Context, e *events.Emitter, tx *sql.Tx, n events.Name, key string) error {
	return e.EmitForTx(ctx, tx, n, key)
}

// Resources returns the resource map as parsed (key to word). The
// addendum gives the YAML key (resources) but not the field.
func Resources(m *manifest.Manifest) map[string]string { return m.Resources }

// SetResources sets the resource map after parsing, as app code could.
func SetResources(m *manifest.Manifest, r map[string]string) { m.Resources = r }
