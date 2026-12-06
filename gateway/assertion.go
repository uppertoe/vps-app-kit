package gateway

// The signed identity assertion.
//
// Beside the Remote-* headers, the gateway sends Remote-Assertion: a compact
// JWS, signed with Ed25519 (alg EdDSA), whose claims repeat those headers for
// one app. The headers alone are trustworthy only while Caddy is the sole way
// into the container. An app that checks the assertion no longer depends on
// that alone: a request that reaches it by another path cannot carry a valid
// assertion, because only the gateway holds the signing key.
//
// The token, as the gateway mints it (vps-scaffold-auth internal/assertion):
//
//	header  {"alg":"EdDSA","typ":"JWT","kid":"<RFC 7638 thumbprint>"}
//	claims  {"iss":"https://auth.<domain>","aud":"<app>","sub":"<Remote-User>",
//	         "roles":"<Remote-Roles>","reader":"person|network|card",
//	         "iat":<unix>,"exp":<iat+60>,"jti":"<random>"}
//
// The public keys are published in the server repo as
// apps/<gateway>/signing-keys.pub, one "kid x" line per key, and mounted
// read-only into the app. The verifier accepts every key the file lists, so a
// rotation publishes the next key beside the current one first, and the file
// is read again when it changes, without a restart.

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HeaderAssertion carries the gateway's signed identity assertion.
const HeaderAssertion = "Remote-Assertion"

// HeaderReader is the kind of reader the gateway admitted. The guards do not
// pass it to the app, so the kit takes it from the assertion instead; it is
// deleted on public routes.
const HeaderReader = "Remote-Reader"

// The settings an app reads from its environment (see VerifierFromEnv).
const (
	// EnvAssertion is off, warn or enforce. Default off.
	EnvAssertion = "GATEWAY_ASSERTION"
	// EnvSigningKeysFile is the path of the mounted key set. Default
	// DefaultSigningKeysFile.
	EnvSigningKeysFile = "GATEWAY_SIGNING_KEYS_FILE"
)

// DefaultSigningKeysFile is where the server mounts the gateway's published
// key set, the same path the gateway reads its own copy from.
const DefaultSigningKeysFile = "/etc/vps-auth/signing-keys.pub"

// AssertionSkew is the clock difference allowed between the gateway and the
// app, on both the expiry and the issue time.
const AssertionSkew = 30 * time.Second

// AssertionAlg is the only algorithm accepted.
const AssertionAlg = "EdDSA"

// maxAssertion caps the token's length before any decoding. The gateway's
// tokens are a few hundred bytes.
const maxAssertion = 8 << 10

// reloadEvery is how often, at most, the key set file is checked for a
// change. An unknown kid checks it sooner, at most once a second, so a key
// published during a rotation is picked up at once.
const (
	reloadEvery      = 5 * time.Second
	reloadUnknownKid = time.Second
)

// AssertionMode says what the router does with the assertion.
type AssertionMode int

const (
	// AssertionOff ignores the assertion, as the kit did before it existed.
	AssertionOff AssertionMode = iota
	// AssertionWarn checks every assertion and logs each failure, but admits
	// the request on its Remote-* headers alone. Run a server in this mode
	// first, and move it to enforce once its logs are clean.
	AssertionWarn
	// AssertionEnforce refuses, with 401, every gated request whose
	// assertion is missing or fails any check.
	AssertionEnforce
)

func (m AssertionMode) String() string {
	switch m {
	case AssertionWarn:
		return "warn"
	case AssertionEnforce:
		return "enforce"
	}
	return "off"
}

// ParseAssertionMode reads off, warn or enforce. An empty value is off.
func ParseAssertionMode(s string) (AssertionMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off":
		return AssertionOff, nil
	case "warn":
		return AssertionWarn, nil
	case "enforce":
		return AssertionEnforce, nil
	}
	return AssertionOff, fmt.Errorf("gateway: %s must be off, warn or enforce, not %q", EnvAssertion, s)
}

