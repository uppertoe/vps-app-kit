// Package device keeps a small, signed value in a cookie on the visitor's
// device. It is the only way an app made from vps-app-template reads or
// writes a cookie; kitlint refuses net/http's cookie calls everywhere else.
//
// The gateway names a signed-in person, but some requests carry nobody: a
// request admitted by a network (access.UserOrNetwork), and every request to
// a public route. An app that must still tell one device from another, such
// as one that remembers which colleague uses a shared computer, keeps that in
// a device cookie. The value is the app's own (an id, or a small struct) and
// is signed, so a visitor can read it but cannot change it or make one up.
// It is not a sign-in: anyone holding the device holds the cookie, so a
// device cookie must never admit anyone to something a role guards.
//
// Every cookie is HttpOnly, SameSite=Lax and Path=/. When the app is served
// over HTTPS it is also Secure and its name carries the __Host- prefix, so a
// sibling site under the same domain cannot set or overwrite it.
package device

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/secure"
)

// MaxValue is the longest encoded cookie value Write accepts. Browsers keep
// about 4 KiB for a cookie's name, value and attributes together.
const MaxValue = 3800

// clockSkew is how far in the future an issue time may lie, for a server
// whose clock has been corrected backwards.
const clockSkew = 5 * time.Minute

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	b64    = base64.RawURLEncoding
)

// ErrTooLarge is returned by Write when the value would not fit in a cookie.
var ErrTooLarge = errors.New("device: the value is too large for a cookie")

// Jar holds the signing key and the attributes shared by an app's cookies.
// Make one at start-up with NewJar and give it to each New.
type Jar struct {
	key    []byte
	secure bool
	now    func() time.Time
	// names holds the name each Cookie made from the Jar is sent under,
	// so that the router can end them all when the workspace changes.
	mu    sync.Mutex
	names []string
}

// register records a cookie's name.
func (j *Jar) register(name string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, n := range j.names {
		if n == name {
			return
		}
	}
	j.names = append(j.names, name)
}

// Names lists the names, as the browser sees them, of every cookie made
// from the Jar, in the order they were made.
func (j *Jar) Names() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.names...)
}

// NewJar returns a Jar that signs with a key derived from secret, a setting
// of at least 32 characters from the app's .env (such as DEVICE_KEY, made
// with `openssl rand -hex 32`). publicOrigin is the app's address as browsers
// see it, as for router.Options; an https origin makes every cookie Secure.
//
// Changing the secret signs every device out of its cookies at once, which is
// the way to revoke them all.
func NewJar(secret, publicOrigin string) (*Jar, error) {
	if len(secret) < 32 {
		return nil, errors.New("device: the cookie secret must be at least 32 characters; make one with openssl rand -hex 32")
	}
	if strings.Contains(strings.ToUpper(secret), "CHANGE_ME") {
		return nil, errors.New("device: the cookie secret is still the placeholder from .env.example")
	}
	if !secure.ExactOrigin(publicOrigin) {
		return nil, fmt.Errorf("device: %q is not an origin alone, such as https://app.example.org", publicOrigin)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("vps-app-kit device cookie v1"))
	return &Jar{key: mac.Sum(nil), secure: strings.HasPrefix(publicOrigin, "https://"), now: time.Now}, nil
}

// Cookie is one named cookie holding a value of type T, which must encode to
// JSON and back unchanged.
type Cookie[T any] struct {
	jar    *Jar
	base   string // the name the app gave
	name   string // the name sent, with __Host- when Secure
	maxAge time.Duration
	legacy *itsDangerous
}

// Option changes how a Cookie reads.
type Option func(*options)

type options struct{ legacy *itsDangerous }

// New returns the cookie called name (lower-case letters, digits and _),
// which a browser keeps for maxAge after it was last written. It panics on a
// bad name or age, so the mistake stops the app at start-up.
func New[T any](j *Jar, name string, maxAge time.Duration, opts ...Option) *Cookie[T] {
	if j == nil {
		panic("device: New needs the Jar from NewJar")
	}
	if !nameRe.MatchString(name) || strings.HasPrefix(name, "kit_") || strings.HasPrefix(name, "vps_") {
		panic(fmt.Sprintf("device: cookie name %q must be lower-case letters, digits and _, and must not start with kit_ or vps_", name))
	}
	// Browsers cap a cookie's life at 400 days.
	if maxAge < time.Minute || maxAge > 400*24*time.Hour {
		panic(fmt.Sprintf("device: cookie %s must last between a minute and 400 days, not %s", name, maxAge))
	}
	var o options
	for _, f := range opts {
		f(&o)
	}
	c := &Cookie[T]{jar: j, base: name, name: name, maxAge: maxAge, legacy: o.legacy}
	if j.secure {
		c.name = "__Host-" + name
	}
	if c.legacy != nil && c.legacy.cookie == c.name {
		panic("device: the legacy cookie must have a different name from the cookie that replaces it")
	}
	j.register(c.name)
	return c
}

// Name is the cookie's name as the browser sees it.
func (c *Cookie[T]) Name() string { return c.name }

