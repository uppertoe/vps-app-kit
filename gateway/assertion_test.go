package gateway_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

var now = time.Unix(1_800_000_000, 0)

func clock() time.Time { return now }

// request builds a gated request as Caddy forwards it, with the headers the
// gateway answered and the assertion tok.
func request(sub, roles, tok string) *http.Request {
	r := httptest.NewRequest("GET", "/notes", nil)
	r.Header.Set(gateway.HeaderUser, sub)
	r.Header.Set(gateway.HeaderEmail, sub)
	r.Header.Set(gateway.HeaderRoles, roles)
	if tok != "" {
		r.Header.Set(gateway.HeaderAssertion, tok)
	}
	return r
}

func verifier(t *testing.T, mode gateway.AssertionMode, keys ...signedid.Key) *gateway.Verifier {
	t.Helper()
	set := gateway.KeySet{}
	for _, k := range keys {
		set[k.KID] = k.Public()
	}
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: mode, App: "notes", Keys: set, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVerifyAdmitsTheGatewaysAssertion(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	for _, c := range []struct{ name, sub, roles, reader string }{
		{"person", "ann@example.org", "user,admin", "person"},
		{"network", "", "user", "network"},
		{"card", "breakglass:Front desk", "user", "card"},
		{"address with non-ASCII", "zoë@example.org", "user", "person"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tok := k.Mint(signedid.NewClaims("notes", c.sub, c.roles, c.reader, now))
			a, err := v.Verify(request(c.sub, c.roles, tok))
			if err != nil {
				t.Fatal(err)
			}
			if a.Subject != c.sub || a.Roles != c.roles || a.Reader != c.reader || a.KeyID != k.KID || a.Audience != "notes" {
				t.Fatalf("%+v", a)
			}
		})
	}
}

