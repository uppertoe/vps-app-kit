package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/frame"
)

// The exclusions from the redirect into the desk hold for every spelling of
// the excluded paths, percent-encoded ones included.
func TestIntoDeskExclusionsAreDecoded(t *testing.T) {
	cfg, err := frame.New("https://frontdesk.example.org", "https://bookings.example.org", "bookings", "")
	if err != nil {
		t.Fatal(err)
	}
	rt := New(Options{PublicOrigin: "https://bookings.example.org", App: "bookings", Frame: cfg})
	rt.HandleFunc("GET /boats", access.Public("a page anyone may read"), func(http.ResponseWriter, *http.Request) {})
	for _, target := range []string{"/%5fkit/x", "/%5Fkit", "/%68ealthz", "/r%65adyz", "/_kit/x", "/healthz", "/readyz"} {
		r := httptest.NewRequest("GET", "http://bookings.example.org"+target, nil)
		r.Header.Set("Sec-Fetch-Dest", "document")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		if _, ok := rt.intoDesk(r); ok {
			t.Errorf("%s was sent into the desk", target)
		}
	}
	r := httptest.NewRequest("GET", "http://bookings.example.org/boats", nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	if loc, ok := rt.intoDesk(r); !ok || loc != "https://frontdesk.example.org/bookings/boats" {
		t.Errorf("/boats: %q, %v", loc, ok)
	}
}