// Read returns the cookie's value, and false when the request carries none,
// or one that is unsigned, altered, expired or signed with another secret.
//
// Read may add a Set-Cookie header to w, so call it before writing the
// response. It writes the cookie again when more than half its life has
// passed, so a device in regular use keeps it; and when it accepted the value
// from a legacy cookie (AcceptItsDangerous), it writes the value in the kit's
// format and expires the legacy cookie, so each device moves across on its
// first visit. On a request that has not been answered yet, w may be nil to
// read without writing.
func (c *Cookie[T]) Read(w http.ResponseWriter, r *http.Request) (T, bool) {
	var zero T
	tenanted := gateway.TenancyRequired()
	var b binding
	if tenanted {
		b = bindingOf(r)
	}
	if hc, err := r.Cookie(c.name); err == nil {
		v, issued, ok := c.open(hc.Value, tenanted, b)
		if !ok {
			// On an app with workspaces, a cookie sealed for another
			// person or workspace, or in the format from before, is
			// cleared when a person is signed in, so it never reaches
			// them. A public page leaves it for its owner.
			if tenanted && w != nil && b.sub != "" {
				c.Clear(w)
			}
			return zero, false
		}
		if w != nil && c.jar.now().Sub(issued) > c.maxAge/2 {
			_ = c.write(w, v, tenanted, b)
		}
		return v, true
	}
	if c.legacy == nil || tenanted {
		return zero, false
	}
	hc, err := r.Cookie(c.legacy.cookie)
	if err != nil {
		return zero, false
	}
	raw, ok := c.legacy.open(hc.Value)
	if !ok {
		return zero, false
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return zero, false
	}
	if w != nil {
		if err := c.Write(w, v); err == nil {
			http.SetCookie(w, &http.Cookie{Name: c.legacy.cookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: c.jar.secure, SameSite: http.SameSiteLaxMode})
		}
	}
	return v, true
}

// Write sets the cookie to v, signed and stamped with the time. It returns
// ErrTooLarge rather than send a cookie the browser would drop. On an app
// with workspaces it seals the cookie for the workspace and person the
// router bound to w, and returns ErrUnbound, writing nothing, when w does
// not lead back to the router's writer.
func (c *Cookie[T]) Write(w http.ResponseWriter, v T) error {
	tenanted := gateway.TenancyRequired()
	var b binding
	if tenanted {
		var ok bool
		if b, ok = bindingOfWriter(w); !ok {
			return ErrUnbound
		}
	}
	return c.write(w, v, tenanted, b)
}

func (c *Cookie[T]) write(w http.ResponseWriter, v T, tenanted bool, b binding) error {
	value, err := c.seal(v, c.jar.now(), tenanted, b)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     c.name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(c.maxAge / time.Second),
		HttpOnly: true,
		Secure:   c.jar.secure,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// Clear tells the browser to delete the cookie.
func (c *Cookie[T]) Clear(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: c.name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: c.jar.secure, SameSite: http.SameSiteLaxMode})
}

// The value is "1.<issued unix seconds>.<base64url JSON>.<base64url MAC>".
// The MAC covers the cookie's name as well, so a value signed for one cookie
// is refused by another.
//
// On an app with workspaces the value is "2.<issued>.<JSON>.<MAC>", and the
// MAC also covers the workspace and the person the cookie was written for
// (binding), so it opens only for them. A cookie written on a public page,
// for nobody, opens only for nobody.
func (c *Cookie[T]) seal(v T, now time.Time, tenanted bool, b binding) (string, error) {
	js, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("device: cookie %s: %w", c.base, err)
	}
	version := "1."
	if tenanted {
		version = "2."
	}
	body := version + strconv.FormatInt(now.Unix(), 10) + "." + b64.EncodeToString(js)
	out := body + "." + b64.EncodeToString(c.macFor(body, tenanted, b))
	if len(out) > MaxValue {
		return "", ErrTooLarge
	}
	return out, nil
}

func (c *Cookie[T]) open(value string, tenanted bool, b binding) (T, time.Time, bool) {
	var zero T
	if len(value) > MaxValue {
		return zero, time.Time{}, false
	}
	i := strings.LastIndexByte(value, '.')
	if i < 0 {
		return zero, time.Time{}, false
	}
	body := value[:i]
	sig, err := b64.DecodeString(value[i+1:])
	if err != nil || !hmac.Equal(sig, c.macFor(body, tenanted, b)) {
		return zero, time.Time{}, false
	}
	version := "1"
	if tenanted {
		version = "2"
	}
	parts := strings.Split(body, ".")
	if len(parts) != 3 || parts[0] != version {
		return zero, time.Time{}, false
	}
	secs, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return zero, time.Time{}, false
	}
	issued := time.Unix(secs, 0)
	now := c.jar.now()
	if issued.After(now.Add(clockSkew)) || now.Sub(issued) >= c.maxAge {
		return zero, time.Time{}, false
	}
	js, err := b64.DecodeString(parts[2])
	if err != nil {
		return zero, time.Time{}, false
	}
	var v T
	if err := json.Unmarshal(js, &v); err != nil {
		return zero, time.Time{}, false
	}
	return v, issued, true
}

func (c *Cookie[T]) mac(body string) []byte {
	m := hmac.New(sha256.New, c.jar.key)
	m.Write([]byte(c.base))
	m.Write([]byte{0})
	m.Write([]byte(body))
	return m.Sum(nil)
}

// macFor is mac, followed on an app with workspaces by the binding, so
// that the format of an app without workspaces is unchanged.
func (c *Cookie[T]) macFor(body string, tenanted bool, b binding) []byte {
	if !tenanted {
		return c.mac(body)
	}
	m := hmac.New(sha256.New, c.jar.key)
	m.Write([]byte(c.base))
	m.Write([]byte{0})
	m.Write([]byte(body))
	m.Write([]byte{0})
	m.Write([]byte(b.tenant))
	m.Write([]byte{0})
	m.Write([]byte(b.sub))
	return m.Sum(nil)
}
