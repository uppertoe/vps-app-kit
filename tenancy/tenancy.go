//lint:file-ignore SA1019 this package forwards to the names it replaces

// Package tenancy is package teams under its old name. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use package teams. Removed in v0.30.0.
package tenancy // retired-term-ok: deprecated alias, removed in v0.30.0

import (
	"log/slog"
	"net/http"

	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/teams"
)

// EnvToken is teams.EnvTokenTenant, the setting's name before the rename. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use teams.EnvToken. Removed in v0.30.0.
const EnvToken = teams.EnvTokenTenant // retired-term-ok: deprecated alias, removed in v0.30.0

// MinToken is teams.MinToken.
//
// Deprecated: use teams.MinToken. Removed in v0.30.0.
const MinToken = teams.MinToken

// Paths the handler answers.
//
// Deprecated: use teams.PathUsage and teams.PathExpire. Removed in v0.30.0.
const (
	PathUsage  = teams.PathUsageTenant  // retired-term-ok: deprecated alias, removed in v0.30.0
	PathExpire = teams.PathExpireTenant // retired-term-ok: deprecated alias, removed in v0.30.0
)

// Options is teams.Options.
//
// Deprecated: use teams.Options. Removed in v0.30.0.
type Options = teams.Options

// ErrNoToken is teams.ErrNoToken.
//
// Deprecated: use teams.ErrNoToken. Removed in v0.30.0.
var ErrNoToken = teams.ErrNoToken

// FromEnv is teams.FromEnv.
//
// Deprecated: use teams.FromEnv. Removed in v0.30.0.
func FromEnv(p *ownership.Policy, log *slog.Logger) (http.Handler, error) {
	return teams.FromEnv(p, log)
}

// Handler is teams.Handler.
//
// Deprecated: use teams.Handler. Removed in v0.30.0.
func Handler(p *ownership.Policy, o Options) (http.Handler, error) { return teams.Handler(p, o) }