// Errors returned by Verifier.Verify. Each means the assertion does not vouch
// for the request.
var (
	ErrAssertionMissing   = errors.New("gateway: the request carries no signed identity assertion")
	ErrAssertionRepeated  = errors.New("gateway: the signed identity assertion was sent more than once")
	ErrAssertionMalformed = errors.New("gateway: the signed identity assertion is malformed")
	ErrAssertionAlg       = errors.New("gateway: the signed identity assertion uses an algorithm other than EdDSA")
	ErrAssertionKey       = errors.New("gateway: the signed identity assertion names a key the published key set does not list")
	ErrAssertionSignature = errors.New("gateway: the signed identity assertion's signature does not verify")
	ErrAssertionAudience  = errors.New("gateway: the signed identity assertion was issued for another app")
	ErrAssertionExpired   = errors.New("gateway: the signed identity assertion has expired")
	ErrAssertionEarly     = errors.New("gateway: the signed identity assertion is not valid yet")
	ErrAssertionMismatch  = errors.New("gateway: the identity headers differ from the signed identity assertion")
	ErrAssertionNoKeys    = errors.New("gateway: no signing keys are loaded")
)

// Assertion is a verified assertion's claims.
type Assertion struct {
	Issuer   string
	Audience string
	// Subject equals Remote-User and Remote-Email: an address, a
	// break-glass card's "breakglass:<label>", or "" for a network.
	Subject string
	// Roles equals Remote-Roles.
	Roles string
	// Reader is person, network or card, as the gateway admitted the
	// request.
	Reader   string
	IssuedAt time.Time
	Expires  time.Time
	ID       string
	KeyID    string
}

// claimBindings pairs each identity claim with the header that must carry
// exactly the same bytes. A request is refused when any pair differs, so the
// app never acts on a header the gateway did not sign.
//
// This table is the hook for later claims. Once the gateway signs a tenant
// claim (kit #48 reads the tenant from Remote-Tenant), add the row
// {"tenant", "Remote-Tenant"} here, and delete Remote-Tenant in StripHeaders.
// A claim absent from the assertion binds its header to empty, so a gateway
// that does not yet sign the tenant admits only requests with no tenant
// header, and one that signs it is checked like Remote-User.
var claimBindings = []struct{ claim, header string }{
	{"sub", HeaderUser},
	{"sub", HeaderEmail},
	{"roles", HeaderRoles},
}

// b64 is base64url without padding, refusing non-canonical trailing bits.
var b64 = base64.RawURLEncoding.Strict()

// KeyID is the RFC 7638 thumbprint of an Ed25519 public key, as the gateway
// names its keys: the SHA-256 of the OKP JWK's required members in
// lexicographic order, in base64url without padding.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + base64.RawURLEncoding.EncodeToString(pub) + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// KeySet is the gateway's published public keys, by kid.
type KeySet map[string]ed25519.PublicKey

// ParseKeySet reads a published key set: one key per line as "kid x", where
// x is the 32-byte public key in base64url. Blank lines and lines starting
// with # are skipped. A kid that is not the thumbprint of its key, a key of
// the wrong length and a kid listed twice are refused, as the gateway refuses
// them.
func ParseKeySet(r io.Reader) (KeySet, error) {
	set := KeySet{}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("line %d: want a kid and a public key, separated by a space", n)
		}
		raw, err := b64.DecodeString(f[1])
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("line %d: the public key is not %d bytes in base64url", n, ed25519.PublicKeySize)
		}
		pub := ed25519.PublicKey(raw)
		if KeyID(pub) != f[0] {
			return nil, fmt.Errorf("line %d: the kid %s is not the thumbprint of its key", n, f[0])
		}
		if _, dup := set[f[0]]; dup {
			return nil, fmt.Errorf("line %d: the kid %s is listed twice", n, f[0])
		}
		set[f[0]] = pub
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return set, nil
}

// VerifierOptions configure a Verifier.
type VerifierOptions struct {
	Mode AssertionMode
	// App is the app's name as the gateway knows it, app.yaml's name: the
	// first argument of the app's import role guards, which the gateway
	// signs as the audience. Required unless Mode is off.
	App string
	// KeysFile is the mounted key set. Default DefaultSigningKeysFile.
	KeysFile string
	// Keys, when set, is used instead of KeysFile and never reloaded. For
	// tests.
	Keys KeySet
	// Skew is the clock difference allowed. Default AssertionSkew.
	Skew time.Duration
	// Now is the clock. Default time.Now.
	Now func() time.Time
	// Log receives warn mode's reports and the key set's reloads. Default
	// slog.Default() at the time of logging.
	Log *slog.Logger
}

