package gateway_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/edwards25519"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// The eight points of small order, as libsodium lists them, and two
// non-canonical encodings of the identity. Against any of them anyone can
// make a signature that verifies, so none may be listed.
var smallOrder = []string{
	"0100000000000000000000000000000000000000000000000000000000000000", // the identity
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	"0000000000000000000000000000000000000000000000000000000000000000",
	"0000000000000000000000000000000000000000000000000000000000000080",
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85",
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa",
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // 1 + p
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p, that is 0
}

func keyLine(raw []byte) string {
	return gateway.KeyID(raw) + " " + base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseKeySetRefusesSmallOrderKeys(t *testing.T) {
	for _, h := range smallOrder {
		raw, _ := hex.DecodeString(h)
		if _, err := gateway.ParseKeySet(strings.NewReader(keyLine(raw))); err == nil {
			t.Errorf("%s was accepted", h)
		}
		if _, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes",
			Keys: gateway.KeySet{gateway.KeyID(raw): raw}}); err == nil {
			t.Errorf("%s was accepted as a given key", h)
		}
	}
	identity, _ := hex.DecodeString(smallOrder[0])
	if kid := gateway.KeyID(identity); kid != "eV9frzBXPTP92MWWMpoFOh0WI_kJLvGlhcNs15APU_s" {
		t.Fatalf("the identity's kid is %s", kid)
	}
}

// The reason for the refusal: with the identity as the key, a signature of
// R = the identity and s = 0 verifies for any message, so a key set that
// listed it would let anyone mint an assertion.
func TestTheIdentityKeyWouldForge(t *testing.T) {
	identity, _ := hex.DecodeString(smallOrder[0])
	sig := append(append([]byte(nil), identity...), make([]byte, 32)...)
	if !ed25519.Verify(identity, []byte("any claims at all"), sig) {
		t.Skip("this Go's ed25519 refuses the identity key itself; the kit refuses it regardless")
	}
}

// A point of large order written with y + p rather than y is refused too.
func TestParseKeySetRefusesNonCanonicalEncodings(t *testing.T) {
	found := false
	for y := byte(2); y < 19; y++ {
		enc := make([]byte, 32)
		enc[0] = y + 0xed // y + p, low byte; p = 2^255 - 19
		for i := 1; i < 31; i++ {
			enc[i] = 0xff
		}
		enc[31] = 0x7f
		p, err := new(edwards25519.Point).SetBytes(enc)
		if err != nil || new(edwards25519.Point).MultByCofactor(p).Equal(edwards25519.NewIdentityPoint()) == 1 {
			continue
		}
		found = true
		if _, err := gateway.ParseKeySet(strings.NewReader(keyLine(enc))); err == nil {
			t.Errorf("the non-canonical encoding of y = %d was accepted", y)
		}
		if _, err := gateway.ParseKeySet(strings.NewReader(keyLine(p.Bytes()))); err != nil {
			t.Errorf("the canonical encoding of y = %d was refused: %v", y, err)
		}
	}
	if !found {
		t.Fatal("no point of large order with a small y; the test proves nothing")
	}
}

