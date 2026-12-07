//go:build dev

package tenanted_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
)

// Used only by this file, which builds with -tags dev.
type bytesBuffer = bytes.Buffer

func signedidKey() signedid.Key { return signedid.Generate() }

// C2: the dev stand-in refuses a gated request with no valid tenant on an
// app with workspaces, as the router refuses the gateway's. Run with -tags dev.
func TestDevStandInNeedsATenant(t *testing.T) {
	jar, err := device.NewJar(secret, origin)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_ASSERTION", "enforce")
	rt := router.New(router.Options{PublicOrigin: origin, App: "notes", Jar: jar,
		Assertion: newVerifier(t, "notes", signedidKey(), new(bytesBuffer))})
	ran := 0
	rt.HandleFunc("GET /home", access.Role("user"), func(http.ResponseWriter, *http.Request) { ran++ })
	for v, want := range map[string]int{"a@example.org|user|": 401, "a@example.org|user|ws-a": 200} {
		r := httptest.NewRequest("GET", origin+"/home", nil)
		r.AddCookie(&http.Cookie{Name: "kit_dev_identity", Value: url.QueryEscape(v)})
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("dev identity %q: %d, want %d", v, w.Code, want)
		}
	}
	if ran != 1 {
		t.Errorf("the handler ran %d times, want 1", ran)
	}
}
