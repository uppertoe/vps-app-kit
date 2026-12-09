package mail

import (
	"context"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// The sending tenant is the team the kit verified. An identity a caller built
// with gateway.WithIdentity names no team, however it is filled in, so a
// forged tenant is neither written in HeaderTenant nor enough for an app that
// declares tenancy.
func TestSendingTenantTakesOnlyTheVerifiedTeam(t *testing.T) {
	forged := gateway.WithIdentity(context.Background(), gateway.Identity{Tenant: "ws-b"})
	swapped := gateway.WithIdentity(verified.Mark(context.Background(), "ws-a"), gateway.Identity{Tenant: "ws-b"})
	good := verified.Mark(gateway.WithIdentity(context.Background(), gateway.Identity{Tenant: "ws-a"}), "ws-a")

	if got, err := sendingTenantIn(good, false); err != nil || got != "ws-a" {
		t.Fatalf("verified team: %q, %v", got, err)
	}
	for name, ctx := range map[string]context.Context{"unverified identity": forged, "identity swapped after verification": swapped} {
		if got, err := sendingTenantIn(ctx, false); err != nil || got != "" {
			t.Fatalf("%s: wrote tenant %q (%v); it names no team", name, got, err)
		}
	}
	for name, ctx := range map[string]context.Context{"unverified identity": forged, "identity swapped after verification": swapped} {
		if got, err := sendingTenantIn(ctx, true); err == nil {
			t.Fatalf("%s: sent as %q in an app that declares tenancy", name, got)
		}
	}
	if got, err := sendingTenantIn(good, true); err != nil || got != "ws-a" {
		t.Fatalf("verified team under tenancy: %q, %v", got, err)
	}
}