func TestNullAndInvalidUTF8AreRefused(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	hdr := `{"alg":"EdDSA","typ":"JWT","kid":"` + k.KID + `"}`
	iat, exp := itoa(now.Unix()), itoa(now.Unix()+60)
	for name, c := range map[string]struct{ hdr, body, sub string }{
		"sub null":         {hdr, `{"aud":"notes","sub":null,"roles":"user","iat":` + iat + `,"exp":` + exp + `}`, ""},
		"roles null":       {hdr, `{"aud":"notes","sub":"","roles":null,"iat":` + iat + `,"exp":` + exp + `}`, ""},
		"aud null":         {hdr, `{"aud":null,"sub":"","roles":"user","iat":` + iat + `,"exp":` + exp + `}`, ""},
		"exp null":         {hdr, `{"aud":"notes","sub":"","roles":"user","iat":` + iat + `,"exp":null}`, ""},
		"nbf null":         {hdr, `{"aud":"notes","sub":"","roles":"user","iat":` + iat + `,"exp":` + exp + `,"nbf":null}`, ""},
		"typ null":         {`{"alg":"EdDSA","typ":null,"kid":"` + k.KID + `"}`, `{"aud":"notes","sub":"","roles":"user","iat":` + iat + `,"exp":` + exp + `}`, ""},
		"claims not UTF-8": {hdr, "{\"aud\":\"notes\",\"sub\":\"a\xffb\",\"roles\":\"user\",\"iat\":" + iat + ",\"exp\":" + exp + "}", "a\xffb"},
		"header not UTF-8": {"{\"alg\":\"EdDSA\",\"typ\":\"JWT\",\"kid\":\"" + k.KID + "\",\"x\":\"\xff\"}", `{"aud":"notes","sub":"","roles":"user","iat":` + iat + `,"exp":` + exp + `}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := request(c.sub, "user", k.MintRaw(c.hdr, []byte(c.body)))
			if _, err := v.Verify(r); !errors.Is(err, gateway.ErrAssertionMalformed) {
				t.Fatalf("got %v, want malformed", err)
			}
		})
	}
}

func TestIssuerAndLifetime(t *testing.T) {
	k := signedid.Generate()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes",
		Keys: gateway.KeySet{k.KID: k.Public()}, Issuer: "https://auth.example.org", Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	c := signedid.NewClaims("notes", "ann@example.org", "user", "person", now)
	if _, err := v.Verify(request("ann@example.org", "user", k.Mint(c))); err != nil {
		t.Fatalf("the expected issuer: %v", err)
	}
	other := c
	other.Iss = "https://auth.other.example"
	if _, err := v.Verify(request("ann@example.org", "user", k.Mint(other))); !errors.Is(err, gateway.ErrAssertionIssuer) {
		t.Fatalf("another issuer: %v", err)
	}
	long := c
	long.Exp = long.Iat + int64(gateway.MaxAssertionLifetime/time.Second) + 1
	if _, err := v.Verify(request("ann@example.org", "user", k.Mint(long))); !errors.Is(err, gateway.ErrAssertionLifetime) {
		t.Fatalf("a lifetime over the cap: %v", err)
	}
}

func TestVerifyWithoutKeysNeverPanics(t *testing.T) {
	var nilVerifier *gateway.Verifier
	off, _ := gateway.NewVerifier(gateway.VerifierOptions{})
	for name, v := range map[string]*gateway.Verifier{"nil": nilVerifier, "off": off} {
		if _, err := v.Verify(httptest.NewRequest("GET", "/", nil)); !errors.Is(err, gateway.ErrAssertionNoKeys) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := nilVerifier.Ready(); err != nil {
		t.Errorf("a nil verifier is not ready: %v", err)
	}
}

// A key set that stops loading keeps its keys, so the app stays up, but the
// verifier is unready until the file loads again; a removal takes effect
// only then.
func TestUnloadableKeySetIsUnready(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "signing-keys.pub")
	cur, gone := signedid.Generate(), signedid.Generate()
	if err := os.WriteFile(path, []byte(cur.Line()+"\n"+gone.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clockAt := now
	var logs bytes.Buffer
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", KeysFile: path,
		Now: func() time.Time { return clockAt }, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Ready(); err != nil || gateway.KeysReady() != nil {
		t.Fatalf("ready: %v %v", err, gateway.KeysReady())
	}
	try := func(k signedid.Key) error {
		_, err := v.Verify(request("ann@example.org", "user", k.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", clockAt))))
		return err
	}
	// The removal is written with a mistake in the same edit.
	if err := os.WriteFile(path, []byte(cur.Line()+"\nnot a key line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clockAt = clockAt.Add(6 * time.Second)
	if err := v.Ready(); err == nil || gateway.KeysReady() == nil {
		t.Fatal("ready while the key set does not load")
	}
	if err := try(gone); err != nil {
		t.Fatalf("the keys already loaded stay in use until the file loads: %v", err)
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("the failed reload was not logged at Error:\n%s", logs.String())
	}
	os.Remove(path)
	clockAt = clockAt.Add(6 * time.Second)
	if v.Ready() == nil {
		t.Fatal("ready with the key set deleted")
	}
	if err := os.WriteFile(path, []byte(cur.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clockAt = clockAt.Add(6 * time.Second)
	if err := v.Ready(); err != nil {
		t.Fatalf("unready once the file loads: %v", err)
	}
	if err := try(gone); !errors.Is(err, gateway.ErrAssertionKey) {
		t.Fatalf("the removed key once the file loads: %v", err)
	}
}

func TestWritableKeySetWarns(t *testing.T) {
	k := signedid.Generate()
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "notes", KeysFile: path,
		Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	v.Close()
	if !strings.Contains(logs.String(), "can be changed by others than its owner") {
		t.Fatalf("no warning:\n%s", logs.String())
	}
	logs.Reset()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	v, _ = gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "notes", KeysFile: path,
		Log: slog.New(slog.NewTextHandler(&logs, nil))})
	v.Close()
	if logs.Len() != 0 {
		t.Fatalf("a warning for a file only its owner may write:\n%s", logs.String())
	}
}

func TestFlushReportsAtShutdown(t *testing.T) {
	var logs bytes.Buffer
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	k := signedid.Generate()
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionWarn, App: "notes", KeysFile: path, Now: clock,
		Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	r := request("ann@example.org", "user", "")
	for range 4 {
		v.Report(r, gateway.ErrAssertionMissing)
	}
	gateway.FlushReports()
	if !strings.Contains(logs.String(), "at shutdown") || !strings.Contains(logs.String(), "similar_since_last_report=3") {
		t.Fatalf("the tally was not logged:\n%s", logs.String())
	}
}