// Verifier checks the gateway's signed identity assertion. It is safe for
// concurrent use.
type Verifier struct {
	o    VerifierOptions
	keys atomic.Pointer[keyState]
	// mu serialises reloads.
	mu sync.Mutex
	// warned rate-limits warn mode's log lines, one a minute per reason.
	warned sync.Map
}

type keyState struct {
	set     KeySet
	mod     time.Time
	size    int64
	checked time.Time
}

// NewVerifier returns a verifier. With Mode off it checks nothing and needs
// nothing else. Otherwise App is required, and the key set must load and list
// at least one key in enforce mode; in warn mode a key set that does not load
// is logged and tried again as requests arrive.
func NewVerifier(o VerifierOptions) (*Verifier, error) {
	if o.Skew <= 0 {
		o.Skew = AssertionSkew
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.KeysFile == "" {
		o.KeysFile = DefaultSigningKeysFile
	}
	v := &Verifier{o: o}
	if o.Mode == AssertionOff {
		return v, nil
	}
	if !siteName(o.App) {
		return nil, fmt.Errorf("gateway: %s is %s, so the app must know its own name, app.yaml's name, to check the assertion's audience (router.Options.App); got %q", EnvAssertion, o.Mode, o.App)
	}
	if o.Keys != nil {
		v.keys.Store(&keyState{set: o.Keys, checked: o.Now()})
		if len(o.Keys) == 0 && o.Mode == AssertionEnforce {
			return nil, fmt.Errorf("gateway: %s is enforce, but the key set lists no key", EnvAssertion)
		}
		return v, nil
	}
	st, err := loadKeys(o.KeysFile, o.Now())
	switch {
	case err != nil && o.Mode == AssertionEnforce:
		return nil, fmt.Errorf("gateway: %s is enforce, but the gateway's key set %s did not load: %v", EnvAssertion, o.KeysFile, err)
	case err == nil && len(st.set) == 0 && o.Mode == AssertionEnforce:
		return nil, fmt.Errorf("gateway: %s is enforce, but the gateway's key set %s lists no key", EnvAssertion, o.KeysFile)
	case err != nil:
		v.logger().Warn("signed identity: the gateway's key set did not load; every assertion will be reported until it does", "mode", o.Mode.String(), "file", o.KeysFile, "error", err.Error())
		v.keys.Store(&keyState{set: KeySet{}, checked: o.Now()})
	default:
		v.keys.Store(st)
	}
	return v, nil
}

// VerifierFromEnv builds the verifier from GATEWAY_ASSERTION and
// GATEWAY_SIGNING_KEYS_FILE, for the app named app. log may be nil.
func VerifierFromEnv(app string, log *slog.Logger) (*Verifier, error) {
	mode, err := ParseAssertionMode(os.Getenv(EnvAssertion))
	if err != nil {
		return nil, err
	}
	return NewVerifier(VerifierOptions{Mode: mode, App: app, KeysFile: strings.TrimSpace(os.Getenv(EnvSigningKeysFile)), Log: log})
}

// Mode is the verifier's mode. A nil verifier is off.
func (v *Verifier) Mode() AssertionMode {
	if v == nil {
		return AssertionOff
	}
	return v.o.Mode
}

// KeyIDs lists the kids the verifier accepts, for the start-up log.
func (v *Verifier) KeyIDs() []string {
	st := v.keys.Load()
	if st == nil {
		return nil
	}
	out := make([]string, 0, len(st.set))
	for k := range st.set {
		out = append(out, k)
	}
	return out
}

// App is the audience the verifier accepts.
func (v *Verifier) App() string { return v.o.App }

// KeysFile is the key set's path, or "" when the keys were given directly.
func (v *Verifier) KeysFile() string {
	if v.o.Keys != nil {
		return ""
	}
	return v.o.KeysFile
}

func (v *Verifier) logger() *slog.Logger {
	if v.o.Log != nil {
		return v.o.Log
	}
	return slog.Default()
}

func loadKeys(path string, now time.Time) (*keyState, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	set, err := ParseKeySet(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, err
	}
	return &keyState{set: set, mod: fi.ModTime(), size: fi.Size(), checked: now}, nil
}

// current returns the key set, reading the file again when it has changed
// since the last look. A file that no longer loads keeps the keys already
// loaded, and the failure is logged.
func (v *Verifier) current(unknownKid bool) KeySet {
	st := v.keys.Load()
	if v.o.Keys != nil {
		return st.set
	}
	now := v.o.Now()
	wait := reloadEvery
	if unknownKid {
		wait = reloadUnknownKid
	}
	if now.Sub(st.checked) < wait {
		return st.set
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if st = v.keys.Load(); now.Sub(st.checked) < wait {
		return st.set
	}
	fi, err := os.Stat(v.o.KeysFile)
	if err == nil && fi.ModTime().Equal(st.mod) && fi.Size() == st.size && st.mod != (time.Time{}) {
		next := *st
		next.checked = now
		v.keys.Store(&next)
		return st.set
	}
	fresh, err := loadKeys(v.o.KeysFile, now)
	if err != nil {
		v.logger().Error("signed identity: the gateway's key set did not load again; the keys already loaded stay in use", "file", v.o.KeysFile, "error", err.Error())
		next := *st
		next.checked = now
		v.keys.Store(&next)
		return st.set
	}
	if !sameKeys(fresh.set, st.set) {
		v.logger().Info("signed identity: the gateway's key set changed", "file", v.o.KeysFile, "keys", len(fresh.set))
	}
	v.keys.Store(fresh)
	return fresh.set
}

func sameKeys(a, b KeySet) bool {
	if len(a) != len(b) {
		return false
	}
	for k, p := range a {
		if q, ok := b[k]; !ok || !p.Equal(q) {
			return false
		}
	}
	return true
}

// placeholder is what a Caddy guard copies when the gateway sent no
// Remote-Assertion at all: its own placeholder text.
const placeholder = "{http.reverse_proxy.header.Remote-Assertion}"

// Verify checks the request's assertion: exactly one, well formed, EdDSA,
// signed by a key in the key set, for this app, within its validity allowing
// for skew, and with claims equal to the identity headers. It returns the
// assertion's claims or one of the ErrAssertion errors.
func (v *Verifier) Verify(r *http.Request) (Assertion, error) {
	vals := r.Header.Values(HeaderAssertion)
	if len(vals) > 1 {
		return Assertion{}, ErrAssertionRepeated
	}
	tok := ""
	if len(vals) == 1 {
		tok = strings.TrimSpace(vals[0])
	}
	if tok == "" || tok == placeholder {
		return Assertion{}, ErrAssertionMissing
	}
	a, claims, err := v.parse(tok)
	if err != nil {
		return Assertion{}, err
	}
	if a.Audience != v.o.App {
		return Assertion{}, ErrAssertionAudience
	}
	now := v.o.Now()
	if now.After(a.Expires.Add(v.o.Skew)) {
		return Assertion{}, ErrAssertionExpired
	}
	if a.IssuedAt.After(now.Add(v.o.Skew)) {
		return Assertion{}, ErrAssertionEarly
	}
	if _, ok := claims["nbf"]; ok {
		n, ok := claimInt(claims, "nbf")
		if !ok {
			return Assertion{}, ErrAssertionMalformed
		}
		if time.Unix(n, 0).After(now.Add(v.o.Skew)) {
			return Assertion{}, ErrAssertionEarly
		}
	}
	for _, b := range claimBindings {
		want := ""
		if _, ok := claims[b.claim]; ok {
			if want, ok = claimString(claims, b.claim); !ok {
				return Assertion{}, ErrAssertionMalformed
			}
		}
		got := r.Header.Values(b.header)
		switch {
		case len(got) > 1:
			return Assertion{}, ErrAssertionMismatch
		case len(got) == 0 && want != "":
			return Assertion{}, ErrAssertionMismatch
		case len(got) == 1 && got[0] != want:
			return Assertion{}, ErrAssertionMismatch
		}
	}
	return a, nil
}

// parse decodes and authenticates the token: everything Verify checks that
// does not depend on the request.
func (v *Verifier) parse(tok string) (Assertion, map[string]json.RawMessage, error) {
	if len(tok) > maxAssertion || strings.Count(tok, ".") != 2 {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	h64, rest, _ := strings.Cut(tok, ".")
	c64, s64, _ := strings.Cut(rest, ".")
	hb, err1 := b64.DecodeString(h64)
	cb, err2 := b64.DecodeString(c64)
	sig, err3 := b64.DecodeString(s64)
	if err1 != nil || err2 != nil || err3 != nil || len(sig) != ed25519.SignatureSize {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	var hdr map[string]json.RawMessage
	if err := strictJSON(hb, &hdr); err != nil || hdr == nil {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	alg, okAlg := claimString(hdr, "alg")
	kid, okKid := claimString(hdr, "kid")
	typ, okTyp := claimString(hdr, "typ")
	if !okAlg || alg != AssertionAlg {
		return Assertion{}, nil, ErrAssertionAlg
	}
	if _, crit := hdr["crit"]; crit || !okKid || kid == "" || (!okTyp && hdr["typ"] != nil) || (okTyp && typ != "JWT") {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	set := v.current(false)
	pub, ok := set[kid]
	if !ok {
		if pub, ok = v.current(true)[kid]; !ok {
			if len(set) == 0 {
				return Assertion{}, nil, ErrAssertionNoKeys
			}
			return Assertion{}, nil, ErrAssertionKey
		}
	}
	signed := tok[:len(h64)+1+len(c64)]
	if !ed25519.Verify(pub, []byte(signed), sig) {
		if !signatureSwitchedOff() {
			return Assertion{}, nil, ErrAssertionSignature
		}
		noteSignatureMutation(true)
	} else {
		noteSignatureMutation(false)
	}
	var claims map[string]json.RawMessage
	if err := strictJSON(cb, &claims); err != nil || claims == nil {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	var a Assertion
	var iat, exp int64
	var ok1, ok2, ok3, ok4, ok5 bool
	a.Audience, ok1 = claimString(claims, "aud")
	a.Subject, ok2 = claimString(claims, "sub")
	a.Roles, ok3 = claimString(claims, "roles")
	iat, ok4 = claimInt(claims, "iat")
	exp, ok5 = claimInt(claims, "exp")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || exp < iat {
		return Assertion{}, nil, ErrAssertionMalformed
	}
	// The optional claims are read when they are strings and otherwise
	// left empty: nothing decides on them.
	a.Issuer, _ = claimString(claims, "iss")
	a.Reader, _ = claimString(claims, "reader")
	a.ID, _ = claimString(claims, "jti")
	a.IssuedAt, a.Expires, a.KeyID = time.Unix(iat, 0), time.Unix(exp, 0), kid
	return a, claims, nil
}

// claimString reads a string member by its exact name.
func claimString(m map[string]json.RawMessage, k string) (string, bool) {
	raw, ok := m[k]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// claimInt reads a whole-number member by its exact name.
func claimInt(m map[string]json.RawMessage, k string) (int64, bool) {
	raw, ok := m[k]
	if !ok {
		return 0, false
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

// strictJSON decodes one JSON object and refuses trailing data or a key that
// appears twice, so that the claims the kit reads are the claims signed,
// with no room for two parsers to read them differently.
func strictJSON(b []byte, into any) error {
	if err := noDuplicateKeys(b); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if err := d.Decode(into); err != nil {
		return err
	}
	if d.More() {
		return errors.New("trailing data")
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// noDuplicateKeys refuses a top-level object with a repeated key. Nested
// values are skipped whole; the assertion's claims are flat.
func noDuplicateKeys(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return errors.New("not an object")
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		key, ok := k.(string)
		if !ok {
			return errors.New("not an object")
		}
		if seen[key] {
			return fmt.Errorf("the key %q appears twice", key)
		}
		seen[key] = true
		var skip json.RawMessage
		if err := d.Decode(&skip); err != nil {
			return err
		}
	}
	return nil
}

// Report logs one failed check in warn mode, at most once a minute for each
// kind of failure, with the number of others since. It names the path and
// the failure, never the token or the identity.
func (v *Verifier) Report(r *http.Request, err error) {
	now := v.o.Now()
	key := err.Error()
	type tally struct {
		mu     sync.Mutex
		last   time.Time
		missed int
	}
	t, _ := v.warned.LoadOrStore(key, &tally{})
	tl := t.(*tally)
	tl.mu.Lock()
	if !tl.last.IsZero() && now.Sub(tl.last) < time.Minute {
		tl.missed++
		tl.mu.Unlock()
		return
	}
	missed := tl.missed
	tl.last, tl.missed = now, 0
	tl.mu.Unlock()
	v.logger().Warn("signed identity: a gated request would be refused in enforce mode",
		"mode", v.o.Mode.String(), "reason", strings.TrimPrefix(key, "gateway: "), "path", r.URL.Path, "similar_since_last_report", missed)
}

// siteName mirrors the router's rule for an app's name.
func siteName(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
