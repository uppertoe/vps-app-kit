package device

// Workspaces. On an app whose app.yaml declares tenancy, the same address in
// two workspaces is two accounts, and the gateway can switch a browser from
// one to the other between two requests without clearing the app's
// cookies. Two locks keep one account's device state from reaching another:
//
//   - The router keeps a marker cookie, kit_ws, naming the workspace and
//     person the browser's state belongs to (CheckWorkspace). When a signed
//     request names another, the router ends every cookie made from the Jar
//     before any handler runs.
//   - Each cookie is sealed for the workspace and person it was written for,
//     and opens for nobody else (Cookie.Read).

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// markerName is the marker cookie's name, with __Host- when Secure. An app
// cannot make a cookie of that name: New refuses the kit_ prefix.
const markerName = "kit_ws"

// markerAge is how long a browser keeps the marker. A browser without one
// counts as the person now signed in, which is safe because every cookie
// is also sealed for its person.
const markerAge = 30 * 24 * time.Hour

// binding is the workspace and person a cookie is sealed for; both are ""
// for a request that names nobody.
type binding struct{ tenant, sub string }

// bindingOf is the binding of the request's identity, as the router
// attached it.
func bindingOf(r *http.Request) binding {
	id, ok := gateway.From(r.Context())
	if !ok || !id.Named() {
		return binding{}
	}
	return binding{tenant: id.Tenant, sub: id.Email}
}

// boundWriter carries the binding of the request it answers, so that Write,
// which takes no request, seals for the right person.
type boundWriter struct {
	http.ResponseWriter
	b binding
}

func (w *boundWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *boundWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// bindingOfWriter finds the binding the router put on w, through any
// writers wrapped round it. ok is false when there is none: a writer the
// router never bound, or a wrapper with no Unwrap method that hides it.
// The caller then refuses to write rather than seal for nobody.
func bindingOfWriter(w http.ResponseWriter) (b binding, ok bool) {
	for w != nil {
		if bw, isBound := w.(*boundWriter); isBound {
			return bw.b, true
		}
		u, canUnwrap := w.(interface{ Unwrap() http.ResponseWriter })
		if !canUnwrap {
			return binding{}, false
		}
		w = u.Unwrap()
	}
	return binding{}, false
}

// ErrUnbound is Write's answer on an app with workspaces when it cannot
// tell whom the cookie is for: the writer is not the one the router passed
// to the handler, or is wrapped in a type without an Unwrap method that
// returns the writer it wraps. Nothing is written, because a cookie sealed
// for nobody would open on a public page for whoever holds the device.
var ErrUnbound = errors.New("device: on an app with workspaces a cookie is written only through the router's ResponseWriter, or a wrapper with an Unwrap method returning it, so that it is sealed for the person it belongs to")

// BindWriter returns w carrying the identity of r's context, for the router
// of an app with workspaces to pass to a route's handler: Write then seals
// each cookie for that workspace and person. On a public or webhook route
// the context names nobody, and the cookie is sealed, explicitly, for
// nobody.
func BindWriter(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	return &boundWriter{ResponseWriter: w, b: bindingOf(r)}
}

// MarkerName is the marker cookie's name as the browser sees it.
func (j *Jar) MarkerName() string {
	if j.secure {
		return "__Host-" + markerName
	}
	return markerName
}

// marker is the marker's value for app, tenant and sub: a MAC of the three,
// so the cookie names no address, and a marker made for another app, even
// with the same secret, never matches.
func (j *Jar) marker(app, tenant, sub string) string {
	m := hmac.New(sha256.New, j.key)
	m.Write([]byte("kit_ws marker v1"))
	for _, s := range []string{app, tenant, sub} {
		m.Write([]byte{0})
		m.Write([]byte(s))
	}
	return "w1." + b64.EncodeToString(m.Sum(nil))
}

// CheckWorkspace compares the browser's marker with the workspace and
// person the request's verified identity names, for the router of an app
// with workspaces, before any handler runs. It answers whether the
// browser's state belonged to someone else.
//
//   - No marker: the browser starts here; the marker is written, and the
//     answer is false.
//   - One marker that matches: nothing changes, and the answer is false.
//   - Anything else, including a marker for another person or workspace,
//     one that does not verify, and more than one marker: every cookie made
//     from the Jar, and the marker, are expired in w and deleted from r, so
//     no handler can read them, a fresh marker is written, and the answer is
//     true.
func (j *Jar) CheckWorkspace(w http.ResponseWriter, r *http.Request, app, tenant, sub string) bool {
	name := j.MarkerName()
	want := j.marker(app, tenant, sub)
	var found []string
	for _, c := range r.Cookies() {
		if c.Name == name {
			found = append(found, c.Value)
		}
	}
	if len(found) == 1 && hmac.Equal([]byte(found[0]), []byte(want)) {
		return false
	}
	reset := len(found) > 0 || hasCookie(r, name)
	if reset {
		drop := map[string]bool{name: true}
		for _, n := range j.Names() {
			drop[n] = true
			http.SetCookie(w, &http.Cookie{Name: n, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: j.secure, SameSite: http.SameSiteLaxMode})
		}
		stripCookies(r, drop)
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: want, Path: "/", MaxAge: int(markerAge / time.Second), HttpOnly: true, Secure: j.secure, SameSite: http.SameSiteLaxMode})
	return reset
}

// hasCookie reports whether any Cookie header names name, including a pair
// net/http would not parse.
func hasCookie(r *http.Request, name string) bool {
	for _, line := range r.Header.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			n, _, _ := strings.Cut(strings.TrimSpace(part), "=")
			if n == name {
				return true
			}
		}
	}
	return false
}

// stripCookies rewrites r's Cookie headers without the pairs named in drop.
func stripCookies(r *http.Request, drop map[string]bool) {
	var keep []string
	for _, line := range r.Header.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			n, _, _ := strings.Cut(p, "=")
			if !drop[strings.TrimSpace(n)] {
				keep = append(keep, p)
			}
		}
	}
	r.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Header.Set("Cookie", strings.Join(keep, "; "))
	}
}