// Every refusal, each with the error that names it.
func TestVerifyRefusals(t *testing.T) {
	k := signedid.Generate()
	other := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	good := signedid.NewClaims("notes", "ann@example.org", "user", "person", now)
	mint := func(edit func(*signedid.Claims)) string {
		c := good
		edit(&c)
		return k.Mint(c)
	}
	tok := k.Mint(good)
	parts := strings.Split(tok, ".")
	flipped := []byte(parts[2])
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	unknownKid := signedid.Key{Private: k.Private, KID: other.KID}
	cases := []struct {
		name string
		req  func() *http.Request
		err  error
	}{
		{"missing", func() *http.Request { return request("ann@example.org", "user", "") }, gateway.ErrAssertionMissing},
		{"empty, from a gateway with no signing key", func() *http.Request {
			r := request("ann@example.org", "user", "")
			r.Header.Set(gateway.HeaderAssertion, "")
			return r
		}, gateway.ErrAssertionMissing},
		{"Caddy's placeholder, from a gateway too old to sign", func() *http.Request {
			return request("ann@example.org", "user", "{http.reverse_proxy.header.Remote-Assertion}")
		}, gateway.ErrAssertionMissing},
		{"sent twice", func() *http.Request {
			r := request("ann@example.org", "user", tok)
			r.Header.Add(gateway.HeaderAssertion, tok)
			return r
		}, gateway.ErrAssertionRepeated},
		{"bad signature", func() *http.Request {
			return request("ann@example.org", "user", parts[0]+"."+parts[1]+"."+string(flipped))
		}, gateway.ErrAssertionSignature},
		{"signed by a key the set does not list, under a listed kid", func() *http.Request {
			c := good
			bad := signedid.Key{Private: other.Private, KID: k.KID}
			return request("ann@example.org", "user", bad.Mint(c))
		}, gateway.ErrAssertionSignature},
		{"claims edited after signing", func() *http.Request {
			c := good
			c.Roles = "user,admin"
			forged := strings.Split(k.Mint(c), ".")
			return request("ann@example.org", "user,admin", parts[0]+"."+forged[1]+"."+parts[2])
		}, gateway.ErrAssertionSignature},
		{"unknown kid", func() *http.Request { return request("ann@example.org", "user", unknownKid.Mint(good)) }, gateway.ErrAssertionKey},
		{"wrong audience, a replay from another app", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) { c.Aud = "payroll" }))
		}, gateway.ErrAssertionAudience},
		{"audience differs in case", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) { c.Aud = "Notes" }))
		}, gateway.ErrAssertionAudience},
		{"expired beyond the skew", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) {
				c.Iat = now.Add(-2 * time.Minute).Unix()
				c.Exp = now.Add(-31 * time.Second).Unix()
			}))
		}, gateway.ErrAssertionExpired},
		{"issued in the future beyond the skew", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) {
				c.Iat = now.Add(31 * time.Second).Unix()
				c.Exp = c.Iat + 60
			}))
		}, gateway.ErrAssertionEarly},
		{"not before, beyond the skew", func() *http.Request {
			body := `{"aud":"notes","sub":"ann@example.org","roles":"user","iat":` + itoa(now.Unix()) + `,"exp":` + itoa(now.Unix()+60) + `,"nbf":` + itoa(now.Unix()+45) + `}`
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(body)))
		}, gateway.ErrAssertionEarly},
		{"Remote-User differs", func() *http.Request {
			r := request("ann@example.org", "user", tok)
			r.Header.Set(gateway.HeaderUser, "bob@example.org")
			return r
		}, gateway.ErrAssertionMismatch},
		{"Remote-Email differs", func() *http.Request {
			r := request("ann@example.org", "user", tok)
			r.Header.Set(gateway.HeaderEmail, "boss@example.org")
			return r
		}, gateway.ErrAssertionMismatch},
		{"Remote-Email differs only in case", func() *http.Request {
			r := request("ann@example.org", "user", tok)
			r.Header.Set(gateway.HeaderEmail, "Ann@example.org")
			return r
		}, gateway.ErrAssertionMismatch},
		{"Remote-Roles widened", func() *http.Request {
			return request("ann@example.org", "user,admin", tok)
		}, gateway.ErrAssertionMismatch},
		{"Remote-Roles reordered", func() *http.Request {
			return request("ann@example.org", "user,admin", mint(func(c *signedid.Claims) { c.Roles = "admin,user" }))
		}, gateway.ErrAssertionMismatch},
		{"Remote-Roles sent twice", func() *http.Request {
			r := request("ann@example.org", "user", tok)
			r.Header.Add(gateway.HeaderRoles, "admin")
			return r
		}, gateway.ErrAssertionMismatch},
		{"a network's assertion with an address in the headers", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) { c.Sub = ""; c.Reader = "network" }))
		}, gateway.ErrAssertionMismatch},
		{"headers without an address, assertion with one", func() *http.Request {
			r := request("", "user", tok)
			r.Header.Del(gateway.HeaderUser)
			r.Header.Del(gateway.HeaderEmail)
			return r
		}, gateway.ErrAssertionMismatch},
		{"alg none", func() *http.Request {
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"none","typ":"JWT","kid":"`+k.KID+`"}`, mustJSON(good)))
		}, gateway.ErrAssertionAlg},
		{"alg HS256", func() *http.Request {
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"HS256","typ":"JWT","kid":"`+k.KID+`"}`, mustJSON(good)))
		}, gateway.ErrAssertionAlg},
		{"a crit header", func() *http.Request {
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`","crit":["exp"]}`, mustJSON(good)))
		}, gateway.ErrAssertionMalformed},
		{"a header key twice", func() *http.Request {
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, mustJSON(good)))
		}, gateway.ErrAssertionMalformed},
		{"a claim twice", func() *http.Request {
			body := strings.Replace(string(mustJSON(good)), `"aud":"notes"`, `"aud":"notes","aud":"notes"`, 1)
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(body)))
		}, gateway.ErrAssertionMalformed},
		{"audience as a list", func() *http.Request {
			body := strings.Replace(string(mustJSON(good)), `"aud":"notes"`, `"aud":["notes"]`, 1)
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(body)))
		}, gateway.ErrAssertionMalformed},
		{"no exp", func() *http.Request {
			body := `{"aud":"notes","sub":"ann@example.org","roles":"user","iat":` + itoa(now.Unix()) + `}`
			return request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(body)))
		}, gateway.ErrAssertionMalformed},
		{"exp before iat", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) { c.Exp = c.Iat - 1 }))
		}, gateway.ErrAssertionMalformed},
		{"two parts", func() *http.Request { return request("ann@example.org", "user", parts[0]+"."+parts[1]) }, gateway.ErrAssertionMalformed},
		{"four parts", func() *http.Request { return request("ann@example.org", "user", tok+".x") }, gateway.ErrAssertionMalformed},
		{"padded base64", func() *http.Request { return request("ann@example.org", "user", tok+"=") }, gateway.ErrAssertionMalformed},
		{"too long", func() *http.Request {
			return request("ann@example.org", "user", mint(func(c *signedid.Claims) { c.Jti = strings.Repeat("x", 9000) }))
		}, gateway.ErrAssertionMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := v.Verify(c.req())
			if !errors.Is(err, c.err) {
				t.Fatalf("got %v, want %v", err, c.err)
			}
		})
	}
}

