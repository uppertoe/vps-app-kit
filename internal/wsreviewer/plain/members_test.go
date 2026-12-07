package plain_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// C5: Members takes a tenant, which must be empty on an app without
// workspaces; an empty one reads the group as before.
func TestMembersWithoutTenancy(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"group":"staff","members":["a@example.org"]}`))
	}))
	defer srv.Close()
	c, err := gateway.NewMembersClient(srv.URL, strings.Repeat("t", 40))
	if err != nil {
		t.Fatal(err)
	}
	var members func(*gateway.MembersClient, context.Context, string, string) ([]string, error) = (*gateway.MembersClient).Members
	if _, err := members(c, context.Background(), "ws-a", "staff"); err == nil {
		t.Error("an app without workspaces passed a tenant to Members without error")
	}
	if hits.Load() != 0 {
		t.Errorf("a refused call sent %d requests", hits.Load())
	}
	got, err := members(c, context.Background(), "", "staff")
	if err != nil || len(got) != 1 {
		t.Errorf("Members with no tenant: %v, %v", got, err)
	}
}
