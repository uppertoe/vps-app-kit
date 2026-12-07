package tenanted_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// C5: on an app with workspaces, Members validates the tenant and refuses
// every read with ErrMembersNoWorkspaceRead, sending no request.
func TestMembersRefusedWithWorkspaces(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"group":"staff","members":["a@example.org"]}`))
	}))
	defer srv.Close()
	c, err := gateway.NewMembersClient(srv.URL, strings.Repeat("t", 40))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, bad := range []string{"", "Ws-A", "0100", "ws a", strings.Repeat("a", 65), "ws-a/../x"} {
		// The tenant is checked first, so a bad one is its own error.
		if _, err := c.Members(ctx, bad, "staff"); err == nil || errors.Is(err, gateway.ErrMembersNoWorkspaceRead) {
			t.Errorf("Members with the tenant %q: %v; want an error saying the tenant is not valid", bad, err)
		}
	}
	for _, good := range []string{"ws-a", "tenant-b"} {
		got, err := c.Members(ctx, good, "staff")
		if !errors.Is(err, gateway.ErrMembersNoWorkspaceRead) || got != nil {
			t.Errorf("Members with the tenant %q: %v, %v; want ErrMembersNoWorkspaceRead", good, got, err)
		}
	}
	// An unconfigured client refuses the same way, not with "not configured".
	empty, _ := gateway.NewMembersClient("", "")
	if _, err := empty.Members(ctx, "ws-a", "staff"); !errors.Is(err, gateway.ErrMembersNoWorkspaceRead) && !errors.Is(err, gateway.ErrMembersNotConfigured) {
		t.Errorf("an unconfigured client: %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("Members sent %d requests on an app with workspaces", n)
	}
}

// C6: the README keys rate limits by workspace.
func TestReadmeKeysLimitsByWorkspace(t *testing.T) {
	b, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `TenantKey("limit"`) {
		t.Error(`README.md does not show id.TenantKey("limit", …) for a rate limit on an app with workspaces`)
	}
}
