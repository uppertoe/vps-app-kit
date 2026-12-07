package tenanted_test

// The builder's test for the reviewer's finding on #102: a handler that
// wraps the ResponseWriter in a type without Unwrap must not seal a cookie
// for nobody, which a public page would then open for whoever holds the
// device.

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// opaque wraps a ResponseWriter and offers no Unwrap.
type opaque struct{ http.ResponseWriter }

func TestWriteThroughAWrapperWithoutUnwrapIsRefused(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	var werr error
	a.rt.HandleFunc("POST /wrapped", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		werr = a.pref.Write(opaque{w}, "alice-secret")
	})
	mk := a.visit(t, alice)
	resp := a.do(a.request("POST", "/wrapped", alice, mk))
	if !errors.Is(werr, device.ErrUnbound) {
		t.Fatalf("Write through a wrapper without Unwrap: %v, want ErrUnbound", werr)
	}
	if c := set(resp, a.pref.Name()); c != nil {
		t.Fatalf("a cookie was written anyway: %v", c)
	}
	// Had one been written for nobody, a public page would open it; none
	// exists, so nothing is read there.
	a.reset()
	a.do(a.request("GET", "/open", person{}))
	if a.s.ok {
		t.Errorf("a public page read %q", a.s.value)
	}
}

// A writer the router never bound, such as one a test or a job makes,
// writes nothing either.
func TestWriteOutsideTheRouterIsRefused(t *testing.T) {
	jar, err := device.NewJar(secret, origin)
	if err != nil {
		t.Fatal(err)
	}
	c := device.New[string](jar, "loose", time.Hour)
	w := &recorder{h: http.Header{}}
	if err := c.Write(w, "x"); !errors.Is(err, device.ErrUnbound) || len(w.h.Values("Set-Cookie")) != 0 {
		t.Errorf("Write outside the router: %v, %v", err, w.h)
	}
}

// A wrapper with Unwrap still reaches the binding, and a public route's
// explicit binding to nobody still writes.
func TestWriteThroughUnwrapAndOnPublicRoutes(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	var werr error
	a.rt.HandleFunc("POST /unwrapped", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		werr = a.pref.Write(&unwrapper{w}, "mine")
	})
	mk := a.visit(t, alice)
	resp := a.do(a.request("POST", "/unwrapped", alice, mk))
	if werr != nil || set(resp, a.pref.Name()) == nil {
		t.Fatalf("Write through a wrapper with Unwrap: %v", werr)
	}
	if set(a.do(a.request("GET", "/open?write=1", person{})), a.pref.Name()) == nil {
		t.Error("a public route could not write a cookie for nobody")
	}
}

type unwrapper struct{ http.ResponseWriter }

func (u *unwrapper) Unwrap() http.ResponseWriter { return u.ResponseWriter }

type recorder struct{ h http.Header }

func (r *recorder) Header() http.Header         { return r.h }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(int)             {}
