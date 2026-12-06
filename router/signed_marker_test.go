package router

import (
	"net/http"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
)

const signedMarker = "# scaffold-signed-identity -- checks the gateway's signed identity on gated requests\n"

func signedSnippet(t *testing.T, app string, gated bool, site Site) (string, error) {
	t.Helper()
	rt := New(Options{PublicOrigin: origin, App: app})
	rt.HandleFunc("GET /{$}", access.Public("home"), func(http.ResponseWriter, *http.Request) {})
	if gated {
		rt.HandleFunc("GET /notes", access.Role("user"), func(http.ResponseWriter, *http.Request) {})
	}
	return rt.Caddy(site)
}

// The marker asks the server's route renderer to mount the gateway's key
// set into the app. It follows Options.App, which the snippet can see,
// rather than GATEWAY_ASSERTION, which is a server setting.
func TestCaddySignedIdentityMarker(t *testing.T) {
	site := Site{Name: "notes", Host: "notes.{$DOMAIN}"}
	out, err := signedSnippet(t, "notes", true, site)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, signedMarker) != 1 || strings.Index(out, signedMarker) > strings.Index(out, "notes.{$DOMAIN} {") {
		t.Fatalf("one marker above the site block, please:\n%s", out)
	}
	if out, _ := signedSnippet(t, "", true, site); strings.Contains(out, "scaffold-signed-identity") {
		t.Fatalf("an app without App carries the marker:\n%s", out)
	}
	// An app with no gated route receives no identity, so it verifies none.
	if out, _ := signedSnippet(t, "notes", false, site); strings.Contains(out, "scaffold-signed-identity") {
		t.Fatalf("an all-public app carries the marker:\n%s", out)
	}
	if _, err := signedSnippet(t, "notes-app", true, site); err == nil || !strings.Contains(err.Error(), "audience") {
		t.Fatalf("App and the site's name differ, but: %v", err)
	}
}