func TestVerifyAllowsSkew(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	c := signedid.NewClaims("notes", "ann@example.org", "user", "person", now.Add(-89*time.Second))
	if _, err := v.Verify(request("ann@example.org", "user", k.Mint(c))); err != nil {
		t.Fatalf("an assertion 29 s past its expiry: %v", err)
	}
	c = signedid.NewClaims("notes", "ann@example.org", "user", "person", now.Add(29*time.Second))
	if _, err := v.Verify(request("ann@example.org", "user", k.Mint(c))); err != nil {
		t.Fatalf("an assertion issued 29 s ahead: %v", err)
	}
}

// Unknown claims, uid among them, are ignored.
func TestVerifyIgnoresUnknownClaims(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	body := `{"aud":"notes","sub":"ann@example.org","roles":"user","iat":` + itoa(now.Unix()) + `,"exp":` + itoa(now.Unix()+60) + `,"uid":42,"future":{"x":[1,2]}}`
	if _, err := v.Verify(request("ann@example.org", "user", k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(body)))); err != nil {
		t.Fatal(err)
	}
}

func TestNewVerifier(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.pub")
	empty := filepath.Join(dir, "empty.pub")
	if err := os.WriteFile(empty, []byte("# no keys yet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		o    gateway.VerifierOptions
		ok   bool
	}{
		{"off needs nothing", gateway.VerifierOptions{}, true},
		{"enforce needs the app's name", gateway.VerifierOptions{Mode: gateway.AssertionEnforce, KeysFile: empty}, false},
		{"warn needs the app's name", gateway.VerifierOptions{Mode: gateway.AssertionWarn, KeysFile: empty}, false},
		{"the app's name must be a site name", gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "Notes App", KeysFile: empty}, false},
		{"enforce refuses a missing key set", gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", KeysFile: missing}, false},
		{"enforce refuses an empty key set", gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", KeysFile: empty}, false},
		{"warn starts with a missing key set", gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "notes", KeysFile: missing,
			Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			v, err := gateway.NewVerifier(c.o)
			v.Close()
			if (err == nil) != c.ok {
				t.Fatalf("err %v, want ok %v", err, c.ok)
			}
		})
	}
}

func TestParseAssertionMode(t *testing.T) {
	for in, want := range map[string]gateway.AssertionMode{"": gateway.AssertionOff, "off": gateway.AssertionOff, " Warn ": gateway.AssertionWarn, "enforce": gateway.AssertionEnforce} {
		if got, err := gateway.ParseAssertionMode(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"on", "true", "enforced", "1"} {
		if _, err := gateway.ParseAssertionMode(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestParseKeySet(t *testing.T) {
	a, b := signedid.Generate(), signedid.Generate()
	set, err := gateway.ParseKeySet(strings.NewReader("# current\n" + a.Line() + "\n\n# next\n" + b.Line() + "\n"))
	if err != nil || len(set) != 2 || !set[a.KID].Equal(a.Public()) || !set[b.KID].Equal(b.Public()) {
		t.Fatalf("%v %v", set, err)
	}
	x := strings.Fields(a.Line())[1]
	for name, in := range map[string]string{
		"kid is not the thumbprint": b.KID + " " + x,
		"listed twice":              a.Line() + "\n" + a.Line(),
		"three fields":              a.Line() + " extra",
		"short key":                 a.KID + " AAAA",
		"padded key":                a.KID + " " + x + "=",
	} {
		if _, err := gateway.ParseKeySet(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A rotation: the next key is published beside the current one, the gateway
// moves to it, and the old one is removed, all without a restart.
func TestKeySetReloadsOnChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "signing-keys.pub")
	cur, next := signedid.Generate(), signedid.Generate()
	write := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(cur.Line())
	clockAt := now
	var logs bytes.Buffer
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", KeysFile: path,
		Now: func() time.Time { return clockAt }, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	try := func(k signedid.Key) error {
		_, err := v.Verify(request("ann@example.org", "user", k.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", clockAt))))
		return err
	}
	if err := try(cur); err != nil {
		t.Fatal(err)
	}
	if err := try(next); !errors.Is(err, gateway.ErrAssertionKey) {
		t.Fatalf("the next key before it is published: %v", err)
	}
	write(cur.Line(), next.Line())
	// An unknown kid looks again after a second.
	clockAt = clockAt.Add(1100 * time.Millisecond)
	if err := try(next); err != nil {
		t.Fatalf("the next key once published: %v", err)
	}
	if err := try(cur); err != nil {
		t.Fatalf("the current key beside the next: %v", err)
	}
	write(next.Line())
	clockAt = clockAt.Add(6 * time.Second)
	if err := try(next); err != nil {
		t.Fatal(err)
	}
	if err := try(cur); !errors.Is(err, gateway.ErrAssertionKey) {
		t.Fatalf("the retired key: %v", err)
	}
	// A file that stops parsing keeps the keys already loaded.
	if err := os.WriteFile(path, []byte("not a key set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clockAt = clockAt.Add(6 * time.Second)
	if err := try(next); err != nil {
		t.Fatalf("after a broken file: %v", err)
	}
	if !strings.Contains(logs.String(), "did not load again") {
		t.Fatalf("the broken file was not logged:\n%s", logs.String())
	}
}

func TestReportIsRateLimited(t *testing.T) {
	var logs bytes.Buffer
	clockAt := now
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "notes", Keys: gateway.KeySet{},
		Now: func() time.Time { return clockAt }, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	r := request("ann@example.org", "user", "")
	for range 5 {
		v.Report(r, gateway.ErrAssertionMissing)
	}
	v.Report(r, gateway.ErrAssertionMismatch)
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Fatalf("%d lines, want one for each reason:\n%s", n, logs.String())
	}
	clockAt = clockAt.Add(time.Minute)
	v.Report(r, gateway.ErrAssertionMissing)
	if !strings.Contains(logs.String(), "similar_since_last_report=4") {
		t.Fatalf("the suppressed count is missing:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "ann@example.org") {
		t.Fatal("the report named the person")
	}
}

// FuzzVerify feeds arbitrary tokens and headers to the parser. It must never
// panic, and must never accept anything but a token the key signed whose
// claims equal the headers.
func FuzzVerify(f *testing.F) {
	k := signedid.FromSeed(bytes.Repeat([]byte{7}, 32))
	// Fixed claims, so that every fuzzing process mints the same token.
	claims := signedid.NewClaims("notes", "ann@example.org", "user", "person", now)
	claims.Jti = "fixed"
	good := k.Mint(claims)
	f.Add(good, "ann@example.org", "user")
	f.Add(good+"x", "ann@example.org", "user")
	f.Add("e30.e30.e30", "", "")
	f.Add(strings.Replace(good, ".", "..", 1), "ann@example.org", "user")
	f.Add("{http.reverse_proxy.header.Remote-Assertion}", "", "user")
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes",
		Keys: gateway.KeySet{k.KID: k.Public()}, Now: clock})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, tok, sub, roles string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header[gateway.HeaderAssertion] = []string{tok}
		r.Header[gateway.HeaderUser] = []string{sub}
		r.Header[gateway.HeaderEmail] = []string{sub}
		r.Header[gateway.HeaderRoles] = []string{roles}
		a, err := v.Verify(r)
		if err != nil {
			return
		}
		if a.Subject != sub || a.Roles != roles || a.Audience != "notes" || a.KeyID != k.KID {
			t.Fatalf("accepted %q with claims %+v for headers %q %q", tok, a, sub, roles)
		}
		// Only the one token signed above can pass: the fuzzer holds no key.
		if strings.TrimSpace(tok) != good {
			t.Fatalf("accepted a token the key did not sign: %q", tok)
		}
	})
}

// FuzzParseKeySet must never panic, and every key it accepts must be named
// by its own thumbprint.
func FuzzParseKeySet(f *testing.F) {
	f.Add(signedid.FromSeed(bytes.Repeat([]byte{1}, 32)).Line())
	f.Add("# comment\n\n")
	f.Add("a b c")
	f.Fuzz(func(t *testing.T, in string) {
		set, err := gateway.ParseKeySet(strings.NewReader(in))
		if err != nil {
			return
		}
		for kid, pub := range set {
			if gateway.KeyID(pub) != kid {
				t.Fatalf("kid %s names another key", kid)
			}
		}
	})
}

func mustJSON(c signedid.Claims) []byte {
	return []byte(`{"iss":"` + c.Iss + `","aud":"` + c.Aud + `","sub":"` + c.Sub + `","roles":"` + c.Roles +
		`","reader":"` + c.Reader + `","iat":` + itoa(c.Iat) + `,"exp":` + itoa(c.Exp) + `,"jti":"` + c.Jti + `"}`)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
