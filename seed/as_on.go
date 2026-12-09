//go:build kitseed || kittest

package seed

import (
	"context"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// As returns ctx acting as the person and the team that id names, as though
// the router had verified the gateway's signed claim, so that an offline
// command that seeds a dataset (an app's cmd/seed) can add records through the
// app's own store: ownership's Create, Check and Visible, and teamstore's Tx
// and Read, all read the team and the person from this context.
//
// It exists only in a binary built with -tags kitseed (go run -tags kitseed
// ./cmd/seed) or -tags kittest (go test). Without either tag the name is not
// defined, so a program that ships cannot be built with a reference to it; the
// tag is fixed when the program is compiled, and nothing in a running program
// can set it. kitlint refuses the tag in a Dockerfile, in a build input and
// beside GOFLAGS, and refuses a call to As outside cmd/seed and a _test.go file.
//
// For an app whose teams keep their records in files, make the team's file
// first, with teamstore's Ensure on the context As returns, as the router does
// on a request.
func As(ctx context.Context, id gateway.Identity) context.Context {
	ctx = gateway.WithIdentity(ctx, id)
	// WithIdentity resolves the current and legacy team fields, including disagreement.
	id, _ = gateway.From(ctx)
	return verified.MarkForTest(ctx, id.Team, id.Email, id.Card, id.Roles)
}
