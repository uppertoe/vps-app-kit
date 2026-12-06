//go:build dev

package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// devSignIn posts the dev form and returns the request a later page would
// receive, carrying the cookies it set.
func devSignIn(t *testing.T, v url.Values) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/dev/identity", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	DevHandler.ServeHTTP(w, r)
	next := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range w.Result().Cookies() {
		next.AddCookie(c)
	}
	return next
}

// The page carries the wording the owner approved.
func TestDevPageWording(t *testing.T) {
	w := httptest.NewRecorder()
	DevHandler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/dev/identity", nil))
	for _, want := range []string{"Display name <input name=\"name\"", "If this is left empty, the app shows the email address."} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

func TestDevDisplayName(t *testing.T) {
	for _, c := range []struct{ email, name, want string }{
		{"silver.heron@example.org", "Silver Heron", "Silver Heron"},
		{"silver.heron@example.org", "", "silver.heron@example.org"},
		{"silver.heron@example.org", "not@aname", "silver.heron@example.org"},
		{"silver.heron@example.org", "Tab\there", "silver.heron@example.org"},
		{"silver.heron@example.org", strings.Repeat("x", 201), "silver.heron@example.org"},
	} {
		id, err := FromRequest(devSignIn(t, url.Values{"email": {c.email}, "name": {c.name}, "roles": {"user"}}))
		if err != nil {
			t.Fatal(err)
		}
		if got := id.Display(); got != c.want {
			t.Errorf("name %q: Display %q, want %q", c.name, got, c.want)
		}
	}
	// With nobody signed in there is nobody to name.
	id, err := FromRequest(devSignIn(t, url.Values{"email": {""}, "name": {"Someone"}, "roles": {"user"}}))
	if err != nil || id.Name != "" {
		t.Errorf("a network identity took the name %q (%v)", id.Name, err)
	}
}
