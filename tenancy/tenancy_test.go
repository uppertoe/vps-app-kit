package tenancy

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// A lifecycle call that carries an identity header is refused with 403, in
// any spelling of the name, before the handler touches the policy. Remote-Team
// is Remote-Tenant under Interlock's new name.
func TestLifecycleRefusesIdentityHeaders(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	h := &handler{want: sha256.Sum256([]byte(token))}
	for _, name := range []string{"Remote-Team", "remote-team", "Remote-Tenant", "remote-tenant", gateway.HeaderTeam, gateway.HeaderTenant, gateway.HeaderUser, gateway.HeaderAssertion} {
		r := httptest.NewRequest(http.MethodPost, PathUsage, strings.NewReader("tenant=a"))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header[name] = []string{"ws-a"}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, w.Code)
		}
	}
}
